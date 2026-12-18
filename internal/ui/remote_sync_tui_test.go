package ui

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// fakeSyncRunner speaks the sync protocol (remoteSyncRunner) from canned
// rows and records every call it gets, in order.
type fakeSyncRunner struct {
	stubFetchRunner
	mu       *sync.Mutex
	calls    *[]string
	active   *[]session.RemoteSessionInfo
	archived *[]session.RemoteSessionInfo
	focus    *[]session.RemoteSessionInfo
	counts   session.RemoteSyncCounts
	known    bool
}

func newFakeSyncRunner(active, archived, focus []session.RemoteSessionInfo) fakeSyncRunner {
	return fakeSyncRunner{
		stubFetchRunner: stubFetchRunner{name: "dev"},
		mu:              &sync.Mutex{},
		calls:           &[]string{},
		active:          &active,
		archived:        &archived,
		focus:           &focus,
		counts:          session.RemoteSyncCounts{Active: len(active), Archived: len(archived)},
		known:           true,
	}
}

func (r fakeSyncRunner) record(call string) {
	r.mu.Lock()
	*r.calls = append(*r.calls, call)
	r.mu.Unlock()
}

func (r fakeSyncRunner) Calls() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), *r.calls...)
}

func (r fakeSyncRunner) FetchSessions(context.Context) ([]session.RemoteSessionInfo, *session.ListStats, error) {
	r.record("fetch")
	return append(append([]session.RemoteSessionInfo(nil), *r.active...), *r.archived...), nil, nil
}

func (r fakeSyncRunner) SyncSessions(_ context.Context, scope string) (session.RemoteSyncResult, error) {
	r.record("sync:" + scope)
	var rows []session.RemoteSessionInfo
	switch scope {
	case session.RemoteSyncScopeActive:
		rows = append(rows, *r.active...)
	case session.RemoteSyncScopeArchived:
		rows = append(rows, *r.archived...)
	default:
		rows = append(append(rows, *r.active...), *r.archived...)
	}
	return session.RemoteSyncResult{Sessions: rows, Counts: r.counts, Wire: session.RemoteSyncWire{Upserts: len(rows)}}, nil
}

// FocusSessions follows SSHRunner.FocusSessions: Sessions is every row the
// client holds for the scope (the active rows here, as if saved by an
// earlier process) with the focus rows merged in, and Refreshed names only
// the rows the remote sent.
func (r fakeSyncRunner) FocusSessions(_ context.Context, scope string, ids []string) (session.RemoteSyncResult, error) {
	r.record("focus:" + scope + ":" + strings.Join(ids, ","))
	sent := make(map[string]session.RemoteSessionInfo, len(*r.focus))
	refreshed := make([]string, 0, len(*r.focus))
	for _, rs := range *r.focus {
		sent[rs.ID] = rs
		refreshed = append(refreshed, rs.ID)
	}
	var rows []session.RemoteSessionInfo
	held := *r.active
	switch scope {
	case session.RemoteSyncScopeArchived:
		held = *r.archived
	case session.RemoteSyncScopeAll:
		held = append(append([]session.RemoteSessionInfo(nil), *r.active...), *r.archived...)
	}
	for _, rs := range held {
		if f, ok := sent[rs.ID]; ok {
			rs = f
			delete(sent, rs.ID)
		}
		rows = append(rows, rs)
	}
	for _, rs := range *r.focus {
		if _, ok := sent[rs.ID]; ok {
			rows = append(rows, rs)
		}
	}
	return session.RemoteSyncResult{Sessions: rows, Counts: r.counts, Wire: session.RemoteSyncWire{Upserts: len(refreshed)}, Refreshed: refreshed}, nil
}

func (r fakeSyncRunner) SyncCapability() (bool, bool) { return r.known, r.known }

func newSyncHome(t *testing.T, runner fakeSyncRunner) *Home {
	t.Helper()
	withTempAgentDeckHome(t, `
[remotes.dev]
host = "test@invalid"

[remotes.prod]
host = "prod@invalid"
`)
	h := newTestHomeWithItems(160, 40, nil)
	t.Cleanup(h.cancel)
	h.remoteSessionRefreshSec = 15
	h.newRemoteFetchRunner = func(string, session.RemoteConfig) remoteFetchRunner { return runner }
	h.seedRemotePolls(map[string]session.RemoteConfig{"dev": {Host: "test@invalid"}, "prod": {Host: "prod@invalid"}})
	return h
}

