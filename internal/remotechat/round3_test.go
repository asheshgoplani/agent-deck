package remotechat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Review round 2 of stage 3 (#3404).

func exitCode(t *testing.T, n int) error {
	t.Helper()
	err := exec.Command("sh", "-c", fmt.Sprintf("exit %d", n)).Run()
	if err == nil {
		t.Fatalf("exit %d succeeded", n)
	}
	return err
}

const r3Key = "rc-20261209T120000-0123456789ab"

// The message rides stdin with no end marker, so the send names its
// sha256; a remote whose help lacks the flag is refused before any send.
func TestSSHSendNamesMessageSHA256(t *testing.T) {
	text := "do this\nthen that\n\n"
	sum := sha256.Sum256([]byte(strings.TrimRight(text, "\r\n")))
	r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
		if args[len(args)-1] == "--help" {
			return "", keyHelp, nil
		}
		return `{"send_id":"s-1","state":"queued"}`, "", nil
	}}
	if _, err := (&SSHRemote{Runner: r}).Send(context.Background(), "abc", text, r3Key); err != nil {
		t.Fatal(err)
	}
	sends := r.callsTo("send")
	last := strings.Join(sends[len(sends)-1], " ")
	if !strings.Contains(last, "--message-sha256="+hex.EncodeToString(sum[:])) {
		t.Fatalf("send argv %q lacks the message sha256", last)
	}
	old := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
		if args[len(args)-1] == "--help" {
			return "", "Usage: agent-deck session send\n  -idempotency-key string\n", nil
		}
		t.Fatalf("sent to a remote without --message-sha256: %v", args)
		return "", "", nil
	}}
	if _, err := (&SSHRemote{Runner: old}).Send(context.Background(), "abc", text, r3Key); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("remote without the flag = %v, want ErrUnsupported", err)
	}
}

// Only a usage-class refusal (exit 2) is definitive; the key-mismatch
// answer means something is already queued under the key; other JSON
// errors are the remote's passing trouble; success without a send_id is
// a muted send.
func TestSSHSendAnswerClasses(t *testing.T) {
	cases := []struct {
		name string
		out  string
		err  func(*testing.T) error
		want error
		not  []error
	}{
		{"usage refusal", `{"success":false,"error":"session not found: abc","code":"NOT_FOUND"}`, func(t *testing.T) error { return exitCode(t, 2) }, ErrRefused, nil},
		{"key mismatch", `{"success":false,"error":"idempotency key already used for a different send (another target, text or delivery option); use a new key","code":"INVALID_OPERATION"}`, func(t *testing.T) error { return exitCode(t, 1) }, ErrKeyConflict, []error{ErrRefused}},
		{"busy state db", `{"success":false,"error":"database is locked","code":"NOT_FOUND"}`, func(t *testing.T) error { return exitCode(t, 1) }, errRemoteAnswer, []error{ErrRefused, ErrKeyConflict}},
		{"muted", `{"success":true}`, func(*testing.T) error { return nil }, ErrNoSendID, []error{ErrRefused}},
	}
	for _, c := range cases {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "", keyHelp, nil
			}
			return c.out, "", c.err(t)
		}}
		_, err := (&SSHRemote{Runner: r}).Send(context.Background(), "abc", "x", r3Key)
		if !errors.Is(err, c.want) || isTransport(err) {
			t.Errorf("%s: %v, want %v and not transport", c.name, err, c.want)
		}
		for _, n := range c.not {
			if errors.Is(err, n) {
				t.Errorf("%s: %v must not be %v", c.name, err, n)
			}
		}
	}
}

// agent-deck missing on the owner (exit 127) is an old/unusable remote,
// not a broken link.
func TestSSHProbeExit127IsUnsupported(t *testing.T) {
	r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
		return "", "sh: agent-deck: not found", exitCode(t, 127)
	}}
	if _, err := (&SSHRemote{Runner: r}).Send(context.Background(), "abc", "x", r3Key); !errors.Is(err, ErrUnsupported) || isTransport(err) {
		t.Fatalf("exit 127 probe = %v, want ErrUnsupported", err)
	}
}

