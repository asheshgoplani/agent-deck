package remotechat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeRunner answers each command from a script keyed by its first args.
type fakeRunner struct {
	mu    sync.Mutex
	calls [][]string
	stdin []string
	// answer returns stdout, stderr and the error for one call.
	answer func(args []string, stdin string, stdout io.Writer) (string, string, error)
}

func (r *fakeRunner) record(args []string, stdin io.Reader) string {
	in := ""
	if stdin != nil {
		b, _ := io.ReadAll(stdin)
		in = string(b)
	}
	r.mu.Lock()
	r.calls = append(r.calls, append([]string(nil), args...))
	r.stdin = append(r.stdin, in)
	r.mu.Unlock()
	return in
}

func (r *fakeRunner) RunIO(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, args ...string) error {
	in := r.record(args, stdin)
	out, errOut, err := r.answer(args, in, stdout)
	_, _ = io.WriteString(stdout, out)
	_, _ = io.WriteString(stderr, errOut)
	return err
}

func (r *fakeRunner) RunReadIO(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, unsupported []byte, follow bool, args ...string) error {
	in := r.record(args, stdin)
	out, errOut, err := r.answer(args, in, stdout)
	_, _ = io.WriteString(stdout, out)
	_, _ = io.WriteString(stderr, errOut)
	return err
}

func (r *fakeRunner) callsTo(verb string) [][]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out [][]string
	for _, c := range r.calls {
		if len(c) > 1 && c[1] == verb {
			out = append(out, c)
		}
	}
	return out
}

// exitErr is a real *exec.ExitError with code 1, as a remote command that
// failed returns.
func exitErr(t *testing.T) error {
	t.Helper()
	err := exec.Command("false").Run()
	if err == nil {
		t.Fatal("false succeeded")
	}
	return err
}

const keyHelp = "Usage: agent-deck session send <id> <message> [options]\n  -idempotency-key string\n  -json\n  -message-sha256 string\n"

func TestSSHSendArgsAndProbeOnce(t *testing.T) {
	r := &fakeRunner{answer: func(args []string, stdin string, _ io.Writer) (string, string, error) {
		if args[len(args)-1] == "--help" {
			return "", keyHelp, nil
		}
		return `{"success":true,"send_id":"20261209-1","state":"queued","verdict":"queued","delivery":"queued"}`, "", nil
	}}
	rem := &SSHRemote{Runner: r}
	key := "rc-20261209T120000-0123456789ab"
	for i := 0; i < 2; i++ {
		reply, err := rem.Send(context.Background(), "abc-123", "-rf / is just text\nline 2", key)
		if err != nil || reply.SendID != "20261209-1" || reply.Status.State != "queued" {
			t.Fatalf("Send = %+v, %v", reply, err)
		}
	}
	sends := r.callsTo("send")
	if len(sends) != 3 {
		t.Fatalf("calls = %v, want one probe and two sends", r.calls)
	}
	want := []string{"session", "send", "--queue", "--json", "--no-tag", "--idempotency-key=" + key, "--message-sha256=" + messageSHA256("-rf / is just text\nline 2"), "--message-file=-", "abc-123"}
	if strings.Join(sends[1], " ") != strings.Join(want, " ") {
		t.Fatalf("send args = %q, want %q", sends[1], want)
	}
	if r.stdin[1] != "-rf / is just text\nline 2" {
		t.Fatalf("text did not travel on stdin: %q", r.stdin[1])
	}
}

func TestSSHSendRefusesOldRemote(t *testing.T) {
	r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
		if args[len(args)-1] == "--help" {
			return "", "Usage: agent-deck session send <id> <message> [options]\n  -json\n", nil
		}
		t.Fatalf("sent to an old remote: %v", args)
		return "", "", nil
	}}
	_, err := (&SSHRemote{Runner: r}).Send(context.Background(), "abc", "x", "rc-20261209T120000-0123456789ab")
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
}