var syncTestRemotes = []string{"dev", "prod"}

func pollDev(h *Home) remoteSessionsFetchedMsg {
	return h.fetchOneRemote(1, "dev", session.RemoteConfig{Host: "test@invalid"}, syncTestRemotes)
}

func remoteRowText(h *Home, rs session.RemoteSessionInfo) string {
	var b strings.Builder
	h.renderRemoteSessionItem(&b, remoteItem(&rs), false)
	return b.String()
}

func remoteHeaderText(h *Home) string {
	var b strings.Builder
	h.renderRemoteGroupItem(&b, session.Item{Type: session.ItemTypeRemoteGroup, RemoteName: "dev", Path: "remotes/dev"}, false, 0)
	return stripAnsi(b.String())
}

func remoteIDs(rows []session.RemoteSessionInfo) string {
	ids := make([]string, 0, len(rows))
	for _, rs := range rows {
		ids = append(ids, rs.ID)
	}
	return strings.Join(ids, ",")
}

// Cold start: the host's first poll refreshes its hot rows (running,
// waiting, the selected row...) from the cached snapshot first and paints
// them before the active sync runs; the cached rest stays until it lands.
func TestRemoteSyncTUI_ColdStartAppliesFocusRowsBeforeActiveSync(t *testing.T) {
	fresh := session.RemoteSessionInfo{ID: "hot", Title: "conductor", Status: "waiting", RemoteName: "dev"}
	runner := newFakeSyncRunner(
		[]session.RemoteSessionInfo{fresh, {ID: "calm", Title: "calm", Status: "idle"}},
		nil,
		[]session.RemoteSessionInfo{fresh},
	)
	h := newSyncHome(t, runner)
	delete(h.remoteSessions, "dev") // the startup snapshot loads before the first poll seeds the host
	h.applyRemoteSessionsSnapshot(remoteSessionsCache{
		SavedAt: time.Now().Add(-time.Minute),
		Sessions: map[string][]session.RemoteSessionInfo{"dev": {
			{ID: "hot", Title: "conductor", Status: "running"},
			{ID: "calm", Title: "calm", Status: "idle"},
		}},
	})

	msg := pollDev(h)
	if !msg.focus || msg.then == nil {
		t.Fatalf("first poll must return the focus pass first, got focus=%v then=%v", msg.focus, msg.then != nil)
	}
	if got := runner.Calls(); strings.Join(got, " ") != "focus:active:hot" {
		t.Fatalf("calls before the paint = %q, want only the focus of the cached hot row", got)
	}
	_, cont := h.Update(msg)
	if cont == nil {
		t.Fatal("the focus result must hand back the rest of the poll")
	}
	h.remoteSessionsMu.RLock()
	rows := append([]session.RemoteSessionInfo(nil), h.remoteSessions["dev"]...)
	h.remoteSessionsMu.RUnlock()
	if remoteIDs(rows) != "hot,calm" || rows[0].Status != "waiting" {
		t.Fatalf("after the focus paint rows = %+v, want hot refreshed to waiting and calm kept", rows)
	}
	if got := stripAnsi(remoteRowText(h, rows[0])); strings.Contains(got, "last known") || strings.Contains(got, "?") {
		t.Fatalf("a focus-refreshed row must render live, got %q", got)
	}
	if got := stripAnsi(remoteRowText(h, rows[1])); !strings.Contains(got, "last known") {
		t.Fatalf("a row still from the startup snapshot must say so, got %q", got)
	}

	final, ok := cont().(remoteSessionsFetchedMsg)
	if !ok || final.focus {
		t.Fatalf("the continuation must be the full poll result, got %#v", final)
	}
	if got := runner.Calls(); strings.Join(got, " ") != "focus:active:hot sync:active" {
		t.Fatalf("calls = %q, want the focus then the active sync", got)
	}
	h.Update(final)
	h.remoteSessionsMu.RLock()
	active := h.remotePollActive["dev"]
	h.remoteSessionsMu.RUnlock()
	if active {
		t.Fatal("the poll slot must be free once the full poll landed")
	}

	// Later polls of the same host go straight to the delta.
	if msg := pollDev(h); msg.focus {
		t.Fatal("only the first poll of a host runs the focus pass")
	}
}

