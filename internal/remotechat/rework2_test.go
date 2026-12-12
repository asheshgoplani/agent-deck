package remotechat

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Round 2 (Fable F1): remote text stored by Mirror is bounded, so an
// intent file always stays readable.
func TestMirrorBoundsRemoteText(t *testing.T) {
	s, _ := openTest(t)
	in, _ := s.Add("x")
	if _, err := s.Claim(in.ID, "t", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HandOff(in.ID, "s-1"); err != nil {
		t.Fatal(err)
	}
	huge := strings.Repeat("é", 3<<20)
	if _, err := s.Mirror(in.ID, RemoteStatus{State: "failed", Verdict: huge, Reason: huge, LandedRowID: huge}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(in.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Reason) > maxRemoteText || len(got.Verdict) > maxRemoteText || got.LandedRowID != "" {
		t.Fatalf("stored %d/%d bytes and row id %d bytes", len(got.Reason), len(got.Verdict), len(got.LandedRowID))
	}
	if !strings.HasPrefix(got.Reason, "é") || !json.Valid([]byte(`"`+got.Reason+`"`)) {
		t.Fatal("reason cut inside a rune")
	}
}

// Round 2 (both F4/F2): a corrupt intent is set aside (kept, renamed), a
// read error that may pass is not skipped.
func TestCorruptIntentIsQuarantined(t *testing.T) {
	s, _ := openTest(t)
	bad := filepath.Join(s.Dir(), "outbox", "rc-20200101T000000-000000000000.json")
	if err := os.WriteFile(bad, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	in, _ := s.Add("x")
	if got, err := s.ClaimNext("t", time.Minute); err != nil || got == nil || got.ID != in.ID {
		t.Fatalf("ClaimNext = %+v, %v", got, err)
	}
	if _, err := os.Stat(bad); !os.IsNotExist(err) {
		t.Fatalf("corrupt intent still in the outbox: %v", err)
	}
	if b, err := os.ReadFile(bad + ".corrupt"); err != nil || string(b) != "{" {
		t.Fatalf("corrupt intent not kept aside: %q, %v", b, err)
	}
}

func TestListFailsOnUnreadableIntent(t *testing.T) {
	s, _ := openTest(t)
	in, _ := s.Add("x")
	p := filepath.Join(s.Dir(), "outbox", in.ID+".json")
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(p, 0o600)
	if os.Geteuid() == 0 {
		t.Skip("root reads mode 0 files")
	}
	if _, err := s.List(); err == nil {
		t.Fatal("List skipped an intent it could not read")
	}
	if _, err := s.ClaimNext("t", time.Minute); err == nil {
		t.Fatal("ClaimNext went past an intent it could not read")
	}
}

// Round 2 (both F3): a landed message whose row has not arrived yet stays
// visible; one older than the whole cache (trimmed) is left out.
func TestMergeTellsTrimmedFromNotYetFetched(t *testing.T) {
	c := newClock()
	s, _ := openTest(t, WithClock(c.now))
	in, _ := s.Add("just sent")
	if _, err := s.Claim(in.ID, "t", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HandOff(in.ID, "s-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Mirror(in.ID, RemoteStatus{State: "landed", LandedRowID: "u9"}); err != nil {
		t.Fatal(err)
	}
	intents, _ := s.List()
	older := raws(`{"id":"u1","kind":"user","ts":"2026-12-09T11:00:00Z"}`)
	// Cache written 10 s after the landing was seen: the row may still come.
	if msgs := Merge(older, intents, c.now().Add(10*time.Second)); len(msgs) != 2 || msgs[1].Intent == nil {
		t.Fatalf("a landed message not fetched yet vanished: %+v", msgs)
	}
	newer := raws(`{"id":"u20","kind":"user","ts":"2026-12-09T13:00:00Z"}`)
	// Cache written 5 min later and still without the row: trimmed.
	if msgs := Merge(newer, intents, c.now().Add(5*time.Minute)); len(msgs) != 1 {
		t.Fatalf("a trimmed landed message is shown again: %+v", msgs)
	}
}

// Round 2 (both F1/F5): one huge row neither empties the cache nor is lost
// silently: it is cached with its body replaced.
func TestHugeRowIsCachedWithoutBody(t *testing.T) {
	s, _ := openTest(t)
	if err := s.Apply(Page{Cursor: "c1", Turns: raws(`{"id":"u1","kind":"user","body":"hi"}`)}); err != nil {
		t.Fatal(err)
	}
	big := `{"id":"a1","kind":"assistant","ts":"2026-12-09T12:00:00Z","body":"` + strings.Repeat("x", 33<<20) + `"}`
	if err := s.Apply(Page{Cursor: "c2", Ops: []Op{{Frame: "row", Row: json.RawMessage(big)}}}); err != nil {
		t.Fatal(err)
	}
	rows := rawRows(t, s)
	if ids(rows) != "u1,a1" {
		t.Fatalf("rows = %s, want u1,a1", ids(rows))
	}
	if b, _ := rows[1]["body"].(string); len(b) > maxRowBytes || !rows[1]["truncated"].(bool) {
		t.Fatalf("huge row kept %d bytes, truncated=%v", len(b), rows[1]["truncated"])
	}
}

// Round 2 (both F2/F4/F5/F7): a moved row goes to its ts position, so the
// result does not depend on apply order and a replay is harmless.
func TestMovedRowGoesToItsTimestamp(t *testing.T) {
	base := raws(
		`{"id":"u1","kind":"user","ts":"2026-12-09T12:00:00Z"}`,
		`{"id":"q1","kind":"user","queued":true,"ts":"2026-12-09T12:00:01Z"}`,
	)
	newRows := raws(`{"id":"a1","kind":"assistant","ts":"2026-12-09T12:00:02Z"}`, `{"id":"a2","kind":"assistant","ts":"2026-12-09T12:00:09Z"}`)
	move := raws(`{"id":"q1","queued":false,"ts":"2026-12-09T12:00:05Z"}`)
	for _, p := range []Page{
		{Turns: newRows, Updates: move},
		{Ops: []Op{{Frame: "row", Row: newRows[0]}, {Frame: "update", Row: move[0]}, {Frame: "row", Row: newRows[1]}}},
		{Ops: []Op{{Frame: "row", Row: newRows[0]}, {Frame: "row", Row: newRows[1]}, {Frame: "update", Row: move[0]}}},
	} {
		s, _ := openTest(t)
		if err := s.Apply(Page{Turns: base}); err != nil {
			t.Fatal(err)
		}
		if err := s.Apply(p); err != nil {
			t.Fatal(err)
		}
		if err := s.Apply(p); err != nil { // replayed from an older cursor
			t.Fatal(err)
		}
		if got := ids(rawRows(t, s)); got != "u1,a1,q1,a2" {
			t.Fatalf("order = %s, want u1,a1,q1,a2", got)
		}
	}
}

// Round 2 (Fable F9): a second claim that is given back as not sent stays
// claimed: the first may have reached the remote.
func TestReleaseNotSentAfterEarlierClaimStaysClaimed(t *testing.T) {
	c := newClock()
	s, _ := openTest(t, WithClock(c.now))
	in, _ := s.Add("x")
	if _, err := s.Claim(in.ID, "t1", time.Minute); err != nil {
		t.Fatal(err)
	}
	c.add(2 * time.Minute) // t1 died mid-send
	if _, err := s.Claim(in.ID, "t2", time.Minute); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Release(in.ID, "t2", false); got.State != StateClaimed {
		t.Fatalf("Release(not sent) after an earlier claim = %+v", got)
	}
}

// Round 2 (Fable F9, Fable/Claude F6): a FIFO at .lock or at an intent is
// refused; a directory swapped after Open is refused by reads too.
func TestFIFOAtLockAndIntent(t *testing.T) {
	s, _ := openTest(t)
	in, _ := s.Add("x")
	p := filepath.Join(s.Dir(), "outbox", in.ID+".json")
	if err := os.Rename(p, p+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := s.Get(in.ID); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a FIFO intent was read")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Get blocked on a FIFO")
	}
	s2, _ := openTest(t)
	lock := filepath.Join(s2.Dir(), ".lock")
	if err := syscall.Mkfifo(lock, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s2.SaveDraft("x"); err == nil {
		t.Fatal("a FIFO lock was used")
	}
}

func TestReadsRefuseDirSwappedForSymlink(t *testing.T) {
	s, _ := openTest(t)
	in, _ := s.Add("x")
	elsewhere := t.TempDir()
	if err := os.Rename(s.Dir(), elsewhere+"/moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere+"/moved", s.Dir()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(in.ID); err == nil {
		t.Fatal("Get read through a swapped directory")
	}
	if _, err := s.List(); err == nil {
		t.Fatal("List read through a swapped directory")
	}
	if _, _, err := s.Rows(); err == nil {
		t.Fatal("Rows read through a swapped directory")
	}
}