// A probe that fails on the link is the link's failure: not cached, not
// reported as an old remote.
func TestSSHSendProbeLinkFailureIsTransport(t *testing.T) {
	fail := true
	r := &fakeRunner{}
	r.answer = func(args []string, _ string, _ io.Writer) (string, string, error) {
		if args[len(args)-1] == "--help" {
			if fail {
				return "", "ssh: connect to host box port 22: Connection timed out\n", errors.New("exit status 255")
			}
			return "", keyHelp, nil
		}
		return `{"send_id":"s-1","state":"queued"}`, "", nil
	}
	rem := &SSHRemote{Runner: r}
	_, err := rem.Send(context.Background(), "abc", "x", "rc-20261209T120000-0123456789ab")
	if err == nil || errors.Is(err, ErrUnsupported) || !isTransport(err) {
		t.Fatalf("err = %v, want a transport error", err)
	}
	fail = false
	if reply, err := rem.Send(context.Background(), "abc", "x", "rc-20261209T120000-0123456789ab"); err != nil || reply.SendID != "s-1" {
		t.Fatalf("after the link came back: %+v, %v", reply, err)
	}
}

func TestSSHSendFailedReplayKeepsSendID(t *testing.T) {
	r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
		if args[len(args)-1] == "--help" {
			return "", keyHelp, nil
		}
		return `{"success":false,"error":"send s-7 failed: target not running","send_id":"s-7","state":"failed","reason":"target not running","idempotent_replay":true}`, "", exitErr(t)
	}}
	reply, err := (&SSHRemote{Runner: r}).Send(context.Background(), "abc", "x", "rc-20261209T120000-0123456789ab")
	if reply.SendID != "s-7" || reply.Status.State != "failed" || err == nil || isTransport(err) {
		t.Fatalf("Send = %+v, %v", reply, err)
	}
}

func TestSSHSendValidatesBeforeCalling(t *testing.T) {
	r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
		t.Fatalf("runner called: %v", args)
		return "", "", nil
	}}
	rem := &SSHRemote{Runner: r}
	if _, err := rem.Send(context.Background(), "-oProxyCommand=x", "t", "rc-20261209T120000-0123456789ab"); err == nil {
		t.Fatal("option-like session accepted")
	}
	if _, err := rem.Send(context.Background(), "abc", "t", "--queue"); err == nil {
		t.Fatal("option-like key accepted")
	}
	if _, err := rem.SendStatus(context.Background(), "-x"); err == nil {
		t.Fatal("option-like send_id accepted")
	}
	if _, err := rem.Timeline(context.Background(), "../x", "", 10); err == nil {
		t.Fatal("path session accepted")
	}
	if _, err := rem.Timeline(context.Background(), "abc", "c;rm", 10); !errors.Is(err, ErrResync) {
		t.Fatalf("bad cursor = %v, want ErrResync", err)
	}
	if err := rem.Follow(context.Background(), "abc", "a b", nil); !errors.Is(err, ErrResync) {
		t.Fatalf("bad follow cursor = %v", err)
	}
}

func TestSSHTimeline(t *testing.T) {
	answer := `{"schema":"agent-deck.recall.rows/v2","session":{"id":"abc"},"turns":[{"id":"u1","kind":"user"}],"updates":[{"id":"u0","body":"x"}],"removed":["z"],"through_cursor":"T1","next_cursor":"-N1"}`
	r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) { return answer, "", nil }}
	rem := &SSHRemote{Runner: r}
	p, err := rem.Timeline(context.Background(), "abc", "-C0", 50)
	if err != nil {
		t.Fatal(err)
	}
	if p.Cursor != "-N1" || len(p.Turns) != 1 || len(p.Updates) != 1 || len(p.Removed) != 1 {
		t.Fatalf("page = %+v", p)
	}
	want := "recall timeline --json --kinds=user,assistant --since=-C0 abc"
	if got := strings.Join(r.calls[0], " "); got != want {
		t.Fatalf("args = %q, want %q", got, want)
	}
	if _, err := rem.Timeline(context.Background(), "abc", "", 50); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.calls[1], " "); got != "recall timeline --json --kinds=user,assistant --tail=50 abc" {
		t.Fatalf("tail args = %q", got)
	}
	answer = strings.Replace(answer, `"id":"abc"`, `"id":"other"`, 1)
	if _, err := rem.Timeline(context.Background(), "abc", "", 50); err == nil || isTransport(err) {
		t.Fatalf("another session's timeline = %v", err)
	}
}

