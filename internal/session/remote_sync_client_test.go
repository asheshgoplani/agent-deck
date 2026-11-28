package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSyncRemote is a remote agent-deck behind a runner's fetchSessionsFn:
// it answers `list --json --sync` with the real server code (RemoteSyncAnswer
// and RemoteSyncFocusAnswer over a journal in a temp dir), and plain
// `list --json` with the same rows as a legacy listing.
type fakeSyncRemote struct {
	mu      sync.Mutex
	journal string
	rows    map[string]RemoteSyncRow
	// old makes it a binary that predates --sync (Go's flag error, exit 2).
	old bool
	// version, when set, replaces the envelope's sync version.
	version int
	calls   [][]string
	// beforeReply runs before each sync answer (a change between pages).
	beforeReply func(call int)
}

const oldRemoteSyncRejection = "ssh command failed: exit status 2: flag provided but not defined: -sync\nUsage of list:\n  -all\n  -json\n  -stats"

func newFakeSyncRemote(t *testing.T) *fakeSyncRemote {
	t.Helper()
	return &fakeSyncRemote{journal: filepath.Join(t.TempDir(), RemoteSyncJournalName), rows: map[string]RemoteSyncRow{}}
}

func fakeSyncRow(id string, order int, status string, archived bool) RemoteSyncRow {
	return RemoteSyncRow{RemoteSessionInfo: RemoteSessionInfo{
		ID: id, Title: "title " + id, Path: "/p/" + id, Group: "g", Tool: "shell", Status: status,
		CreatedAt: time.Date(2026, 1, 1, 0, 0, order, 0, time.UTC).Format(time.RFC3339), Archived: archived,
	}, Order: order}
}

func (f *fakeSyncRemote) set(rows ...RemoteSyncRow) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range rows {
		f.rows[r.ID] = r
	}
}

func (f *fakeSyncRemote) del(ids ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, id := range ids {
		delete(f.rows, id)
	}
}

func (f *fakeSyncRemote) edit(id string, fn func(*RemoteSyncRow)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.rows[id]
	fn(&r)
	f.rows[id] = r
}

// truth is what a client should hold for scope.
func (f *fakeSyncRemote) truth(scope string) []RemoteSessionInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	var rows []RemoteSyncRow
	for _, r := range f.rows {
		if RemoteSyncScopeHas(scope, r.Archived) {
			rows = append(rows, r)
		}
	}
	sortRemoteSyncRows(rows)
	return remoteSyncInfos(rows)
}

func (f *fakeSyncRemote) sortedRows() []RemoteSyncRow {
	rows := make([]RemoteSyncRow, 0, len(f.rows))
	for _, r := range f.rows {
		rows = append(rows, r)
	}
	sortRemoteSyncRows(rows)
	return rows
}

func (f *fakeSyncRemote) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeSyncRemote) lastCall() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[len(f.calls)-1]
}

