package remotechat

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Review F1: follow frames are applied in order, one by one.
func TestApplyKeepsFrameOrder(t *testing.T) {
	s, _ := openTest(t)
	if err := s.Apply(Page{Cursor: "c1", Turns: raws(`{"id":"u1","kind":"user"}`, `{"id":"q1","kind":"user","queued":true}`, `{"id":"x","kind":"user"}`)}); err != nil {
		t.Fatal(err)
	}
	p, resync, err := FramesPage(raws(
		`{"frame":"row","row":{"id":"a1","kind":"assistant"}}`,
		`{"frame":"update","row":{"id":"q1","queued":false,"ts":"2026-12-09T12:00:05Z"}}`,
		`{"frame":"row","row":{"id":"a2","kind":"assistant"}}`,
		`{"frame":"remove","id":"x"}`,
		`{"frame":"row","row":{"id":"x","kind":"user","body":"back"},"cursor":"c2"}`,
	))
	if err != nil || resync {
		t.Fatal(resync, err)
	}
	if err := s.Apply(p); err != nil {
		t.Fatal(err)
	}
	if got := ids(rawRows(t, s)); got != "u1,a1,q1,a2,x" {
		t.Fatalf("order = %s, want u1,a1,q1,a2,x", got)
	}
}

// Review F1: in a timeline page, an absorbed message lands at its ts, before
// a later new row of the same page.
func TestApplyTimelineUpdatesBeforeNewRows(t *testing.T) {
	s, _ := openTest(t)
	if err := s.Apply(Page{Turns: raws(`{"id":"u1","kind":"user","ts":"2026-12-09T12:00:00Z"}`, `{"id":"q1","kind":"user","queued":true,"ts":"2026-12-09T12:00:01Z"}`)}); err != nil {
		t.Fatal(err)
	}
	if err := s.Apply(Page{Turns: raws(`{"id":"a2","kind":"assistant","ts":"2026-12-09T12:00:09Z"}`), Updates: raws(`{"id":"q1","queued":false,"ts":"2026-12-09T12:00:05Z"}`)}); err != nil {
		t.Fatal(err)
	}
	if got := ids(rawRows(t, s)); got != "u1,q1,a2" {
		t.Fatalf("order = %s, want u1,q1,a2", got)
	}
}

// Review F2: the cache is bounded by bytes as well as rows, so it never
// writes a file it then refuses to read.
func TestApplyBoundsCacheBytes(t *testing.T) {
	s, _ := openTest(t)
	big := strings.Repeat("x", 1000<<10) // under maxRowBytes, so kept whole
	var turns []json.RawMessage
	for i := 0; i < 40; i++ {
		turns = append(turns, json.RawMessage(fmt.Sprintf(`{"id":"r%d","kind":"user","body":%q}`, i, big)))
	}
	if err := s.Apply(Page{Cursor: "c1", Turns: turns}); err != nil {
		t.Fatal(err)
	}
	rows, cursor, err := s.Rows()
	if err != nil {
		t.Fatalf("Rows after a large Apply: %v", err)
	}
	if len(rows) == 0 || len(rows) == 40 || cursor != "c1" {
		t.Fatalf("%d rows, cursor %q; want the newest that fit", len(rows), cursor)
	}
	if err := s.Apply(Page{Turns: raws(`{"id":"n","kind":"user"}`)}); err != nil {
		t.Fatalf("Apply after a large Apply: %v", err)
	}
}

// Review (Claude F3/F4/F6): rows and cursor are one file, so no crash or
// concurrent read can pair rows with another cursor.
func TestCacheIsOneFile(t *testing.T) {
	s, _ := openTest(t)
	if err := s.Apply(Page{Cursor: "c1", Turns: raws(`{"id":"a","kind":"user"}`)}); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(s.Dir())
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	got := strings.Join(names, ",")
	if strings.Contains(got, "rows.jsonl") || strings.Contains(got, "cursor") || !strings.Contains(got, "cache.jsonl") {
		t.Fatalf("store files = %s, want one cache.jsonl", got)
	}
	if err := s.ClearCache(); err != nil {
		t.Fatal(err)
	}
	if rows, c, _ := s.Rows(); len(rows) != 0 || c != "" {
		t.Fatalf("after ClearCache: %d rows, %q", len(rows), c)
	}
}