func TestSSHTimelineErrors(t *testing.T) {
	cases := []struct {
		out  string
		err  error
		want func(error) bool
	}{
		{`{"success":false,"error":"recall rows: resync required: source_replaced","code":"RESYNC_REQUIRED"}`, errors.New("exit 1"), func(e error) bool { return errors.Is(e, ErrResync) }},
		{string(unsupportedMarker), errors.New("exit 1"), func(e error) bool { return errors.Is(e, ErrUnsupported) }},
		{string(unsupportedMarker), nil, func(e error) bool { return errors.Is(e, ErrUnsupported) }},
		{`{"success":false,"error":"recall is off","code":"RECALL_DISABLED"}`, errors.New("exit 1"), func(e error) bool { return !isTransport(e) && strings.Contains(e.Error(), "recall is off") }},
		{"", errors.New("exit status 255"), isTransport},
	}
	for i, c := range cases {
		r := &fakeRunner{answer: func([]string, string, io.Writer) (string, string, error) { return c.out, "", c.err }}
		_, err := (&SSHRemote{Runner: r}).Timeline(context.Background(), "abc", "", 5)
		if err == nil || !c.want(err) {
			t.Errorf("case %d: err = %v", i, err)
		}
	}
}

func TestSSHSendStatus(t *testing.T) {
	r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
		return `{"success":true,"send_id":"s-1","state":"landed","verdict":"delivered","landed_row_id":"u9"}`, "", nil
	}}
	st, err := (&SSHRemote{Runner: r}).SendStatus(context.Background(), "s-1")
	if err != nil || st.State != "landed" || st.LandedRowID != "u9" {
		t.Fatalf("SendStatus = %+v, %v", st, err)
	}
	if got := strings.Join(r.calls[0], " "); got != "session send-status --json s-1" {
		t.Fatalf("args = %q", got)
	}
}

// blockingRunner streams frames and then blocks until its context ends,
// like a live `recall follow`.
type blockingRunner struct {
	fakeRunner
	frames  []string
	exited  chan struct{}
	gotArgs []string
}

func (b *blockingRunner) RunReadIO(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, unsupported []byte, follow bool, args ...string) error {
	defer close(b.exited)
	b.gotArgs = args
	for _, f := range b.frames {
		if _, err := io.WriteString(stdout, f+"\n"); err != nil {
			return err
		}
	}
	<-ctx.Done()
	return ctx.Err()
}

func TestSSHFollowJoinsStream(t *testing.T) {
	b := &blockingRunner{frames: []string{`{"frame":"row","row":{"id":"a"}}`, `not json`, `{"frame":"row","row":{"id":"b"},"cursor":"k"}`, `{"frame":"row","row":{"id":"c"}}`}, exited: make(chan struct{})}
	var got []string
	stop := errors.New("stop")
	err := (&SSHRemote{Runner: b}).Follow(context.Background(), "abc", "-k0", func(f json.RawMessage) error {
		var m struct {
			Row struct {
				ID string `json:"id"`
			} `json:"row"`
		}
		_ = json.Unmarshal(f, &m)
		got = append(got, m.Row.ID)
		if m.Row.ID == "b" {
			return stop // the consumer stops early; the writer may be blocked on "c"
		}
		return nil
	})
	if !errors.Is(err, stop) {
		t.Fatalf("Follow = %v, want the consumer's error", err)
	}
	select {
	case <-b.exited:
	case <-time.After(time.Second):
		t.Fatal("Follow returned before its stream goroutine ended")
	}
	if strings.Join(got, ",") != "a,b" {
		t.Fatalf("frames = %v", got)
	}
	if strings.Join(b.gotArgs, " ") != "recall follow --jsonl --after=-k0 abc" {
		t.Fatalf("args = %q", b.gotArgs)
	}
}

// eofRunner models the owner's follow wrapper: the stream ends as soon as
// its stdin reaches EOF (ssh_command_io.go followRemoteCommand).
type eofRunner struct {
	fakeRunner
	exited chan struct{}
}

func (b *eofRunner) RunReadIO(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, unsupported []byte, follow bool, args ...string) error {
	defer close(b.exited)
	eof := make(chan struct{})
	go func() {
		if stdin != nil {
			_, _ = io.Copy(io.Discard, stdin)
		}
		close(eof)
	}()
	_, _ = io.WriteString(stdout, `{"frame":"row","row":{"id":"a"},"cursor":"k1"}`+"\n")
	select {
	case <-eof:
		return nil // the wrapper exits 0 on stdin EOF
	case <-time.After(150 * time.Millisecond):
	}
	_, _ = io.WriteString(stdout, `{"frame":"row","row":{"id":"b"},"cursor":"k2"}`+"\n")
	select {
	case <-eof:
		return nil
	case <-ctx.Done():
		<-eof
		return ctx.Err()
	}
}