func (f *fakeSyncRemote) fn(_ context.Context, args ...string) ([]byte, []byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, append([]string(nil), args...))
	call := len(f.calls)
	hook := f.beforeReply
	f.mu.Unlock()
	if !slices.Contains(args, RemoteSyncFlag) {
		f.mu.Lock()
		defer f.mu.Unlock()
		out, err := json.Marshal(remoteSyncInfos(f.sortedRows()))
		return out, nil, err
	}
	if f.old {
		return nil, nil, errors.New(oldRemoteSyncRejection)
	}
	if hook != nil {
		hook(call)
	}
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Bool("json", false, "")
	fs.Bool("sync", false, "")
	fs.Bool("stats", false, "")
	scope := fs.String("scope", "all", "")
	cursor := fs.String("cursor", "", "")
	page := fs.String("page", "", "")
	limit := fs.Int("limit", 0, "")
	focus := fs.String("focus", "", "")
	if err := fs.Parse(args[1:]); err != nil {
		return nil, nil, fmt.Errorf("ssh command failed: exit status 2: %w", err)
	}
	focused := false
	fs.Visit(func(fl *flag.Flag) { focused = focused || fl.Name == "focus" })
	f.mu.Lock()
	defer f.mu.Unlock()
	all := f.sortedRows()
	var counts RemoteSyncCounts
	for _, r := range all {
		if r.Archived {
			counts.Archived++
		} else {
			counts.Active++
		}
	}
	req := RemoteSyncRequest{Scope: *scope, Cursor: *cursor, Page: *page, Limit: *limit}
	var env RemoteSyncEnvelope
	var err error
	if focused {
		want := map[string]bool{}
		for _, id := range strings.Split(*focus, ",") {
			if id != "" {
				want[id] = true
				req.FocusIDs = append(req.FocusIDs, id)
			}
		}
		var rows []RemoteSyncRow
		for _, r := range all {
			hot := r.Status == "running" || r.Status == "waiting" || r.Status == "starting"
			if RemoteSyncScopeHas(req.Scope, r.Archived) && (want[r.ID] || hot) {
				rows = append(rows, r)
			}
		}
		env, err = RemoteSyncFocusAnswer(f.journal, rows, req)
	} else {
		env, err = RemoteSyncAnswer(f.journal, all, req)
	}
	if err != nil {
		return nil, nil, err
	}
	env.Counts = counts
	if f.version != 0 {
		env.Sync = f.version
	}
	out, err := json.Marshal(env)
	return append(out, '\n'), nil, err
}

func newSyncTestRunner(name string, f *fakeSyncRemote) *SSHRunner {
	return &SSHRunner{name: name, Host: "user@" + name, Profile: "default", AgentDeckPath: "agent-deck", lastStderr: &lastStderrBox{}, fetchSessionsFn: f.fn}
}

func syncIDs(s []RemoteSessionInfo) []string {
	ids := make([]string, len(s))
	for i := range s {
		ids[i] = s[i].ID
	}
	return ids
}

func mustSync(t *testing.T, r *SSHRunner, scope string) RemoteSyncResult {
	t.Helper()
	res, err := r.SyncSessions(context.Background(), scope)
	if err != nil {
		t.Fatalf("SyncSessions(%s): %v", scope, err)
	}
	return res
}

func assertSynced(t *testing.T, what string, got RemoteSyncResult, want []RemoteSessionInfo) {
	t.Helper()
	g, _ := json.Marshal(got.Sessions)
	w, _ := json.Marshal(want)
	if !bytes.Equal(g, w) {
		t.Fatalf("%s: rows differ\n got: %s\nwant: %s", what, g, w)
	}
}

