package remotechat

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var testKey = Key{Remote: "box", Profile: "default", Session: "abc-123"}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newClock() *clock { return &clock{t: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)} }

func openTest(t *testing.T, opts ...Option) (*Store, string) {
	t.Helper()
	profileDir := t.TempDir()
	s, err := Open(profileDir, testKey, opts...)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return s, profileDir
}

func TestKeyValidate(t *testing.T) {
	bad := []Key{
		{"", "p", "s"}, {"r", "", "s"}, {"r", "p", ""},
		{"..", "p", "s"}, {"r", ".", "s"}, {"-r", "p", "s"},
		{"r", "p", "a/b"}, {"r", "p", "../x"}, {"r", "p", strings.Repeat("a", 129)},
		{"r p", "p", "s"},
	}
	for _, k := range bad {
		if err := k.Validate(); err == nil {
			t.Errorf("Validate(%+v) = nil, want error", k)
		}
		if _, err := Open(t.TempDir(), k); err == nil {
			t.Errorf("Open(%+v) = nil error", k)
		}
	}
	if err := testKey.Validate(); err != nil {
		t.Fatalf("Validate(good) = %v", err)
	}
}

func TestOpenLayoutIsPrivate(t *testing.T) {
	s, profileDir := openTest(t)
	want := filepath.Join(profileDir, DirName, "box", "default", "abc-123")
	if s.Dir() != want {
		t.Fatalf("Dir = %s, want %s", s.Dir(), want)
	}
	for _, d := range []string{
		filepath.Join(profileDir, DirName), filepath.Join(profileDir, DirName, "box"),
		filepath.Join(profileDir, DirName, "box", "default"), want, filepath.Join(want, "outbox"),
	} {
		fi, err := os.Stat(d)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o700 {
			t.Errorf("%s mode %v, want 0700", d, fi.Mode().Perm())
		}
	}
	if err := s.SaveDraft("hello"); err != nil {
		t.Fatal(err)
	}
	in, err := s.Add("first")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Apply(Page{Turns: []json.RawMessage{json.RawMessage(`{"id":"r1","kind":"user","body":"x"}`)}, Cursor: "abc_-1"}); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"draft.txt", filepath.Join("outbox", in.ID+".json"), "cache.jsonl", ".lock"} {
		fi, err := os.Stat(filepath.Join(s.Dir(), f))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v, want 0600", f, fi.Mode().Perm())
		}
	}
}

func TestOpenNarrowsWideDir(t *testing.T) {
	profileDir := t.TempDir()
	root := filepath.Join(profileDir, DirName)
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(profileDir, testKey); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(root)
	if fi.Mode().Perm() != 0o700 {
		t.Fatalf("mode %v, want 0700", fi.Mode().Perm())
	}
}

func TestOpenRefusesSymlinkedDir(t *testing.T) {
	profileDir := t.TempDir()
	elsewhere := t.TempDir()
	if err := os.Mkdir(filepath.Join(profileDir, DirName), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(profileDir, DirName, "box")); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(profileDir, testKey); err == nil {
		t.Fatal("Open through a symlinked remote dir succeeded")
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Fatalf("Open wrote through the symlink: %v", entries)
	}
}