// Review (Claude F5): a claim whose lease runs past the key window is not
// taken; the intent becomes uncertain instead of being sent with a key
// the remote may have dropped.
func TestClaimLeaseMustEndInsideKeyWindow(t *testing.T) {
	c := newClock()
	s, _ := openTest(t, WithClock(c.now))
	in, _ := s.Add("x")
	if _, err := s.Claim(in.ID, "t1", time.Minute); err != nil {
		t.Fatal(err)
	}
	c.add(KeyWindow - 5*time.Minute)
	if _, err := s.Claim(in.ID, "t2", MaxLease); !errors.Is(err, ErrUncertain) {
		t.Fatalf("Claim with a lease past the window = %v, want ErrUncertain", err)
	}
	if _, err := s.Claim(in.ID, "t3", 365*24*time.Hour); err == nil {
		t.Fatal("an unbounded lease was accepted")
	}
}

// Review (Claude F7): a landed intent whose row left the cache is not shown
// again as pending under the newest rows.
func TestMergeHidesLandedIntentWithoutItsRow(t *testing.T) {
	c := newClock()
	s, _ := openTest(t, WithClock(c.now))
	in, _ := s.Add("old")
	if _, err := s.Claim(in.ID, "t", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HandOff(in.ID, "s-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Mirror(in.ID, RemoteStatus{State: "landed", LandedRowID: "trimmed"}); err != nil {
		t.Fatal(err)
	}
	intents, _ := s.List()
	// The cache was written well after the landing was seen.
	msgs := Merge(raws(`{"id":"newer","kind":"assistant","ts":"2026-12-09T13:00:00Z"}`), intents, c.now().Add(5*time.Minute))
	if len(msgs) != 1 || msgs[0].Intent != nil {
		t.Fatalf("messages = %+v, want only the row", msgs)
	}
	// With nothing cached yet the landed message is still shown.
	if msgs := Merge(nil, intents, time.Time{}); len(msgs) != 1 || msgs[0].Intent == nil {
		t.Fatalf("empty cache: %+v", msgs)
	}
}

// Review (Fable F3): a write that changes nothing keeps UpdatedAt, so a
// final intent still ages out.
func TestNoOpUpdateKeepsUpdatedAt(t *testing.T) {
	c := newClock()
	s, _ := openTest(t, WithClock(c.now))
	in, _ := s.Add("x")
	if _, err := s.Claim(in.ID, "t", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HandOff(in.ID, "s-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Mirror(in.ID, RemoteStatus{State: "landed"}); err != nil {
		t.Fatal(err)
	}
	c.add(10 * 24 * time.Hour)
	if _, err := s.Mirror(in.ID, RemoteStatus{State: "landed"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HandOff(in.ID, "s-1"); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.Prune(7 * 24 * time.Hour); n != 1 {
		t.Fatalf("Prune = %d, want 1", n)
	}
}

// Review (Fable F4): a claim given back before anything reached the remote
// is local-unsent again: editable and cancellable.
func TestReleaseUnsentReturnsToLocalUnsent(t *testing.T) {
	s, _ := openTest(t)
	in, _ := s.Add("x")
	if _, err := s.Claim(in.ID, "t", time.Minute); err != nil {
		t.Fatal(err)
	}
	got, err := s.Release(in.ID, "t", false)
	if err != nil || got.State != StateLocalUnsent || got.FirstClaimAt != "" {
		t.Fatalf("Release(not sent) = %+v, %v", got, err)
	}
	if _, err := s.Edit(in.ID, "y"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(in.ID, "t", time.Minute); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Release(in.ID, "t", true); got.State != StateClaimed {
		t.Fatalf("Release(maybe sent) = %+v", got)
	}
	if err := s.Cancel(in.ID); !errors.Is(err, ErrNotEditable) {
		t.Fatalf("Cancel after a maybe-sent release = %v", err)
	}
}

// Review (Fable F5): a FIFO at a store file is refused, not waited on.
func TestReadRefusesFIFO(t *testing.T) {
	s, _ := openTest(t)
	for _, name := range []string{"draft.txt", "cache.jsonl"} {
		p := filepath.Join(s.Dir(), name)
		if err := syscall.Mkfifo(p, 0o600); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			var err error
			if name == "draft.txt" {
				_, err = s.Draft()
			} else {
				err = s.Apply(Page{Turns: raws(`{"id":"a"}`)})
			}
			done <- err
		}()
		select {
		case err := <-done:
			if err == nil {
				t.Fatalf("%s: a FIFO was read as a file", name)
			}
		case <-time.After(2 * time.Second):
			// Unblock the reader before failing.
			if f, err := os.OpenFile(p, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
				_ = f.Close()
			}
			t.Fatalf("%s: blocked on a FIFO", name)
		}
	}
}

// Review (Fable F6): one unreadable intent does not stop the others.
func TestCorruptIntentDoesNotBlockOutbox(t *testing.T) {
	c := newClock()
	s, _ := openTest(t, WithClock(c.now))
	bad := filepath.Join(s.Dir(), "outbox", "rc-20200101T000000-000000000000.json")
	if err := os.WriteFile(bad, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	in, _ := s.Add("x")
	got, err := s.ClaimNext("t", time.Minute)
	if err != nil || got == nil || got.ID != in.ID {
		t.Fatalf("ClaimNext = %+v, %v", got, err)
	}
	if list, err := s.List(); err != nil || len(list) != 1 {
		t.Fatalf("List = %+v, %v", list, err)
	}
}

// Review (Fable F7): a chat directory swapped for a symlink after Open is
// refused at the next write.
func TestWriteRefusesDirSwappedForSymlink(t *testing.T) {
	s, _ := openTest(t)
	elsewhere := t.TempDir()
	moved := s.Dir() + ".moved"
	if err := os.Rename(s.Dir(), moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, s.Dir()); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveDraft("x"); err == nil {
		t.Fatal("SaveDraft wrote through a swapped directory")
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Fatalf("wrote into the link target: %v", entries)
	}
}

// Review (Fable F8): a send_id that is not an id is refused.
func TestHandOffValidatesSendID(t *testing.T) {
	s, _ := openTest(t)
	in, _ := s.Add("x")
	if _, err := s.Claim(in.ID, "t", time.Minute); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"--help; touch x", "-x", "a b"} {
		if _, err := s.HandOff(in.ID, id); err == nil {
			t.Fatalf("HandOff(%q) accepted", id)
		}
	}
}

// Review (Fable F9): agent-deck session ids may hold ':'.
func TestKeyAcceptsColonInSessionID(t *testing.T) {
	if err := (Key{Remote: "box", Profile: "default", Session: "claude:abc-1"}).Validate(); err != nil {
		t.Fatal(err)
	}
}

// Review (Claude F8, Fable F10): the claim is exclusive across processes.
func TestClaimIsExclusiveAcrossProcesses(t *testing.T) {
	if dir := os.Getenv("REMOTECHAT_CLAIM_HELPER"); dir != "" {
		return
	}
	c := newClock()
	s, profileDir := openTest(t, WithClock(c.now))
	in, _ := s.Add("once")
	const n = 6
	var cmds []*exec.Cmd
	var outs []*strings.Builder
	for i := 0; i < n; i++ {
		cmd := exec.Command(os.Args[0], "-test.run=^TestClaimHelperProcess$")
		cmd.Env = append(os.Environ(), "REMOTECHAT_CLAIM_HELPER="+profileDir, "REMOTECHAT_CLAIM_ID="+in.ID, fmt.Sprintf("REMOTECHAT_CLAIM_OWNER=p%d", i))
		var out strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds, outs = append(cmds, cmd), append(outs, &out)
	}
	wins := 0
	for i, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("helper %d: %v\n%s", i, err, outs[i])
		}
		if strings.Contains(outs[i].String(), "CLAIM=won") {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("%d processes won the claim, want 1", wins)
	}
}

func TestClaimHelperProcess(t *testing.T) {
	dir := os.Getenv("REMOTECHAT_CLAIM_HELPER")
	if dir == "" {
		t.Skip("helper process only")
	}
	s, err := Open(dir, testKey)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Claim(os.Getenv("REMOTECHAT_CLAIM_ID"), os.Getenv("REMOTECHAT_CLAIM_OWNER"), 5*time.Minute)
	switch {
	case err == nil:
		fmt.Println("CLAIM=won")
	case errors.Is(err, ErrClaimed):
		fmt.Println("CLAIM=lost")
	default:
		t.Fatal(err)
	}
}
