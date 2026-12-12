package remotechat

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// A send the remote settled without proof (typed/submitted/uncertain with
// settled: true) and one the remote no longer keeps are final.
func TestSettledAndExpiredRemoteStatesAreFinal(t *testing.T) {
	for _, st := range []RemoteStatus{{State: "submitted", Settled: true}, {State: "uncertain", Settled: true}, {State: StateExpired}} {
		s, _ := openTest(t)
		in, _ := s.Add("x")
		if _, err := s.Claim(in.ID, "t", time.Minute); err != nil {
			t.Fatal(err)
		}
		if _, err := s.HandOff(in.ID, "s-1"); err != nil {
			t.Fatal(err)
		}
		got, err := s.Mirror(in.ID, st)
		if err != nil || !got.Final() {
			t.Fatalf("Mirror(%+v) = %+v, %v; want final", st, got, err)
		}
	}
	s, _ := openTest(t)
	in, _ := s.Add("x")
	_, _ = s.Claim(in.ID, "t", time.Minute)
	_, _ = s.HandOff(in.ID, "s-1")
	if got, _ := s.Mirror(in.ID, RemoteStatus{State: "submitted"}); got.Final() {
		t.Fatal("submitted without settled is final")
	}
}

// A send the remote refused before queueing (no send_id) is held: it no
// longer blocks later messages, and the user can edit or retry it.
func TestHeldIntentIsSkippedUntilRetried(t *testing.T) {
	c := newClock()
	s, _ := openTest(t, WithClock(c.now))
	a, _ := s.Add("a")
	c.add(time.Second)
	b, _ := s.Add("b")
	if _, err := s.Claim(a.ID, "t", time.Minute); err != nil {
		t.Fatal(err)
	}
	got, err := s.Hold(a.ID, "t", "session not found")
	if err != nil || got.State != StateLocalUnsent || got.Held != "session not found" {
		t.Fatalf("Hold = %+v, %v", got, err)
	}
	next, err := s.ClaimNext("t", time.Minute)
	if err != nil || next == nil || next.ID != b.ID {
		t.Fatalf("ClaimNext = %+v, %v; want %s past the held one", next, err, b.ID)
	}
	if _, err := s.Edit(a.ID, "a2"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(a.ID); got.Held != "" {
		t.Fatalf("Edit kept Held: %+v", got)
	}
	if _, err := s.Claim(a.ID, "t", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Hold(a.ID, "t", "again"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Retry(a.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(a.ID); got.Held != "" {
		t.Fatalf("Retry kept Held: %+v", got)
	}
}

// A held intent with an earlier claim stays claimed (that claim may have
// queued it) but is skipped too.
func TestHoldAfterEarlierClaimStaysClaimed(t *testing.T) {
	c := newClock()
	s, _ := openTest(t, WithClock(c.now))
	a, _ := s.Add("a")
	_, _ = s.Claim(a.ID, "t1", time.Minute)
	c.add(2 * time.Minute)
	_, _ = s.Claim(a.ID, "t2", time.Minute)
	got, err := s.Hold(a.ID, "t2", "refused")
	if err != nil || got.State != StateClaimed || got.Held == "" {
		t.Fatalf("Hold = %+v, %v", got, err)
	}
	if next, _ := s.ClaimNext("t3", time.Minute); next != nil {
		t.Fatalf("ClaimNext took a held intent: %+v", next)
	}
}

// Stage 2 round 3 (both F1): a landed message is hidden only when the cache
// was refreshed well after the landing was seen and still lacks its row.
func TestMergeUsesLandingSeenTime(t *testing.T) {
	c := newClock()
	s, _ := openTest(t, WithClock(c.now))
	in, _ := s.Add("x")
	_, _ = s.Claim(in.ID, "t", time.Minute)
	_, _ = s.HandOff(in.ID, "s-1")
	if _, err := s.Mirror(in.ID, RemoteStatus{State: "landed", LandedRowID: "u9"}); err != nil {
		t.Fatal(err)
	}
	// The remote's clock is ahead: its rows are "newer" than the intent.
	rows := raws(`{"id":"u20","kind":"user","ts":"2026-12-09T15:00:00Z"}`)
	c.add(10 * time.Second)
	if err := s.Apply(Page{Turns: rows, Cursor: "c1"}); err != nil {
		t.Fatal(err)
	}
	r, _, updated, _ := s.Cache()
	intents, _ := s.List()
	if msgs := Merge(r, intents, updated); len(msgs) != 2 {
		t.Fatalf("a just-landed message vanished: %d messages", len(msgs))
	}
	c.add(5 * time.Minute)
	if err := s.Apply(Page{Turns: raws(`{"id":"u21","kind":"user"}`), Cursor: "c2"}); err != nil {
		t.Fatal(err)
	}
	r, _, updated, _ = s.Cache()
	if msgs := Merge(r, intents, updated); len(msgs) != 2 {
		t.Fatalf("a landed message whose row left the cache is still shown: %d messages", len(msgs))
	}
}

// Stage 2 round 3 (both F2/F3 nit): the row bound is measured on the stored
// (escaped) bytes, and a truncated row keeps its id.
func TestBoundRowMeasuresStoredBytes(t *testing.T) {
	s, _ := openTest(t)
	body := strings.Repeat("<", 300<<10) // 300 KiB, 1.8 MiB once escaped
	long := strings.Repeat("i", 2000)
	if err := s.Apply(Page{Turns: []json.RawMessage{
		json.RawMessage(`{"id":"a","kind":"user","body":"` + body + `"}`),
		json.RawMessage(`{"id":"` + long + `","kind":"user","body":"` + strings.Repeat("x", 2<<20) + `"}`),
	}}); err != nil {
		t.Fatal(err)
	}
	rows := rawRows(t, s)
	if len(rows) != 2 {
		t.Fatalf("%d rows", len(rows))
	}
	if rows[0]["truncated"] != true {
		t.Fatal("an escaped row over the bound was kept whole")
	}
	if rows[1]["id"] != long {
		t.Fatal("a truncated row lost its id")
	}
}