// The active view never asks for archived rows; the remote's totals still
// arrive. Opening the archived view polls at once, with the archived scope;
// leaving it keeps those rows but stops asking for them.
func TestRemoteSyncTUI_ArchivedFetchedOnlyInArchivedView(t *testing.T) {
	runner := newFakeSyncRunner(
		[]session.RemoteSessionInfo{{ID: "a1", Title: "live", Status: "idle"}},
		[]session.RemoteSessionInfo{{ID: "z1", Title: "old", Status: "stopped", Archived: true}, {ID: "z2", Title: "older", Status: "stopped", Archived: true}},
		nil,
	)
	h := newSyncHome(t, runner)
	h.remoteFocusPrimed = map[string]bool{"dev": true}

	h.Update(pollDev(h))
	if got := runner.Calls(); strings.Join(got, " ") != "sync:active" {
		t.Fatalf("active view calls = %q, want only the active scope", got)
	}
	h.remoteSessionsMu.RLock()
	rows := remoteIDs(h.remoteSessions["dev"])
	h.remoteSessionsMu.RUnlock()
	if rows != "a1" {
		t.Fatalf("rows = %q, want the active row only", rows)
	}
	if n, known := h.remoteArchivedCount("dev"); !known || n != 2 {
		t.Fatalf("archived count = %d (known %v), want 2 from the sync counts", n, known)
	}
	h.rebuildFlatItems()
	if got := remoteHeaderText(h); !strings.Contains(got, "remotes/dev (1)") {
		t.Fatalf("active header must count the active row only:\n%s", got)
	}
	preview := stripAnsi(h.renderRemotePreview(session.Item{Type: session.ItemTypeRemoteGroup, RemoteName: "dev", Path: "remotes/dev"}, 100, 30))
	if !strings.Contains(preview, "1 sessions · 2 archived") {
		t.Fatalf("host preview must say how many archived rows wait:\n%s", preview)
	}

	if cmd := h.changeStatusFilter(FilterModeArchived); cmd == nil {
		t.Fatal("opening the archived view must start a poll")
	}
	if !h.remoteArchivedView.Load() {
		t.Fatal("poll goroutines must see the archived view open")
	}
	h.Update(pollDev(h))
	if got := runner.Calls(); strings.Join(got, " ") != "sync:active sync:active sync:archived" {
		t.Fatalf("archived view calls = %q, want the archived scope too", got)
	}
	h.rebuildFlatItems()
	var shown []string
	for _, it := range h.flatItems {
		if it.Type == session.ItemTypeRemoteSession {
			shown = append(shown, it.RemoteSession.ID)
		}
	}
	if strings.Join(shown, ",") != "z1,z2" {
		t.Fatalf("archived view rows = %v, want z1,z2", shown)
	}

	h.changeStatusFilter(FilterModeArchived) // back to the active view
	if h.remoteArchivedView.Load() {
		t.Fatal("leaving the archived view must stop archived polls")
	}
	h.Update(pollDev(h))
	if got := runner.Calls(); got[len(got)-1] != "sync:active" || len(got) != 4 {
		t.Fatalf("calls after leaving = %q, want one more active sync only", got)
	}
	h.remoteSessionsMu.RLock()
	rows = remoteIDs(h.remoteSessions["dev"])
	h.remoteSessionsMu.RUnlock()
	if rows != "a1,z1,z2" {
		t.Fatalf("rows after leaving = %q, want the held archived rows kept", rows)
	}
}