func TestSSHFollowKeepsStdinOpen(t *testing.T) {
	b := &eofRunner{exited: make(chan struct{})}
	var got []string
	stop := errors.New("stop")
	err := (&SSHRemote{Runner: b}).Follow(context.Background(), "abc", "k0", func(f json.RawMessage) error {
		var m struct {
			Row struct {
				ID string `json:"id"`
			} `json:"row"`
		}
		_ = json.Unmarshal(f, &m)
		got = append(got, m.Row.ID)
		if m.Row.ID == "b" {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) || strings.Join(got, ",") != "a,b" {
		t.Fatalf("Follow = %v, frames %v; the stream ended before its second frame", err, got)
	}
	select {
	case <-b.exited:
	case <-time.After(time.Second):
		t.Fatal("stream goroutine not joined")
	}
}

// The send answer echoes the message: a 1 MiB message escaped by JSON must
// still parse.
func TestSSHSendParsesLargeEcho(t *testing.T) {
	msg := strings.Repeat("<\"\n", 340<<10) // about 1 MiB, several MiB once escaped
	r := &fakeRunner{answer: func(args []string, stdin string, _ io.Writer) (string, string, error) {
		if args[len(args)-1] == "--help" {
			return "", keyHelp, nil
		}
		b, _ := json.Marshal(map[string]any{"success": true, "send_id": "s-1", "state": "queued", "message": stdin})
		return string(b), "", nil
	}}
	reply, err := (&SSHRemote{Runner: r}).Send(context.Background(), "abc", msg, "rc-20261209T120000-0123456789ab")
	if err != nil || reply.SendID != "s-1" {
		t.Fatalf("Send = %+v, %v", reply, err)
	}
}

// A JSON error without a send_id is a refusal (nothing queued); NOT_FOUND
// from send-status is ErrNotFound; settled is read.
func TestSSHAnswerKinds(t *testing.T) {
	r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
		switch {
		case args[len(args)-1] == "--help":
			return "", keyHelp, nil
		case args[1] == "send":
			return `{"success":false,"error":"session not found: abc","code":"NOT_FOUND"}`, "", exitCode(t, 2)
		case args[3] == "s-gone":
			return `{"success":false,"error":"send s-gone: unknown send","code":"NOT_FOUND"}`, "", exitErr(t)
		}
		return `{"send_id":"s-1","state":"typed","verdict":"unconfirmed","settled":true}`, "", nil
	}}
	rem := &SSHRemote{Runner: r}
	if _, err := rem.Send(context.Background(), "abc", "x", "rc-20261209T120000-0123456789ab"); !errors.Is(err, ErrRefused) || isTransport(err) {
		t.Fatalf("refused send = %v, want ErrRefused", err)
	}
	if _, err := rem.SendStatus(context.Background(), "s-gone"); !errors.Is(err, ErrSendGone) {
		t.Fatalf("gone send-status = %v, want ErrSendGone", err)
	}
	if st, err := rem.SendStatus(context.Background(), "s-1"); err != nil || !st.Settled {
		t.Fatalf("settled send-status = %+v, %v", st, err)
	}
}

// Exit 255 is ssh's own failure (the link); a remote exit 1 or 2 without a
// JSON answer is the remote's answer, not the link.
func TestSSHExitCodeClassification(t *testing.T) {
	for _, c := range []struct {
		script    string
		transport bool
	}{{"exit 255", true}, {"exit 1", false}, {"exit 2", false}} {
		runErr := exec.Command("sh", "-c", c.script).Run()
		r := &fakeRunner{answer: func([]string, string, io.Writer) (string, string, error) { return "", "", runErr }}
		_, err := (&SSHRemote{Runner: r}).Timeline(context.Background(), "abc", "", 5)
		if isTransport(err) != c.transport {
			t.Errorf("%s: transport = %v, want %v (%v)", c.script, isTransport(err), c.transport, err)
		}
	}
}

// An answer over the cap is reported as too large, not as a broken link.
func TestSSHOversizedAnswerIsNotTransport(t *testing.T) {
	r := &fakeRunner{answer: func(_ []string, _ string, stdout io.Writer) (string, string, error) {
		_, err := stdout.Write(make([]byte, maxAnswerBytes+1))
		return "", "", err
	}}
	_, err := (&SSHRemote{Runner: r}).Timeline(context.Background(), "abc", "", 5)
	if !errors.Is(err, errAnswerTooLarge) || isTransport(err) {
		t.Fatalf("oversized = %v", err)
	}
}