func argValue(args []string, name string) string {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// An old remote rejects --sync: the same call answers from a plain listing
// filtered to the scope, the verdict is remembered, and the next call goes
// straight to the plain listing.
func TestRemoteSync_OldRemoteFallsBackInSameCall(t *testing.T) {
	setupSessionXDGPathEnv(t)
	f := newFakeSyncRemote(t)
	f.old = true
	f.set(fakeSyncRow("a", 1, "idle", false), fakeSyncRow("b", 2, "stopped", true))
	r := newSyncTestRunner("old-box", f)

	res := mustSync(t, r, RemoteSyncScopeActive)
	if !res.Wire.Legacy || !slices.Equal(syncIDs(res.Sessions), []string{"a"}) {
		t.Fatalf("fallback: wire=%+v ids=%v, want legacy and [a]", res.Wire, syncIDs(res.Sessions))
	}
	if res.Counts != (RemoteSyncCounts{Active: 1, Archived: 1}) {
		t.Fatalf("counts = %+v, want 1 active 1 archived", res.Counts)
	}
	if f.callCount() != 2 {
		t.Fatalf("calls = %v, want --sync then the plain listing", f.calls)
	}
	if ok, known := r.SyncCapability(); ok || !known {
		t.Fatalf("SyncCapability = %v,%v, want false,true", ok, known)
	}
	all, _, err := r.FetchSessions(context.Background())
	if err != nil || !slices.Equal(syncIDs(all), []string{"a", "b"}) {
		t.Fatalf("FetchSessions = %v, %v", syncIDs(all), err)
	}
	if f.callCount() != 3 || slices.Contains(f.lastCall(), RemoteSyncFlag) {
		t.Fatalf("a known old remote must get one plain call, calls = %v", f.calls)
	}
}

// The verdict is re-probed when the remote's version changes.
func TestRemoteSync_CapabilityReprobedOnVersionChange(t *testing.T) {
	setupSessionXDGPathEnv(t)
	if err := RecordRemoteVersions(map[string]RemoteVersionState{"up": {Version: "1.16.41", Found: true}}); err != nil {
		t.Fatal(err)
	}
	f := newFakeSyncRemote(t)
	f.old = true
	f.set(fakeSyncRow("a", 1, "idle", false))
	r := newSyncTestRunner("up", f)
	mustSync(t, r, RemoteSyncScopeAll)
	if ok, known := r.SyncCapability(); ok || !known {
		t.Fatalf("after the rejection: %v,%v", ok, known)
	}
	if err := RecordRemoteVersions(map[string]RemoteVersionState{"up": {Version: "1.17.0", Found: true}}); err != nil {
		t.Fatal(err)
	}
	if _, known := r.SyncCapability(); known {
		t.Fatal("a version change must forget the verdict")
	}
	f.old = false
	res := mustSync(t, r, RemoteSyncScopeAll)
	if res.Wire.Legacy || !res.Wire.Full {
		t.Fatalf("upgraded remote: wire = %+v, want a full sync", res.Wire)
	}
	if ok, known := r.SyncCapability(); !ok || !known {
		t.Fatalf("after the upgrade: %v,%v", ok, known)
	}
}

// An envelope of an unknown version is not read: the call falls back.
func TestRemoteSync_UnknownEnvelopeVersionFallsBack(t *testing.T) {
	setupSessionXDGPathEnv(t)
	f := newFakeSyncRemote(t)
	f.version = 2
	f.set(fakeSyncRow("a", 1, "idle", false))
	r := newSyncTestRunner("v2-box", f)
	res := mustSync(t, r, RemoteSyncScopeAll)
	if !res.Wire.Legacy || len(res.Sessions) != 1 || f.callCount() != 2 {
		t.Fatalf("wire=%+v rows=%d calls=%v", res.Wire, len(res.Sessions), f.calls)
	}
}

// After the first full sync each change comes as a delta, and the merged
// state equals the remote's rows in scope.
func TestRemoteSync_DeltaAppliesChanges(t *testing.T) {
	setupSessionXDGPathEnv(t)
	f := newFakeSyncRemote(t)
	for i := 0; i < 20; i++ {
		f.set(fakeSyncRow(fmt.Sprintf("s%02d", i), i, "stopped", i >= 12))
	}
	r := newSyncTestRunner("delta-box", f)
	for _, scope := range []string{RemoteSyncScopeActive, RemoteSyncScopeAll} {
		res := mustSync(t, r, scope)
		if !res.Wire.Full || res.Wire.Legacy {
			t.Fatalf("%s first sync: wire = %+v, want full", scope, res.Wire)
		}
		assertSynced(t, scope+" first sync", res, f.truth(scope))
	}
	firstBytes := mustSync(t, r, RemoteSyncScopeAll)
	if firstBytes.Wire.Full || firstBytes.Wire.Upserts != 0 {
		t.Fatalf("no change: wire = %+v, want an empty delta", firstBytes.Wire)
	}

	steps := []struct {
		name string
		do   func()
	}{
		{"add", func() { f.set(fakeSyncRow("new", 5, "idle", false)) }},
		{"rename", func() { f.edit("s03", func(r *RemoteSyncRow) { r.Title = "renamed" }) }},
		{"run", func() { f.edit("s05", func(r *RemoteSyncRow) { r.Status = "running" }) }},
		{"stop", func() { f.edit("s05", func(r *RemoteSyncRow) { r.Status = "stopped" }) }},
		{"archive", func() { f.edit("s06", func(r *RemoteSyncRow) { r.Archived = true }) }},
		{"unarchive", func() { f.edit("s13", func(r *RemoteSyncRow) { r.Archived = false }) }},
		{"reorder", func() { f.edit("s00", func(r *RemoteSyncRow) { r.Order = 99 }) }},
		{"delete", func() { f.del("s07", "s14") }},
	}
	for _, st := range steps {
		st.do()
		for _, scope := range []string{RemoteSyncScopeActive, RemoteSyncScopeAll} {
			res := mustSync(t, r, scope)
			if res.Wire.Full || res.Wire.Legacy {
				t.Fatalf("%s/%s: wire = %+v, want a delta", st.name, scope, res.Wire)
			}
			if res.Wire.Upserts+res.Wire.Removed == 0 {
				t.Fatalf("%s/%s: the delta changed nothing", st.name, scope)
			}
			if res.Wire.Bytes >= firstBytes.Wire.Bytes*20 {
				t.Fatalf("%s/%s: delta of %d bytes", st.name, scope, res.Wire.Bytes)
			}
			assertSynced(t, st.name+"/"+scope, res, f.truth(scope))
			want := RemoteSyncCounts{}
			for _, s := range f.truth(RemoteSyncScopeAll) {
				if s.Archived {
					want.Archived++
				} else {
					want.Active++
				}
			}
			if res.Counts != want {
				t.Fatalf("%s/%s: counts %+v, want %+v", st.name, scope, res.Counts, want)
			}
		}
	}
	// The cursor of each call is sent on the next.
	if c := argValue(f.lastCall(), "--cursor"); c == "" {
		t.Fatalf("last call %v sent no cursor", f.lastCall())
	}
}

// A lost journal (new epoch) gets a full resync that replaces the state: a
// row deleted meanwhile does not linger.
func TestRemoteSync_EpochChangeResyncsInFull(t *testing.T) {
	setupSessionXDGPathEnv(t)
	f := newFakeSyncRemote(t)
	f.set(fakeSyncRow("a", 1, "idle", false), fakeSyncRow("b", 2, "idle", false))
	r := newSyncTestRunner("epoch-box", f)
	first := mustSync(t, r, RemoteSyncScopeAll)
	if err := os.Remove(f.journal); err != nil {
		t.Fatal(err)
	}
	f.del("b")
	res := mustSync(t, r, RemoteSyncScopeAll)
	if !res.Wire.Full {
		t.Fatalf("wire = %+v, want a full resync", res.Wire)
	}
	assertSynced(t, "after the reset", res, f.truth(RemoteSyncScopeAll))
	if len(first.Sessions) != 2 {
		t.Fatalf("first sync had %d rows", len(first.Sessions))
	}
}

// A second runner instance in a fresh process starts from the saved state
// and sends a delta.
func TestRemoteSync_StatePersistsAcrossRunners(t *testing.T) {
	setupSessionXDGPathEnv(t)
	f := newFakeSyncRemote(t)
	f.set(fakeSyncRow("a", 1, "idle", false), fakeSyncRow("b", 2, "idle", false), fakeSyncRow("c", 3, "idle", true))
	mustSync(t, newSyncTestRunner("persist-box", f), RemoteSyncScopeAll)

	resetRemoteSyncMemory()
	f.edit("b", func(r *RemoteSyncRow) { r.Title = "changed" })
	r2 := newSyncTestRunner("persist-box", f)
	if cached, ok := r2.CachedSyncSessions(RemoteSyncScopeAll); !ok || len(cached.Sessions) != 3 || cached.Counts.Archived != 1 {
		t.Fatalf("cached = %+v, %v; want the saved three rows", cached, ok)
	}
	res := mustSync(t, r2, RemoteSyncScopeAll)
	if res.Wire.Full || res.Wire.Upserts != 1 {
		t.Fatalf("second process: wire = %+v, want a one-row delta", res.Wire)
	}
	if argValue(f.lastCall(), "--cursor") == "" {
		t.Fatalf("second process sent no cursor: %v", f.lastCall())
	}
	assertSynced(t, "second process", res, f.truth(RemoteSyncScopeAll))
}

// A saved state for another host under the same name is discarded.
func TestRemoteSync_IdentityChangeDiscardsState(t *testing.T) {
	setupSessionXDGPathEnv(t)
	f := newFakeSyncRemote(t)
	f.set(fakeSyncRow("a", 1, "idle", false))
	mustSync(t, newSyncTestRunner("moved", f), RemoteSyncScopeAll)

	g := newFakeSyncRemote(t)
	g.set(fakeSyncRow("z", 1, "idle", false))
	for _, fresh := range []bool{false, true} {
		if fresh {
			resetRemoteSyncMemory() // and from the saved file
		}
		r := newSyncTestRunner("moved", g)
		r.Host = "user@elsewhere"
		res := mustSync(t, r, RemoteSyncScopeAll)
		if argValue(g.lastCall(), "--cursor") != "" && !fresh {
			t.Fatalf("a re-pointed remote was sent the old cursor: %v", g.lastCall())
		}
		if !slices.Equal(syncIDs(res.Sessions), []string{"z"}) {
			t.Fatalf("re-pointed remote holds %v, want only its own row", syncIDs(res.Sessions))
		}
		f.mu.Lock()
		f.calls = nil
		f.mu.Unlock()
		g.mu.Lock()
		g.calls = nil
		g.mu.Unlock()
	}
	// Pointing back at the first host starts over too.
	r := newSyncTestRunner("moved", f)
	res := mustSync(t, r, RemoteSyncScopeAll)
	if argValue(f.lastCall(), "--cursor") != "" || !slices.Equal(syncIDs(res.Sessions), []string{"a"}) {
		t.Fatalf("back to the first host: call %v rows %v", f.lastCall(), syncIDs(res.Sessions))
	}
}

// A full resync comes in pages; a change while paging arrives with the next
// delta; a page token the remote can no longer use restarts the resync and
// the pages before it are dropped.
func TestRemoteSync_PagingLoop(t *testing.T) {
	setupSessionXDGPathEnv(t)
	f := newFakeSyncRemote(t)
	for i := 0; i < 7; i++ {
		f.set(fakeSyncRow(fmt.Sprintf("p%d", i), i, "stopped", false))
	}
	r := newSyncTestRunner("page-box", f)
	r.syncPageLimit = 2
	f.beforeReply = func(call int) {
		if call == 2 {
			// While page two is being taken.
			f.mu.Lock()
			row := f.rows["p0"]
			row.Title = "changed while paging"
			f.rows["p0"] = row
			f.mu.Unlock()
		}
	}
	res := mustSync(t, r, RemoteSyncScopeAll)
	if !res.Wire.Full || res.Wire.Pages != 4 {
		t.Fatalf("wire = %+v, want a full resync in 4 pages", res.Wire)
	}
	if len(res.Sessions) != 7 {
		t.Fatalf("rows = %v", syncIDs(res.Sessions))
	}
	f.beforeReply = nil
	res = mustSync(t, r, RemoteSyncScopeAll)
	if res.Wire.Full {
		t.Fatalf("wire = %+v, want a delta", res.Wire)
	}
	assertSynced(t, "after paging", res, f.truth(RemoteSyncScopeAll))

	// Delta pages: five changes with a limit of two.
	for i := 1; i <= 5; i++ {
		f.edit(fmt.Sprintf("p%d", i), func(r *RemoteSyncRow) { r.Status = "idle" })
	}
	res = mustSync(t, r, RemoteSyncScopeAll)
	if res.Wire.Full || res.Wire.Pages != 3 || res.Wire.Upserts != 5 {
		t.Fatalf("delta pages: wire = %+v, want 3 pages and 5 upserts", res.Wire)
	}
	assertSynced(t, "delta pages", res, f.truth(RemoteSyncScopeAll))

	// The journal is lost between page one and two of a resync, and a row
	// from page one is deleted at the same time.
	if err := os.Remove(f.journal); err != nil {
		t.Fatal(err)
	}
	start := f.callCount()
	f.beforeReply = func(call int) {
		if call == start+2 {
			if err := os.Remove(f.journal); err != nil {
				t.Error(err)
			}
			f.mu.Lock()
			delete(f.rows, "p0")
			f.mu.Unlock()
		}
	}
	res = mustSync(t, r, RemoteSyncScopeAll)
	f.beforeReply = nil
	if !res.Wire.Full {
		t.Fatalf("wire = %+v, want a full resync", res.Wire)
	}
	assertSynced(t, "restarted resync", res, f.truth(RemoteSyncScopeAll))

	// A resync longer than the page bound fails and keeps the state.
	r.syncMaxPages = 2
	if err := os.Remove(f.journal); err != nil {
		t.Fatal(err)
	}
	if _, err := r.SyncSessions(context.Background(), RemoteSyncScopeAll); err == nil {
		t.Fatal("a resync past the page bound must fail")
	}
	cached, ok := r.CachedSyncSessions(RemoteSyncScopeAll)
	if !ok || len(cached.Sessions) != 6 {
		t.Fatalf("state after the failed resync: %v", syncIDs(cached.Sessions))
	}
}

// A focus call merges the fresh hot rows and the named ones into the state
// and drops named ids that are gone; the cursor is kept.
func TestRemoteSync_FocusMerges(t *testing.T) {
	setupSessionXDGPathEnv(t)
	f := newFakeSyncRemote(t)
	for i := 0; i < 6; i++ {
		f.set(fakeSyncRow(fmt.Sprintf("f%d", i), i, "stopped", false))
	}
	r := newSyncTestRunner("focus-box", f)
	mustSync(t, r, RemoteSyncScopeActive)
	cursor := argValue(f.lastCall(), "--cursor")
	_ = cursor

	f.edit("f1", func(r *RemoteSyncRow) { r.Status = "waiting" })
	f.edit("f2", func(r *RemoteSyncRow) { r.Title = "renamed, not hot, not named" })
	f.edit("f3", func(r *RemoteSyncRow) { r.Title = "named" })
	f.del("f4")
	res, err := r.FocusSessions(context.Background(), RemoteSyncScopeActive, []string{"f3", "f4"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(f.lastCall(), "--focus") {
		t.Fatalf("focus call = %v", f.lastCall())
	}
	byID := map[string]RemoteSessionInfo{}
	for _, s := range res.Sessions {
		byID[s.ID] = s
	}
	if byID["f1"].Status != "waiting" || byID["f3"].Title != "named" {
		t.Fatalf("focus did not merge the hot and named rows: %+v", res.Sessions)
	}
	if _, ok := byID["f4"]; ok {
		t.Fatal("a named id that is gone must be dropped")
	}
	if byID["f2"].Title == "renamed, not hot, not named" {
		t.Fatal("focus must not touch rows it was not asked for")
	}
	if res.Wire.Upserts != 2 || res.Wire.Removed != 1 {
		t.Fatalf("focus wire = %+v", res.Wire)
	}
	// Sessions holds every row of the scope; Refreshed names only the rows
	// the remote sent, so a caller can tell fresh from held.
	if got := strings.Join(slices.Sorted(slices.Values(res.Refreshed)), ","); got != "f1,f3" {
		t.Fatalf("focus refreshed = %q, want f1,f3", got)
	}
	// The next sync still sends the pre-focus cursor and brings the rest.
	res = mustSync(t, r, RemoteSyncScopeActive)
	if res.Wire.Full {
		t.Fatalf("sync after focus: wire = %+v, want a delta", res.Wire)
	}
	assertSynced(t, "sync after focus", res, f.truth(RemoteSyncScopeActive))
}

// FetchSessions goes through the sync path and returns what the plain call
// returns, so `remote sessions --json` output does not change.
func TestRemoteSync_FetchSessionsMatchesLegacy(t *testing.T) {
	setupSessionXDGPathEnv(t)
	f := newFakeSyncRemote(t)
	waitingSince := "2026-11-28T10:00:00Z"
	fav := true
	for i := 0; i < 8; i++ {
		row := fakeSyncRow(fmt.Sprintf("m%d", i), i, []string{"idle", "waiting", "running", "stopped"}[i%4], i%3 == 0)
		row.Title = fmt.Sprintf("title\x1b[31m %d", i)
		if i == 1 {
			row.WaitingSince = waitingSince
			row.Favorite = &fav
			row.ParentSessionID = "m0"
		}
		f.set(row)
	}
	legacy := newFakeSyncRemote(t)
	legacy.rows = f.rows
	legacy.old = true

	oldOut, _, err := newSyncTestRunner("legacy-box", legacy).FetchSessions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	newRunner := newSyncTestRunner("sync-box", f)
	for round := 0; round < 2; round++ {
		newOut, _, err := newRunner.FetchSessions(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(f.lastCall(), RemoteSyncFlag) {
			t.Fatalf("FetchSessions did not sync: %v", f.lastCall())
		}
		a, _ := json.MarshalIndent(oldOut, "", "  ")
		b, _ := json.MarshalIndent(newOut, "", "  ")
		if !bytes.Equal(a, b) {
			t.Fatalf("round %d: sync output differs from legacy\nlegacy: %s\nsync:   %s", round, a, b)
		}
		if strings.Contains(string(b), "\x1b") {
			t.Fatal("sync rows must be cleaned like legacy ones")
		}
	}
}

// Feed bare: a new agent acknowledges it and the channel says so; its
// pushes then carry no listing. An old agent refuses it and its pushed
// listings are still applied.
func TestRemoteChannel_FeedBare(t *testing.T) {
	t.Run("new agent acks", func(t *testing.T) {
		a := newFakeAgent(t, true, false)
		a.feedBare.Store(true)
		ch, events := newTestChannel(a.dial)
		defer ch.Close()
		ch.ensureConnected()
		if !ch.Bare() {
			t.Fatal("channel must be bare after the agent acknowledged the feed")
		}
		if a.feedRequests.Load() != 1 {
			t.Fatalf("feed requests = %d, want 1", a.feedRequests.Load())
		}
		a.push("changed")
		select {
		case ev := <-events:
			if ev.HasData {
				t.Fatal("a bare event has no data")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("no event")
		}
		// A dropped transport forgets the feed; the redial asks again.
		ch.markDown()
		if ch.Bare() {
			t.Fatal("a dropped transport must clear the bare flag")
		}
	})
	t.Run("old agent refuses", func(t *testing.T) {
		a := newFakeAgent(t, true, false)
		ch, events := newTestChannel(a.dial)
		defer ch.Close()
		ch.ensureConnected()
		if !ch.Connected() || ch.Bare() {
			t.Fatalf("connected=%v bare=%v, want connected and not bare", ch.Connected(), ch.Bare())
		}
		a.pushData(`[{"id":"s1","title":"t","status":"idle"}]`, `{"groups":[]}`)
		select {
		case ev := <-events:
			if !ev.HasData || len(ev.Sessions) != 1 {
				t.Fatalf("old agent push = %+v, want its listing", ev)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("no event")
		}
	})
}