// A remote known not to speak --sync gets one listing of every row, as
// before: splitting it into scopes would only cost a second listing.
func TestRemoteSyncTUI_LegacyRemoteAsksForEverything(t *testing.T) {
	runner := newFakeSyncRunner([]session.RemoteSessionInfo{{ID: "a1"}}, []session.RemoteSessionInfo{{ID: "z1", Archived: true}}, nil)
	runner.known = false
	h := newSyncHome(t, runner)
	h.Update(pollDev(h))
	if got := runner.Calls(); strings.Join(got, " ") != "sync:active" {
		t.Fatalf("unknown capability calls = %q, want an optimistic active sync", got)
	}
	legacy := runner
	legacy.known = true
	h.newRemoteFetchRunner = func(string, session.RemoteConfig) remoteFetchRunner { return legacyRunner{legacy} }
	h.Update(pollDev(h))
	if got := runner.Calls(); got[len(got)-1] != "sync:all" {
		t.Fatalf("legacy remote calls = %q, want scope all", got)
	}
}

// legacyRunner reports a remote known to reject --sync.
type legacyRunner struct{ fakeSyncRunner }

func (legacyRunner) SyncCapability() (bool, bool) { return false, true }

// A bare channel event carries no rows: it polls that host alone (a
// delta), not the fleet, and a push during that host's poll is answered by
// one more poll once it lands.
func TestRemoteSyncTUI_BarePushPollsThatHostAlone(t *testing.T) {
	runner := newFakeSyncRunner([]session.RemoteSessionInfo{{ID: "a1"}}, nil, nil)
	h := newSyncHome(t, runner)
	h.remoteFocusPrimed = map[string]bool{"dev": true}
	h.remoteConfigured = map[string]struct{}{"dev": {}, "prod": {}}
	h.remoteFeedBare = func(name string) bool { return name == "dev" }

	round, ok := h.remoteBarePushCmd("dev")().(remoteFetchRoundMsg)
	if !ok || len(round.fetches) != 1 {
		t.Fatalf("a bare push must start a one-host round, got %#v", round)
	}
	h.Update(round)
	h.Update(round.fetches[0]())
	if got := runner.Calls(); strings.Join(got, " ") != "sync:active" {
		t.Fatalf("bare push calls = %q, want one active delta", got)
	}

	// While dev's poll runs, a push is remembered and repeated after it.
	h.remoteSessionsMu.Lock()
	h.remotePollActive["dev"] = true
	h.remoteSessionsMu.Unlock()
	if cmd := h.remoteBarePushCmd("dev"); cmd != nil {
		t.Fatal("no second poll of a host while one runs")
	}
	h.remoteSessionsMu.Lock()
	delete(h.remotePollActive, "dev")
	h.remoteSessionsMu.Unlock()
	_, again := h.Update(pollDev(h))
	if again == nil || h.remotePushWanted["dev"] {
		t.Fatal("the push that came during the poll must be answered by one more poll")
	}

	// Through Update: the bare event must not start a fleet round.
	h.cancel() // waitRemoteChange returns at once
	_, cmd := h.Update(remoteChangedMsg{remoteName: "dev", change: session.RemoteChange{Remote: "dev"}})
	h.remoteSessionsMu.RLock()
	fleet := h.remotesFetchActive
	h.remoteSessionsMu.RUnlock()
	if cmd == nil || fleet {
		t.Fatalf("bare push: cmd=%v fleet=%v, want a host poll and no fleet round", cmd != nil, fleet)
	}
}

// A poll that has run past three seconds says "updating" on its header.
func TestRemoteSyncTUI_SlowPollShowsUpdating(t *testing.T) {
	h, _ := newStaleRemoteHome(t, false, "ok", time.Second)
	clock := &fakeRemoteClock{now: time.Now()}
	h.remoteNow = clock.Now
	h.remotePollActive = map[string]bool{"dev": true}
	h.remotePollStarted = map[string]time.Time{"dev": clock.Now()}
	h.remotesFetchActive = true
	clock.Advance(time.Second)
	if got := remoteHeaderText(h); strings.Contains(got, "updating") || !strings.Contains(got, "refreshing…") {
		t.Fatalf("a 1s poll must read refreshing, got:\n%s", got)
	}
	clock.Advance(3 * time.Second)
	if got := remoteHeaderText(h); !strings.Contains(got, "· updating") {
		t.Fatalf("a 4s poll must read updating, got:\n%s", got)
	}
}