// A remote exit without JSON shows the remote's stderr (cleaned).
func TestSSHRemoteExitShowsStderr(t *testing.T) {
	r := &fakeRunner{answer: func([]string, string, io.Writer) (string, string, error) {
		return "", "Error: transcript \x1b[31mmissing\x1b[0m\n", exitCode(t, 1)
	}}
	_, err := (&SSHRemote{Runner: r}).Timeline(context.Background(), "abc", "", 5)
	if err == nil || !strings.Contains(err.Error(), "transcript missing") || strings.Contains(err.Error(), "\x1b") {
		t.Fatalf("remote exit error = %q, want the cleaned stderr", err)
	}
}

// The key-mismatch answer makes the intent uncertain (the remote holds
// something else under its key) and the next message still goes.
func TestEngineKeyConflictMarksUncertain(t *testing.T) {
	f := newFakeRemote()
	s, e := startTest(t, f)
	e.SetPaused(true)
	a, _ := s.Add("a")
	b, _ := s.Add("b")
	f.mu.Lock()
	f.refuse[a.ID] = fmt.Errorf("remote: idempotency key already used: %w", ErrKeyConflict)
	f.mu.Unlock()
	e.SetPaused(false)
	waitFor(t, "a uncertain, b handed off", func() bool {
		x, _ := s.Get(a.ID)
		y, _ := s.Get(b.ID)
		return x.State == StateUncertain && x.Held == "" && y.State == StateHandedOff
	})
	if x, _ := s.Get(a.ID); !strings.Contains(x.Reason, "different") {
		t.Fatalf("uncertain reason = %q", x.Reason)
	}
}

// A passing remote error is retried, never held.
func TestEngineTransientRemoteErrorRetries(t *testing.T) {
	f := newFakeRemote()
	s, e := startTest(t, f)
	e.SetPaused(true)
	a, _ := s.Add("a")
	f.mu.Lock()
	f.refuse[a.ID] = fmt.Errorf("remote: database is locked: %w", errRemoteAnswer)
	f.mu.Unlock()
	e.SetPaused(false)
	waitFor(t, "a retried", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.sendCalls) >= 2
	})
	if x, _ := s.Get(a.ID); x.Held != "" {
		t.Fatalf("a passing remote error held the message: %+v", x)
	}
	f.mu.Lock()
	delete(f.refuse, a.ID)
	f.mu.Unlock()
	e.Kick()
	waitFor(t, "a handed off", func() bool { x, _ := s.Get(a.ID); return x.State == StateHandedOff })
}

// A muted send (success, no send_id) is held, not retried for 7 days.
func TestEngineMutedSendIsHeld(t *testing.T) {
	f := newFakeRemote()
	s, e := startTest(t, f)
	e.SetPaused(true)
	a, _ := s.Add("a")
	b, _ := s.Add("b")
	f.mu.Lock()
	f.refuse[a.ID] = fmt.Errorf("remotechat: the remote send answered no send_id: %w", ErrNoSendID)
	f.mu.Unlock()
	e.SetPaused(false)
	waitFor(t, "a held, b handed off", func() bool {
		x, _ := s.Get(a.ID)
		y, _ := s.Get(b.ID)
		return x.Held != "" && y.State == StateHandedOff
	})
}