func TestDraftRefusesSymlinkedFile(t *testing.T) {
	s, _ := openTest(t)
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("do not read"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(s.Dir(), "draft.txt")); err != nil {
		t.Fatal(err)
	}
	if d, err := s.Draft(); err == nil {
		t.Fatalf("Draft read through a symlink: %q", d)
	}
	if err := s.SaveDraft("mine"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(secret); string(b) != "do not read" {
		t.Fatalf("SaveDraft wrote through the symlink: %q", b)
	}
	if d, err := s.Draft(); err != nil || d != "mine" {
		t.Fatalf("Draft = %q, %v", d, err)
	}
}

func TestDraftSurvivesReopen(t *testing.T) {
	s, profileDir := openTest(t)
	if d, err := s.Draft(); err != nil || d != "" {
		t.Fatalf("empty Draft = %q, %v", d, err)
	}
	if err := s.SaveDraft("half a thought\nline 2"); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(profileDir, testKey)
	if err != nil {
		t.Fatal(err)
	}
	if d, _ := s2.Draft(); d != "half a thought\nline 2" {
		t.Fatalf("Draft after reopen = %q", d)
	}
	if err := s2.SaveDraft(""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s2.Dir(), "draft.txt")); !os.IsNotExist(err) {
		t.Fatalf("empty SaveDraft left the file: %v", err)
	}
	other, err := Open(profileDir, Key{Remote: "box", Profile: "default", Session: "other"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveDraft("a"); err != nil {
		t.Fatal(err)
	}
	if d, _ := other.Draft(); d != "" {
		t.Fatalf("drafts leak across sessions: %q", d)
	}
}

func TestEditAndCancelOnlyWhileUnsent(t *testing.T) {
	c := newClock()
	s, _ := openTest(t, WithClock(c.now))
	in, err := s.Add("hello")
	if err != nil {
		t.Fatal(err)
	}
	if !intentIDRE.MatchString(in.ID) || in.State != StateLocalUnsent {
		t.Fatalf("Add = %+v", in)
	}
	if _, err := s.Edit(in.ID, "hello there"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(in.ID); got.Text != "hello there" {
		t.Fatalf("Edit not saved: %+v", got)
	}
	if _, err := s.Add("  \n"); err == nil {
		t.Fatal("Add accepted a blank message")
	}
	if _, err := s.Claim(in.ID, "tui-1", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Edit(in.ID, "changed"); !errors.Is(err, ErrNotEditable) {
		t.Fatalf("Edit of a claimed intent = %v, want ErrNotEditable", err)
	}
	if err := s.Cancel(in.ID); !errors.Is(err, ErrNotEditable) {
		t.Fatalf("Cancel of a claimed intent = %v", err)
	}
	// Released claims keep the text fixed: the remote may hold it.
	if _, err := s.Release(in.ID, "tui-1", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Edit(in.ID, "changed"); !errors.Is(err, ErrNotEditable) {
		t.Fatalf("Edit after Release = %v, want ErrNotEditable", err)
	}
	other, _ := s.Add("second")
	if err := s.Cancel(other.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(other.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after Cancel = %v", err)
	}
	if _, err := s.Get("../../etc/passwd"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get of a path id = %v", err)
	}
}

// Two TUIs (separate Stores, separate lock descriptors) racing for one
// intent: exactly one holds the claim.
func TestClaimIsExclusiveAcrossStores(t *testing.T) {
	c := newClock()
	s, profileDir := openTest(t, WithClock(c.now))
	in, err := s.Add("once")
	if err != nil {
		t.Fatal(err)
	}
	const n = 8
	var wg sync.WaitGroup
	wins := make(chan string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			st, err := Open(profileDir, testKey, WithClock(c.now))
			if err != nil {
				t.Error(err)
				return
			}
			owner := "tui-" + string(rune('a'+i))
			got, err := st.Claim(in.ID, owner, time.Minute)
			if err == nil {
				wins <- got.Owner
			} else if !errors.Is(err, ErrClaimed) {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	close(wins)
	var owners []string
	for o := range wins {
		owners = append(owners, o)
	}
	if len(owners) != 1 {
		t.Fatalf("%d claims won (%v), want exactly 1", len(owners), owners)
	}
	got, _ := s.Get(in.ID)
	if got.Owner != owners[0] || got.Claims != 1 {
		t.Fatalf("saved claim %+v, winner %s", got, owners[0])
	}
}

func TestClaimNextKeepsOrder(t *testing.T) {
	c := newClock()
	s, _ := openTest(t, WithClock(c.now))
	a, _ := s.Add("a")
	c.add(time.Second)
	b, _ := s.Add("b")
	got, err := s.ClaimNext("tui-1", time.Minute)
	if err != nil || got == nil || got.ID != a.ID {
		t.Fatalf("ClaimNext = %+v, %v; want %s", got, err, a.ID)
	}
	// Another TUI may not jump ahead of a live claim.
	if got, err := s.ClaimNext("tui-2", time.Minute); err != nil || got != nil {
		t.Fatalf("ClaimNext behind a live claim = %+v, %v", got, err)
	}
	if _, err := s.HandOff(a.ID, "s-1"); err != nil {
		t.Fatal(err)
	}
	got, err = s.ClaimNext("tui-2", time.Minute)
	if err != nil || got == nil || got.ID != b.ID {
		t.Fatalf("ClaimNext after hand-off = %+v, %v; want %s", got, err, b.ID)
	}
	if got, _ := s.ClaimNext("tui-2", time.Minute); got == nil || got.ID != b.ID || got.Claims != 2 {
		t.Fatalf("owner re-claim = %+v", got)
	}
}

func TestExpiredClaimIsRetriedUnderSameKey(t *testing.T) {
	c := newClock()
	s, _ := openTest(t, WithClock(c.now))
	in, _ := s.Add("x")
	if _, err := s.Claim(in.ID, "tui-1", time.Minute); err != nil {
		t.Fatal(err)
	}
	// tui-1 died. Within the lease nobody else may take it.
	if _, err := s.Claim(in.ID, "tui-2", time.Minute); !errors.Is(err, ErrClaimed) {
		t.Fatalf("Claim during a live lease = %v", err)
	}
	c.add(2 * time.Minute)
	got, err := s.Claim(in.ID, "tui-2", time.Minute)
	if err != nil {
		t.Fatalf("Claim after the lease = %v", err)
	}
	if got.ID != in.ID || got.Owner != "tui-2" || got.Text != "x" || got.Claims != 2 {
		t.Fatalf("re-claim = %+v", got)
	}
	first := parseStamp(got.FirstClaimAt)
	if !first.Equal(newClock().t) {
		t.Fatalf("FirstClaimAt moved: %v", first)
	}
}

func TestStaleClaimBecomesUncertain(t *testing.T) {
	c := newClock()
	s, _ := openTest(t, WithClock(c.now))
	in, _ := s.Add("x")
	if _, err := s.Claim(in.ID, "tui-1", time.Minute); err != nil {
		t.Fatal(err)
	}
	c.add(KeyWindow + time.Minute)
	got, err := s.Claim(in.ID, "tui-2", time.Minute)
	if !errors.Is(err, ErrUncertain) {
		t.Fatalf("Claim past KeyWindow = %+v, %v; want ErrUncertain", got, err)
	}
	saved, _ := s.Get(in.ID)
	if saved.State != StateUncertain || !saved.Final() {
		t.Fatalf("saved = %+v, want uncertain", saved)
	}
	if got, err := s.ClaimNext("tui-2", time.Minute); err != nil || got != nil {
		t.Fatalf("ClaimNext returned an uncertain intent: %+v, %v", got, err)
	}
	// A late answer with a send_id still resolves it.
	if got, err := s.HandOff(in.ID, "s-9"); err != nil || got.State != StateHandedOff {
		t.Fatalf("HandOff of uncertain = %+v, %v", got, err)
	}
}

func TestClaimNextMarksStaleClaimsUncertain(t *testing.T) {
	c := newClock()
	s, _ := openTest(t, WithClock(c.now))
	a, _ := s.Add("a")
	if _, err := s.Claim(a.ID, "tui-1", time.Minute); err != nil {
		t.Fatal(err)
	}
	c.add(KeyWindow + time.Hour)
	b, _ := s.Add("b")
	got, err := s.ClaimNext("tui-2", time.Minute)
	if err != nil || got == nil || got.ID != b.ID {
		t.Fatalf("ClaimNext = %+v, %v; want %s", got, err, b.ID)
	}
	if saved, _ := s.Get(a.ID); saved.State != StateUncertain {
		t.Fatalf("stale claim = %+v", saved)
	}
}

func TestHandOffAndMirror(t *testing.T) {
	c := newClock()
	s, _ := openTest(t, WithClock(c.now))
	in, _ := s.Add("x")
	if _, err := s.HandOff(in.ID, "s-1"); !errors.Is(err, ErrNotClaimable) {
		t.Fatalf("HandOff of an unclaimed intent = %v", err)
	}
	if _, err := s.Mirror(in.ID, RemoteStatus{State: "queued"}); !errors.Is(err, ErrNotClaimable) {
		t.Fatalf("Mirror before hand-off = %v", err)
	}
	if _, err := s.Claim(in.ID, "tui-1", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HandOff(in.ID, "s-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HandOff(in.ID, "s-1"); err != nil {
		t.Fatalf("repeat HandOff = %v", err)
	}
	if _, err := s.HandOff(in.ID, "s-2"); !errors.Is(err, ErrSendID) {
		t.Fatalf("HandOff with another send_id = %v", err)
	}
	if got, _ := s.Mirror(in.ID, RemoteStatus{State: "typing", Verdict: "queued"}); got.Final() {
		t.Fatal("typing is final")
	}
	got, err := s.Mirror(in.ID, RemoteStatus{State: "landed", Verdict: "delivered", LandedRowID: "u-1"})
	if err != nil || !got.Final() || got.LandedRowID != "u-1" {
		t.Fatalf("Mirror landed = %+v, %v", got, err)
	}
	// A final state does not move back.
	if got, _ := s.Mirror(in.ID, RemoteStatus{State: "typing"}); got.RemoteState != "landed" {
		t.Fatalf("final state moved: %+v", got)
	}
	if err := s.Dismiss(in.ID); err != nil {
		t.Fatal(err)
	}
	other, _ := s.Add("y")
	if err := s.Dismiss(other.ID); err == nil {
		t.Fatal("Dismiss removed a pending intent")
	}
}

func TestPruneRemovesOldFinalOnly(t *testing.T) {
	c := newClock()
	s, _ := openTest(t, WithClock(c.now))
	done, _ := s.Add("done")
	pending, _ := s.Add("pending")
	if _, err := s.Claim(done.ID, "t", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HandOff(done.ID, "s-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Mirror(done.ID, RemoteStatus{State: "failed", Reason: "target not running"}); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.Prune(time.Hour); n != 0 {
		t.Fatalf("Prune removed %d fresh intents", n)
	}
	c.add(2 * time.Hour)
	if n, err := s.Prune(time.Hour); err != nil || n != 1 {
		t.Fatalf("Prune = %d, %v; want 1", n, err)
	}
	list, _ := s.List()
	if len(list) != 1 || list[0].ID != pending.ID {
		t.Fatalf("after Prune: %+v", list)
	}
}

func TestOutboxSurvivesReopenAndIgnoresJunk(t *testing.T) {
	c := newClock()
	s, profileDir := openTest(t, WithClock(c.now))
	a, _ := s.Add("a")
	c.add(time.Second)
	b, _ := s.Add("b")
	for name, body := range map[string]string{"junk.json": "{}", "rc-bad.json": "{}", "note.txt": "x"} {
		if err := os.WriteFile(filepath.Join(s.Dir(), "outbox", name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s2, err := Open(profileDir, testKey)
	if err != nil {
		t.Fatal(err)
	}
	list, err := s2.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != a.ID || list[1].ID != b.ID {
		t.Fatalf("List after reopen = %+v", list)
	}
}

func rawRows(t *testing.T, s *Store) []map[string]any {
	t.Helper()
	rows, _, err := s.Rows()
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, r := range rows {
		var m map[string]any
		if err := json.Unmarshal(r, &m); err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

func ids(rows []map[string]any) string {
	var v []string
	for _, r := range rows {
		v = append(v, r["id"].(string))
	}
	return strings.Join(v, ",")
}

func raws(v ...string) []json.RawMessage {
	out := make([]json.RawMessage, len(v))
	for i, s := range v {
		out[i] = json.RawMessage(s)
	}
	return out
}

func TestApplyMergesByID(t *testing.T) {
	s, _ := openTest(t)
	err := s.Apply(Page{Reset: true, Cursor: "c1", Turns: raws(
		`{"id":"u1","kind":"user","body":"hi"}`,
		`{"id":"t1","kind":"tool","finished":false,"meta":{"tool_name":"Bash"},"x_future":1}`,
		`{"id":"q1","kind":"user","queued":true,"body":"later"}`,
		`{"id":"a1","kind":"assistant","body":"hello"}`,
	)})
	if err != nil {
		t.Fatal(err)
	}
	err = s.Apply(Page{Cursor: "c2",
		Turns:   raws(`{"id":"a1","kind":"assistant","body":"hello, world"}`, `{"id":"a2","kind":"assistant","body":"more"}`),
		Updates: raws(`{"id":"t1","finished":true,"meta":{"exit_code":0}}`, `{"id":"q1","queued":false,"ts":"2026-12-09T12:00:05Z"}`, `{"id":"nope","body":"ignored"}`),
		Removed: []string{"u1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	rows := rawRows(t, s)
	// Without row timestamps a moved row goes to the end
	// (TestMovedRowGoesToItsTimestamp covers the ts placement).
	if got := ids(rows); got != "t1,a1,a2,q1" {
		t.Fatalf("order = %s, want t1,a1,a2,q1", got)
	}
	t1 := rows[0]
	if t1["finished"] != true || t1["x_future"] != float64(1) {
		t.Fatalf("t1 = %v", t1)
	}
	meta := t1["meta"].(map[string]any)
	if meta["tool_name"] != "Bash" || meta["exit_code"] != float64(0) {
		t.Fatalf("meta not merged: %v", meta)
	}
	if rows[1]["body"] != "hello, world" {
		t.Fatalf("a1 not replaced: %v", rows[1])
	}
	if _, cursor, _ := s.Rows(); cursor != "c2" {
		t.Fatalf("cursor = %q", cursor)
	}
}

func TestApplyResetAndClear(t *testing.T) {
	s, _ := openTest(t)
	if err := s.Apply(Page{Cursor: "c1", Turns: raws(`{"id":"a"}`, `{"id":"b"}`)}); err != nil {
		t.Fatal(err)
	}
	if err := s.Apply(Page{Reset: true, Turns: raws(`{"id":"c"}`)}); err != nil {
		t.Fatal(err)
	}
	rows, cursor, _ := s.Rows()
	if len(rows) != 1 || cursor != "" {
		t.Fatalf("after Reset without cursor: %d rows, cursor %q", len(rows), cursor)
	}
	if err := s.SaveDraft("keep me"); err != nil {
		t.Fatal(err)
	}
	in, _ := s.Add("keep me too")
	if err := s.ClearCache(); err != nil {
		t.Fatal(err)
	}
	rows, cursor, _ = s.Rows()
	if len(rows) != 0 || cursor != "" {
		t.Fatalf("after ClearCache: %d rows, cursor %q", len(rows), cursor)
	}
	if d, _ := s.Draft(); d != "keep me" {
		t.Fatalf("ClearCache dropped the draft: %q", d)
	}
	if _, err := s.Get(in.ID); err != nil {
		t.Fatalf("ClearCache dropped the outbox: %v", err)
	}
}

func TestApplyRefusesBadCursorAndCapsRows(t *testing.T) {
	s, _ := openTest(t, WithMaxRows(3))
	for _, c := range []string{"a b", "x;rm", "c\n", "ü"} {
		if err := s.Apply(Page{Cursor: c}); err == nil {
			t.Errorf("Apply accepted cursor %q", c)
		}
	}
	if err := s.Apply(Page{Turns: raws(`{"id":"1"}`, `{"id":"2"}`, `{"id":"3"}`, `{"id":"4"}`, `{"id":"5"}`)}); err != nil {
		t.Fatal(err)
	}
	if got := ids(rawRows(t, s)); got != "3,4,5" {
		t.Fatalf("capped rows = %s", got)
	}
}

func TestRowsSkipsTornLines(t *testing.T) {
	s, _ := openTest(t)
	body := `{"cursor":"k1"}` + "\n" + `{"id":"a","body":"ok"}` + "\n" + `{"id":"b","bo` + "\n" + `{"kind":"no id"}` + "\n" + `{"id":"c"}` + "\n"
	if err := os.WriteFile(filepath.Join(s.Dir(), "cache.jsonl"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ids(rawRows(t, s)); got != "a,c" {
		t.Fatalf("rows = %s", got)
	}
}

func TestFramesPage(t *testing.T) {
	p, resync, err := FramesPage(raws(
		`{"frame":"row","row":{"id":"a","kind":"user"}}`,
		`{"frame":"status","running":true}`,
		`{"frame":"update","row":{"id":"a","body":"x"},"cursor":"k1"}`,
		`{"frame":"delivery","send_id":"s","state":"landed","verdict":"delivered"}`,
		`{"frame":"remove","id":"z","cursor":"k2"}`,
	))
	if err != nil || resync {
		t.Fatalf("FramesPage = %v, %v", resync, err)
	}
	if len(p.Ops) != 3 || p.Ops[0].Frame != "row" || p.Ops[1].Frame != "update" || p.Ops[2].ID != "z" || p.Cursor != "k2" {
		t.Fatalf("page = %+v", p)
	}
	_, resync, err = FramesPage(raws(`{"frame":"row","row":{"id":"a"}}`, `{"frame":"resync_required","reason":"source_moved"}`))
	if err != nil || !resync {
		t.Fatalf("resync = %v, %v", resync, err)
	}
}

func TestMergeJoinsLandedIntentWithItsRow(t *testing.T) {
	c := newClock()
	s, _ := openTest(t, WithClock(c.now))
	landed, _ := s.Add("sent and landed")
	c.add(time.Second)
	waiting, _ := s.Add("still queued")
	if _, err := s.Claim(landed.ID, "t", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HandOff(landed.ID, "s-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Mirror(landed.ID, RemoteStatus{State: "landed", LandedRowID: "u2"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Apply(Page{Turns: raws(`{"id":"u1","kind":"user"}`, `{"id":"u2","kind":"user","body":"sent and landed"}`, `{"id":"a2","kind":"assistant"}`)}); err != nil {
		t.Fatal(err)
	}
	rows, _, _ := s.Rows()
	intents, _ := s.List()
	msgs := Merge(rows, intents, time.Time{})
	if len(msgs) != 4 {
		t.Fatalf("%d messages, want 4 (3 rows + 1 pending): %+v", len(msgs), msgs)
	}
	if msgs[1].Intent == nil || msgs[1].Intent.ID != landed.ID || msgs[1].Row == nil {
		t.Fatalf("landed intent not joined to its row: %+v", msgs[1])
	}
	if msgs[3].Row != nil || msgs[3].Intent == nil || msgs[3].Intent.ID != waiting.ID {
		t.Fatalf("pending intent not last: %+v", msgs[3])
	}
}