func slowLinkHome(t *testing.T, status string, offline bool) (*Home, session.RemoteSessionInfo) {
	h, rs := newStaleRemoteHome(t, false, status, 70*time.Second)
	state := h.remotePolls["dev"]
	state.LastPollError = status
	h.remotePolls["dev"] = state
	h.remoteLatency = map[string]session.RemoteLatency{"dev": {MS: 120, Offline: offline, MeasuredAt: time.Now()}}
	return h, rs
}

// A timeout while the latency probe answers is a slow host, not a gone
// one: last good rows stay, dimmed, with "updating, last good <age>".
func TestRemoteSyncTUI_TimeoutWithLinkUpShowsLastGood(t *testing.T) {
	h, rs := slowLinkHome(t, "timeout", false)
	raw := remoteRowText(h, rs)
	got := stripAnsi(raw)
	if !strings.Contains(got, "updating, last good 1m") || strings.Contains(got, "last known") || strings.Contains(got, "?") {
		t.Fatalf("row must keep last good, dimmed:\n%s", got)
	}
	if strings.Contains(raw, liveRunningGlyph()) || !strings.Contains(got, "●") {
		t.Fatalf("row must keep its glyph dimmed:\n%q", raw)
	}
	if header := remoteHeaderText(h); !strings.Contains(header, "updating, last good 1m") || strings.Contains(header, "unreachable") {
		t.Fatalf("header must say updating, not unreachable:\n%s", header)
	}
	if p := stripAnsi(h.renderRemotePreview(remoteItem(&rs), 80, 20)); !strings.Contains(p, "running (updating, last good 1m)") {
		t.Fatalf("preview must match the row:\n%s", p)
	}
}

// A host that is really unreachable keeps today's markers.
func TestRemoteSyncTUI_UnreachableKeepsTodaysMarkers(t *testing.T) {
	for _, tc := range []struct {
		status  string
		offline bool
	}{{"timeout", true}, {"host_down", false}} {
		h, rs := slowLinkHome(t, tc.status, tc.offline)
		got := stripAnsi(remoteRowText(h, rs))
		if !strings.Contains(got, "?") || !strings.Contains(got, "last known") || strings.Contains(got, "updating") {
			t.Fatalf("%s offline=%v: row must show ? / last known:\n%s", tc.status, tc.offline, got)
		}
		if header := remoteHeaderText(h); !strings.Contains(header, "unreachable: "+tc.status) {
			t.Fatalf("%s offline=%v: header must say unreachable:\n%s", tc.status, tc.offline, header)
		}
	}
}

// Moving the selection onto a remote row refreshes that row, once per
// remoteRowFocusMinGap, and never alongside a poll of the same host.
func TestRemoteSyncTUI_SelectionFocusRespectsSingleFlight(t *testing.T) {
	row := session.RemoteSessionInfo{ID: "s1", Title: "picked", Status: "idle"}
	runner := newFakeSyncRunner([]session.RemoteSessionInfo{row}, nil, []session.RemoteSessionInfo{row})
	h := newSyncHome(t, runner)

	cmd := h.remoteRowFocusCmd("dev", "s1")
	if cmd == nil {
		t.Fatal("selecting a remote row must refresh it")
	}
	msg, ok := cmd().(remoteSessionsFetchedMsg)
	if !ok || !msg.focus {
		t.Fatalf("selection focus result = %#v", msg)
	}
	if got := runner.Calls(); strings.Join(got, " ") != "focus:active:s1" {
		t.Fatalf("calls = %q", got)
	}
	if h.remoteRowFocusCmd("dev", "s1") != nil {
		t.Fatal("the same row is not refreshed again within the gap")
	}
	h.remoteSessionsMu.Lock()
	h.remotePollActive["dev"] = true
	h.remoteSessionsMu.Unlock()
	if msg := h.remoteRowFocusCmd("dev", "s2")(); msg != nil {
		t.Fatalf("no focus while the host's poll runs, got %#v", msg)
	}
	if got := runner.Calls(); len(got) != 1 {
		t.Fatalf("calls = %q, want no request during the poll", got)
	}
}