// A held intent can always be dismissed, even one that stays claimed.
func TestDismissHeldIntent(t *testing.T) {
	c := newClock()
	s, _ := openTest(t, WithClock(c.now))
	in, _ := s.Add("a")
	if _, err := s.Claim(in.ID, "o", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Release(in.ID, "o", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(in.ID, "o", time.Minute); err != nil {
		t.Fatal(err)
	}
	if h, err := s.Hold(in.ID, "o", "muted"); err != nil || h.State != StateClaimed {
		t.Fatalf("Hold = %+v, %v", h, err)
	}
	if err := s.Dismiss(in.ID); err != nil {
		t.Fatalf("Dismiss held = %v", err)
	}
}

// A landed slash command has a row of kind "command", which is never
// cached; it must not vanish from the chat.
func TestMergeKeepsLandedCommand(t *testing.T) {
	c := newClock()
	s, _ := openTest(t, WithClock(c.now))
	in, _ := s.Add("/compact")
	if _, err := s.ClaimNext("o", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HandOff(in.ID, "s-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Mirror(in.ID, RemoteStatus{State: "landed", LandedRowID: "cmd-row"}); err != nil {
		t.Fatal(err)
	}
	intents, _ := s.List()
	rows := raws(`{"id":"u0","kind":"user","ts":"2026-12-09T11:00:00Z"}`)
	if msgs := Merge(rows, intents, c.now().Add(5*time.Minute)); len(msgs) != 2 {
		t.Fatalf("landed command vanished: %d messages", len(msgs))
	}
}

// Mirrored remote text is cleaned of terminal controls when stored.
func TestMirrorCleansRemoteText(t *testing.T) {
	s, _ := openTest(t)
	in, _ := s.Add("a")
	_, _ = s.ClaimNext("o", time.Minute)
	_, _ = s.HandOff(in.ID, "s-1")
	got, err := s.Mirror(in.ID, RemoteStatus{State: "failed\x1b[2J", Verdict: "v\x1b]0;x\a", Reason: "bad \x1b[31mred"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(got.RemoteState+got.Verdict+got.Reason, "\x1b\a") {
		t.Fatalf("mirrored text kept controls: %q %q %q", got.RemoteState, got.Verdict, got.Reason)
	}
}

// A follow that fails at once while polls work is retried with a growing
// wait, not every Poll.
func TestEngineFailingFollowBacksOff(t *testing.T) {
	f := newFakeRemote()
	f.followErr = fmt.Errorf("remote command exited 1: %w", errRemoteAnswer)
	s, _ := openTest(t)
	o := fastOpts()
	o.Poll, o.BackoffMin, o.BackoffMax = 5*time.Millisecond, 10*time.Millisecond, time.Second
	e := Start(s, f, o)
	time.Sleep(500 * time.Millisecond)
	e.Close()
	if n := f.followN.Load(); n > 15 {
		t.Fatalf("%d follow attempts in 500ms with a failing follow", n)
	}
}

// Repeated resync waits longer each time.
func TestEngineRepeatedResyncWaitGrows(t *testing.T) {
	f := newFakeRemote()
	f.resyncs = 1 << 30
	s, _ := openTest(t)
	o := fastOpts()
	o.BackoffMin, o.BackoffMax = 10*time.Millisecond, time.Second
	e := Start(s, f, o)
	time.Sleep(600 * time.Millisecond)
	e.Close()
	f.mu.Lock()
	defer f.mu.Unlock()
	if n := len(f.tlCalls); n > 20 {
		t.Fatalf("%d timeline reads in 600ms under repeated resync", n)
	}
}

// On a broken link, one failing status read ends the pass.
func TestEngineMirrorStopsOnTransport(t *testing.T) {
	f := newFakeRemote()
	s, _ := openTest(t)
	o := fastOpts()
	o.BackoffMin, o.BackoffMax = time.Hour, time.Hour
	e := Start(s, f, o)
	t.Cleanup(e.Close)
	var ids []string
	for _, m := range []string{"a", "b", "c"} {
		in, _ := s.Add(m)
		ids = append(ids, in.ID)
	}
	e.Kick()
	waitFor(t, "all handed off", func() bool {
		for _, id := range ids {
			if x, _ := s.Get(id); x.State != StateHandedOff {
				return false
			}
		}
		return true
	})
	time.Sleep(50 * time.Millisecond) // let a Kick still pending be used up
	f.mu.Lock()
	for _, id := range ids {
		x, _ := s.Get(id)
		f.statusErr[x.SendID] = errors.New("ssh: connection reset")
	}
	f.mu.Unlock()
	time.Sleep(200 * time.Millisecond)
	if n := f.statusErrN.Load(); n != 1 {
		t.Fatalf("%d failing status reads on a broken link, want 1 then the backoff", n)
	}
}

// NOT_FOUND for a young send is the remote's read trouble, not past
// retention: keep tracking it.
func TestEngineNotFoundYoungSendKeepsTracking(t *testing.T) {
	f := newFakeRemote()
	s, e := startTest(t, f)
	a, _ := s.Add("a")
	e.Kick()
	waitFor(t, "handed off", func() bool { x, _ := s.Get(a.ID); return x.State == StateHandedOff })
	x, _ := s.Get(a.ID)
	f.mu.Lock()
	f.statusErr[x.SendID] = fmt.Errorf("remote: send %s: unknown send: %w", x.SendID, ErrSendGone)
	f.mu.Unlock()
	// Polled again and again without ending it (and, since the stage 4
	// follow-up, without pinning an error on the others).
	waitFor(t, "a polled a few times", func() bool { return f.statusErrN.Load() >= 3 })
	if y, _ := s.Get(a.ID); y.RemoteState == StateExpired || y.Final() {
		t.Fatalf("a young send was expired: %+v", y)
	}
	_ = json.RawMessage(nil)
}