// Review of #3303 (F1): FocusSessions hands back every row the client holds,
// saved state from an earlier process included. Only the rows the remote
// just sent may be upserted and marked fresh; the held rest keeps the
// startup snapshot's values and its stale marker.
func TestRemoteSyncTUI_FocusMarksOnlyRefreshedRowsFresh(t *testing.T) {
	hot := session.RemoteSessionInfo{ID: "hot", Title: "conductor", Status: "waiting"}
	runner := newFakeSyncRunner(
		// What the client held from saved state: "old" looked running
		// when an earlier process last synced.
		[]session.RemoteSessionInfo{hot, {ID: "old", Title: "old", Status: "running"}},
		nil,
		[]session.RemoteSessionInfo{hot},
	)
	h := newSyncHome(t, runner)
	delete(h.remoteSessions, "dev")
	h.applyRemoteSessionsSnapshot(remoteSessionsCache{
		SavedAt: time.Now().Add(-time.Minute),
		Sessions: map[string][]session.RemoteSessionInfo{"dev": {
			{ID: "hot", Title: "conductor", Status: "running"},
			{ID: "old", Title: "old", Status: "idle"},
		}},
	})

	msg := pollDev(h)
	if !msg.focus {
		t.Fatalf("first poll must run the focus pass, got %#v", msg)
	}
	if got := remoteIDs(msg.sessions["dev"]); got != "hot" {
		t.Fatalf("focus result rows = %q, want only the refreshed row", got)
	}
	h.Update(msg)
	h.remoteSessionsMu.RLock()
	rows := append([]session.RemoteSessionInfo(nil), h.remoteSessions["dev"]...)
	hotFresh := h.remoteRowFreshLocked("dev", "hot")
	oldFresh := h.remoteRowFreshLocked("dev", "old")
	h.remoteSessionsMu.RUnlock()
	if !hotFresh || oldFresh {
		t.Fatalf("fresh: hot=%v old=%v, want only the refreshed row fresh", hotFresh, oldFresh)
	}
	var old session.RemoteSessionInfo
	for _, rs := range rows {
		if rs.ID == "old" {
			old = rs
		}
	}
	if old.Status != "idle" {
		t.Fatalf("a row the remote did not send must keep the snapshot status, got %q", old.Status)
	}
	if got := stripAnsi(remoteRowText(h, old)); !strings.Contains(got, "last known") {
		t.Fatalf("a held row the focus did not refresh must stay marked stale, got %q", got)
	}
}

// Review of #3303 (F2): a bare push that lands while a selection focus holds
// the host's poll slot is answered once the focus result is applied, not
// left for the next periodic poll. While a regular poll runs, that poll
// answers it instead.
func TestRemoteSyncTUI_BarePushDuringSelectionFocusIsAnswered(t *testing.T) {
	row := session.RemoteSessionInfo{ID: "s1", Title: "picked", Status: "idle"}
	runner := newFakeSyncRunner([]session.RemoteSessionInfo{row}, nil, []session.RemoteSessionInfo{row})
	h := newSyncHome(t, runner)
	h.remoteFocusPrimed = map[string]bool{"dev": true}
	h.remoteFeedBare = func(name string) bool { return name == "dev" }

	focus, ok := h.remoteRowFocusCmd("dev", "s1")().(remoteSessionsFetchedMsg)
	if !ok || !focus.focus || focus.then != nil {
		t.Fatalf("selection focus result = %#v", focus)
	}
	// The push came while the focus held the slot.
	h.remoteSessionsMu.Lock()
	h.remotePollActive["dev"] = true
	h.remoteSessionsMu.Unlock()
	if cmd := h.remoteBarePushCmd("dev"); cmd != nil {
		t.Fatal("no poll while the slot is held")
	}
	h.remoteSessionsMu.Lock()
	delete(h.remotePollActive, "dev")
	h.remoteSessionsMu.Unlock()

	_, cmd := h.Update(focus)
	if cmd == nil {
		t.Fatal("the push held back by the selection focus must start a poll of the host")
	}
	round, ok := cmd().(remoteFetchRoundMsg)
	if !ok || len(round.fetches) != 1 {
		t.Fatalf("want a one-host round, got %#v", round)
	}
	h.remoteSessionsMu.RLock()
	wanted := h.remotePushWanted["dev"]
	h.remoteSessionsMu.RUnlock()
	if wanted {
		t.Fatal("the answered push must be cleared")
	}

	// A regular poll running when the focus lands keeps the push for itself.
	h.remoteSessionsMu.Lock()
	h.remotePollActive["dev"] = true
	h.remotePushWanted = map[string]bool{"dev": true}
	h.remoteSessionsMu.Unlock()
	if _, cmd := h.Update(focus); cmd != nil {
		t.Fatal("while a poll runs, that poll answers the push")
	}
	h.remoteSessionsMu.RLock()
	wanted = h.remotePushWanted["dev"]
	h.remoteSessionsMu.RUnlock()
	if !wanted {
		t.Fatal("the push must stay wanted for the running poll")
	}
}

// Codex review of #3303 (major): while the remote's --sync verdict is
// unknown (first contact, or its version changed) the first poll cannot run
// the focus pass. That must not use up the host's focus-first: until a poll
// of the host lands, a later poll with the verdict known still paints the
// hot rows first. Once a poll has landed, no focus-first pass runs.
func TestRemoteSyncTUI_UnknownCapabilityDoesNotUseUpFocusFirst(t *testing.T) {
	hot := session.RemoteSessionInfo{ID: "hot", Title: "conductor", Status: "waiting"}
	runner := newFakeSyncRunner([]session.RemoteSessionInfo{hot}, nil, []session.RemoteSessionInfo{hot})
	runner.known = false
	h := newSyncHome(t, runner)
	h.newRemoteFetchRunner = func(string, session.RemoteConfig) remoteFetchRunner { return runner }

	// First poll: verdict unknown, no focus pass; its result never lands
	// (it timed out, say).
	if msg := pollDev(h); msg.focus {
		t.Fatal("no focus pass while the --sync verdict is unknown")
	}
	known := runner
	known.known = true
	h.newRemoteFetchRunner = func(string, session.RemoteConfig) remoteFetchRunner { return known }
	msg := pollDev(h)
	if !msg.focus {
		t.Fatal("with the verdict now known and no poll landed yet, the next poll must paint the hot rows first")
	}
	final, ok := msg.then().(remoteSessionsFetchedMsg)
	if !ok {
		t.Fatalf("continuation = %#v", final)
	}
	h.Update(msg)
	h.Update(final)
	if msg := pollDev(h); msg.focus {
		t.Fatal("once a poll landed, the host needs no focus-first pass")
	}

	// A poll that lands while the verdict is unknown also primes the host.
	h2 := newSyncHome(t, runner)
	h2.newRemoteFetchRunner = func(string, session.RemoteConfig) remoteFetchRunner { return runner }
	h2.Update(pollDev(h2))
	h2.newRemoteFetchRunner = func(string, session.RemoteConfig) remoteFetchRunner { return known }
	if msg := pollDev(h2); msg.focus {
		t.Fatal("a landed poll made the rows fresh; no focus pass after it")
	}
}

// Codex review of #3303 (minor): a bare push that came while a poll ran is
// answered even when that poll's result is dropped as stale.
func TestRemoteSyncTUI_BarePushDuringDroppedPollIsAnswered(t *testing.T) {
	runner := newFakeSyncRunner([]session.RemoteSessionInfo{{ID: "a1"}}, nil, nil)
	h := newSyncHome(t, runner)
	h.remoteFocusPrimed = map[string]bool{"dev": true}
	h.remoteFeedBare = func(name string) bool { return name == "dev" }

	stale := pollDev(h) // gen 1
	h.remoteSessionsMu.Lock()
	if h.remoteFetchApplied == nil {
		h.remoteFetchApplied = make(map[string]uint64)
	}
	h.remoteFetchApplied["dev"] = 5 // a newer result already applied
	h.remotePushWanted = map[string]bool{"dev": true}
	h.remoteSessionsMu.Unlock()

	_, cmd := h.Update(stale)
	if cmd == nil {
		t.Fatal("the push held back by a poll whose result was dropped must start a poll")
	}
	if round, ok := cmd().(remoteFetchRoundMsg); !ok || len(round.fetches) != 1 {
		t.Fatalf("want a one-host round, got %#v", round)
	}
}
