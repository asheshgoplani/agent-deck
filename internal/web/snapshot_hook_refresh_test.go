package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// TestRefreshSnapshotHookStatuses_FreshHookOverridesStaleSnapshotError reproduces
// the v1.7.81 production bug: the web /api/sessions returns "error" for a
// session whose on-disk hook file says "waiting" because the TUI's inotify-fed
// snapshot is stale. The CLI `agent-deck list --json` reads the hook file
// directly per call and reports "waiting" for the same session — so until this
// helper runs, the two surfaces disagree.
//
// This test injects the exact divergence: snapshot status=error, disk hook
// status=waiting. Asserts the web read path lifts the snapshot to waiting.
func TestRefreshSnapshotHookStatuses_FreshHookOverridesStaleSnapshotError(t *testing.T) {
	t.Parallel()
	// fixed "now" so the freshness window is deterministic
	now := time.Date(2026, 5, 5, 19, 0, 0, 0, time.UTC)
	hooks := map[string]*session.HookStatus{
		"sess-A": {
			Status:    "waiting",
			Event:     "Stop",
			UpdatedAt: now.Add(-30 * time.Second),
		},
	}

	snap := snapshotWithSession("sess-A", "claude", session.StatusError)
	refreshSnapshotHookStatusesAt(snap, hooks, now)

	got := snap.Items[0].Session.Status
	if got != session.StatusWaiting {
		t.Fatalf("snapshot stale-error must be overridden by fresh waiting hook: got %q want %q", got, session.StatusWaiting)
	}
}

// TestRefreshSnapshotHookStatuses_WaitingHookOverridesAnyNonStopped covers the
// durability rule: a "waiting" hook record represents the latest hook event
// for the instance — no subsequent transition happened at the hook layer (the
// next UserPromptSubmit would have replaced the file with "running"). So even
// if the snapshot has latched at "running" because the TUI's inotify watcher
// missed the Stop event AND a stale tmux pane heuristic is now stuck on
// "active", the web should report "waiting" to match what `agent-deck list`
// shows for the same database state.
func TestRefreshSnapshotHookStatuses_WaitingHookOverridesAnyNonStopped(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 5, 19, 0, 0, 0, time.UTC)
	hooks := map[string]*session.HookStatus{
		"sess-A": {
			Status:    "waiting",
			UpdatedAt: now.Add(-2*time.Hour - time.Second),
		},
	}
	for _, snapshotState := range []session.Status{
		session.StatusRunning, session.StatusError, session.StatusIdle, session.StatusStarting,
	} {
		snapshotState := snapshotState
		t.Run(string(snapshotState), func(t *testing.T) {
			snap := snapshotWithSession("sess-A", "claude", snapshotState)
			refreshSnapshotHookStatusesAt(snap, hooks, now)
			if got := snap.Items[0].Session.Status; got != session.StatusWaiting {
				t.Fatalf("snapshot=%q + hook=waiting must yield waiting: got %q", snapshotState, got)
			}
		})
	}
}

// TestRefreshSnapshotHookStatuses_StaleWaitingOverridesSnapshotError covers the
// long-tail bug case: hook says waiting but is older than the fast-path window
// (e.g. Claude has been sitting at its prompt for 19 minutes). The TUI's
// snapshot has somehow latched at error (typical when inotify dropped the Stop
// event entirely), and the CLI still reports waiting because its tmux pane
// heuristic catches it. The web should agree with the CLI here, so the helper
// promotes the stale waiting to override the error specifically.
func TestRefreshSnapshotHookStatuses_StaleWaitingOverridesSnapshotError(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 5, 19, 0, 0, 0, time.UTC)
	hooks := map[string]*session.HookStatus{
		"sess-A": {
			Status:    "waiting",
			Event:     "Stop",
			UpdatedAt: now.Add(-30 * time.Minute), // way past fast-path window
		},
	}
	snap := snapshotWithSession("sess-A", "claude", session.StatusError)
	refreshSnapshotHookStatusesAt(snap, hooks, now)

	if got := snap.Items[0].Session.Status; got != session.StatusWaiting {
		t.Fatalf("stale waiting must override snapshot=error (mirrors CLI tmux fallback): got %q want %q", got, session.StatusWaiting)
	}
}

// TestRefreshSnapshotHookStatuses_StaleRunningDoesNotOverride asserts the
// asymmetry: only "waiting" is durable enough to override a stale-error
// snapshot. Stale "running" is transient and could be obsolete (Claude may
// have finished since), so don't override.
func TestRefreshSnapshotHookStatuses_StaleRunningDoesNotOverride(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 5, 19, 0, 0, 0, time.UTC)
	hooks := map[string]*session.HookStatus{
		"sess-A": {
			Status:    "running",
			UpdatedAt: now.Add(-30 * time.Minute),
		},
	}
	snap := snapshotWithSession("sess-A", "claude", session.StatusError)
	refreshSnapshotHookStatusesAt(snap, hooks, now)

	if got := snap.Items[0].Session.Status; got != session.StatusError {
		t.Fatalf("stale running must NOT override (transient): got %q want %q", got, session.StatusError)
	}
}

func TestRefreshSnapshotHookStatuses_StaleCodexWaitingPreservesLiveStatus(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 7, 13, 0, 0, 0, time.UTC)
	hooks := map[string]*session.HookStatus{
		"sess-A": {
			Status:    "waiting",
			Event:     "agent-turn-complete",
			UpdatedAt: now.Add(-30 * time.Minute),
		},
	}
	for _, liveStatus := range []session.Status{session.StatusRunning, session.StatusError} {
		snap := snapshotWithSession("sess-A", "codex", liveStatus)
		refreshSnapshotHookStatusesAt(snap, hooks, now)
		if got := snap.Items[0].Session.Status; got != liveStatus {
			t.Fatalf("stale Codex waiting replaced live %q with %q", liveStatus, got)
		}
	}
}

// TestRefreshSnapshotHookStatuses_StoppedNeverOverridden encodes the
// user-intentional rule from Instance.UpdateStatus: a stopped session is
// stopped no matter what the hook says, because the user explicitly stopped it.
func TestRefreshSnapshotHookStatuses_StoppedNeverOverridden(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 5, 19, 0, 0, 0, time.UTC)
	hooks := map[string]*session.HookStatus{
		"sess-A": {Status: "waiting", UpdatedAt: now.Add(-10 * time.Second)},
	}
	snap := snapshotWithSession("sess-A", "claude", session.StatusStopped)
	refreshSnapshotHookStatusesAt(snap, hooks, now)

	if got := snap.Items[0].Session.Status; got != session.StatusStopped {
		t.Fatalf("stopped must be sticky against hook overrides: got %q", got)
	}
}

// TestRefreshSnapshotHookStatuses_NonHookEmittingToolsUntouched asserts that
// tools without hook signals (shell, custom external) are not affected by a
// stray hook file matching their ID — the snapshot's status is the source of
// truth for them.
func TestRefreshSnapshotHookStatuses_NonHookEmittingToolsUntouched(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 5, 19, 0, 0, 0, time.UTC)
	hooks := map[string]*session.HookStatus{
		"sess-A": {Status: "waiting", UpdatedAt: now.Add(-10 * time.Second)},
	}
	snap := snapshotWithSession("sess-A", "shell", session.StatusError)
	refreshSnapshotHookStatusesAt(snap, hooks, now)

	if got := snap.Items[0].Session.Status; got != session.StatusError {
		t.Fatalf("shell tool snapshot must not be touched by hook overlay: got %q", got)
	}
}

// TestRefreshSnapshotHookStatuses_NoHookFilePreservesAllStatuses is the
// property test the user requested: any value of session.Status must round-trip
// through the helper unchanged when no fresh hook overlay applies. This pins
// the contract that adding a new Status enum value can only break the web at
// the override path (intentional), never silently — the snapshot is otherwise
// passed through.
func TestRefreshSnapshotHookStatuses_NoHookFilePreservesAllStatuses(t *testing.T) {
	t.Parallel()
	emptyLoader := makeFakeLoader(nil)

	for _, st := range allSessionStatuses() {
		st := st
		t.Run(string(st), func(t *testing.T) {
			snap := snapshotWithSession("sess-X", "claude", st)
			refreshSnapshotHookStatuses(snap, emptyLoader)
			if got := snap.Items[0].Session.Status; got != st {
				t.Fatalf("status %q changed to %q with no hook overlay", st, got)
			}
		})
	}
}

// TestParity_AllStatusesPreservedThroughGetSessions is the end-to-end version
// of the property test: every Status value seeded into the parity fixture must
// be preserved verbatim through `GET /api/sessions`. This locks the
// MenuSnapshot → JSON serialization contract and covers any future refactor
// that introduces an inadvertent status mapping in the read path.
func TestParity_AllStatusesPreservedThroughGetSessions(t *testing.T) {
	t.Parallel()
	statuses := allSessionStatuses()
	fx := newParityFixture()
	installLoaderOnServer(fx.server, nil) // no overlay
	fx.store.mu.Lock()
	for i, st := range statuses {
		id := "status-" + strconv.Itoa(i)
		fx.store.sessions[id] = &MenuSession{
			ID:          id,
			Title:       string(st),
			Tool:        "shell", // shell never gets hook-overlaid; preserves the seeded value
			Status:      st,
			GroupPath:   "work",
			ProjectPath: "/srv/x",
			Order:       i + 100,
			CreatedAt:   fx.store.now(),
		}
		fx.store.order = append(fx.store.order, id)
	}
	fx.store.mu.Unlock()

	req := httptest.NewRequest(http.MethodGet, "/api/sessions", nil)
	w := httptest.NewRecorder()
	fx.server.handleSessionsCollection(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/sessions: status=%d body=%s", w.Code, w.Body.String())
	}

	var resp struct {
		Sessions []*MenuSession `json:"sessions"`
	}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	gotByID := make(map[string]session.Status, len(resp.Sessions))
	for _, s := range resp.Sessions {
		gotByID[s.ID] = s.Status
	}
	for i, want := range statuses {
		id := "status-" + strconv.Itoa(i)
		got, ok := gotByID[id]
		if !ok {
			t.Errorf("session %q missing from API response", id)
			continue
		}
		if got != want {
			t.Errorf("session %q status drift: want %q got %q", id, want, got)
		}
	}
}

// TestParity_WaitingStatusFlowsThroughHandler is the simulation of the live
// production divergence the user reported: a session sitting in the snapshot
// at error has a fresh "waiting" hook on disk; the web's GET /api/sessions
// must report waiting (matching CLI), not the stale error.
//
// Without refreshSnapshotHookStatuses wired into handleSessionsCollection,
// this test fails (snapshot is returned unchanged).
func TestParity_WaitingStatusFlowsThroughHandler(t *testing.T) {
	t.Parallel()
	fx := newParityFixture()
	installLoaderOnServer(fx.server, map[string]*session.HookStatus{
		"sess-W": {
			Status:    "waiting",
			Event:     "Stop",
			UpdatedAt: time.Now().Add(-30 * time.Second),
		},
	})
	fx.store.mu.Lock()
	fx.store.sessions["sess-W"] = &MenuSession{
		ID:          "sess-W",
		Title:       "stale-error-session",
		Tool:        "claude",
		Status:      session.StatusError, // snapshot is stale
		GroupPath:   "work",
		ProjectPath: "/srv/w",
		Order:       50,
		CreatedAt:   fx.store.now(),
	}
	fx.store.order = append(fx.store.order, "sess-W")
	fx.store.mu.Unlock()

	req := httptest.NewRequest(http.MethodGet, "/api/sessions", nil)
	w := httptest.NewRecorder()
	fx.server.handleSessionsCollection(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/sessions: status=%d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Sessions []*MenuSession `json:"sessions"`
	}
	_ = json.NewDecoder(w.Body).Decode(&resp)

	var found *MenuSession
	for _, s := range resp.Sessions {
		if s.ID == "sess-W" {
			found = s
			break
		}
	}
	if found == nil {
		t.Fatalf("session sess-W not in API response")
	}
	if found.Status != session.StatusWaiting {
		t.Fatalf("expected web to lift stale error → waiting via fresh hook overlay, got %q", found.Status)
	}
}

// TestParity_DeadHookFlipsToError verifies the symmetric override: a snapshot
// stuck at running while the hook signals dead must show error. Mirrors
// Instance.UpdateStatus's "dead → StatusError" mapping.
func TestParity_DeadHookFlipsToError(t *testing.T) {
	t.Parallel()
	fx := newParityFixture()
	installLoaderOnServer(fx.server, map[string]*session.HookStatus{
		"sess-D": {
			Status:    "dead",
			Event:     "SessionEnd",
			UpdatedAt: time.Now().Add(-10 * time.Second),
		},
	})
	fx.store.mu.Lock()
	fx.store.sessions["sess-D"] = &MenuSession{
		ID: "sess-D", Title: "stuck-running", Tool: "claude",
		Status: session.StatusRunning, GroupPath: "work",
		ProjectPath: "/srv/d", Order: 60, CreatedAt: fx.store.now(),
	}
	fx.store.order = append(fx.store.order, "sess-D")
	fx.store.mu.Unlock()

	req := httptest.NewRequest(http.MethodGet, "/api/sessions", nil)
	w := httptest.NewRecorder()
	fx.server.handleSessionsCollection(w, req)

	body := w.Body.Bytes()
	if !bytes.Contains(body, []byte(`"status":"error"`)) {
		t.Fatalf("expected dead-hook to flip running → error, body: %s", body)
	}
}

// --- helpers ---------------------------------------------------------------

func snapshotWithSession(id, tool string, status session.Status) *MenuSnapshot {
	return &MenuSnapshot{
		Profile:       "test",
		GeneratedAt:   time.Date(2026, 5, 5, 19, 0, 0, 0, time.UTC),
		TotalSessions: 1,
		Items: []MenuItem{
			{
				Index: 0,
				Type:  MenuItemTypeSession,
				Session: &MenuSession{
					ID: id, Title: id, Tool: tool, Status: status,
					GroupPath: "work", ProjectPath: "/srv/test",
				},
			},
		},
	}
}

// refreshSnapshotHookStatusesAt is the deterministic-clock variant used in
// helper-level tests so timestamps don't drift with wall clock. Helper-level
// tests call this directly instead of going through handlers, so they get a
// fixed `now` and don't need a Server.
func refreshSnapshotHookStatusesAt(snapshot *MenuSnapshot, hooks map[string]*session.HookStatus, now time.Time) {
	if snapshot == nil {
		return
	}
	for i := range snapshot.Items {
		it := &snapshot.Items[i]
		if it.Type != MenuItemTypeSession || it.Session == nil {
			continue
		}
		applyHookStatusToMenuSession(it.Session, hooks[it.Session.ID], now)
	}
}

// makeFakeLoader returns a loader closure that yields a fresh copy of `hooks`
// on each call (so helpers that mutate the result don't pollute the source).
func makeFakeLoader(hooks map[string]*session.HookStatus) func() map[string]*session.HookStatus {
	return func() map[string]*session.HookStatus {
		out := make(map[string]*session.HookStatus, len(hooks))
		for k, v := range hooks {
			cp := *v
			out[k] = &cp
		}
		return out
	}
}

// installLoaderOnServer points the parity fixture's Server at a per-test
// loader. Avoids globals so parallel tests can each have their own overlay.
func installLoaderOnServer(srv *Server, hooks map[string]*session.HookStatus) {
	srv.hookStatusLoader = makeFakeLoader(hooks)
}

// allSessionStatuses is the source of truth for the property test. If a new
// session.Status constant is added, append it here and decide whether the web
// needs explicit handling for it.
func allSessionStatuses() []session.Status {
	return []session.Status{
		session.StatusRunning,
		session.StatusWaiting,
		session.StatusIdle,
		session.StatusError,
		session.StatusStarting,
		session.StatusStopped,
	}
}

// Issue #2853 parity: the web read path ignores a "dead" hook (SessionEnd)
// written before the session's newest spawn began, as Instance.UpdateStatus
// does, and still shows error for a dead hook from after it.
func TestRefreshSnapshotHookStatuses_DeadHookFromEarlierSpawnIgnored(t *testing.T) {
	now := time.Now()
	began := now.Add(-30 * time.Second)
	const id = "sess-2853-web"
	session.MarkInstanceSpawnedForTest(id, began)

	for _, tc := range []struct {
		name   string
		hookAt time.Time
		want   session.Status
	}{
		{"previous process's SessionEnd", began.Add(-6 * time.Second), session.StatusRunning},
		{"new process exited after the spawn began", began.Add(5 * time.Second), session.StatusError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hooks := map[string]*session.HookStatus{
				id: {Status: "dead", Event: "SessionEnd", UpdatedAt: tc.hookAt},
			}
			snap := snapshotWithSession(id, "claude", session.StatusRunning)
			refreshSnapshotHookStatusesAt(snap, hooks, now)
			if got := snap.Items[0].Session.Status; got != tc.want {
				t.Fatalf("dead hook at spawn%+ds: got %q want %q", int(tc.hookAt.Sub(began).Seconds()), got, tc.want)
			}
		})
	}
}

// The web overlay makes the same call as the Codex fast path: a fresh Codex
// completion older than the user's last visit was already seen.
func TestApplyHookStatusToMenuSession_CodexCompletionBeforeVisitIsIdle(t *testing.T) {
	now := time.Now()
	hook := &session.HookStatus{Status: "waiting", Event: "Stop", UpdatedAt: now.Add(-2 * time.Second)}

	seen := &MenuSession{ID: "codex-seen", Tool: "codex", Status: session.StatusIdle, Acknowledged: true, AcknowledgedAt: now}
	applyHookStatusToMenuSession(seen, hook, now)
	if seen.Status != session.StatusIdle {
		t.Fatalf("completion before the visit: status = %q, want %q", seen.Status, session.StatusIdle)
	}

	// Seen before, but this completion came after the visit: still waiting.
	fresh := &MenuSession{ID: "codex-fresh", Tool: "codex", Status: session.StatusIdle, Acknowledged: true, AcknowledgedAt: now.Add(-5 * time.Second)}
	applyHookStatusToMenuSession(fresh, hook, now)
	if fresh.Status != session.StatusWaiting {
		t.Fatalf("completion after the visit: status = %q, want %q", fresh.Status, session.StatusWaiting)
	}

	unseen := &MenuSession{ID: "codex-unseen", Tool: "codex", Status: session.StatusIdle}
	applyHookStatusToMenuSession(unseen, hook, now)
	if unseen.Status != session.StatusWaiting {
		t.Fatalf("completion with no visit: status = %q, want %q", unseen.Status, session.StatusWaiting)
	}

	// Marked unread, published before the visit time was cleared: the mark
	// alone decides, so the completion is unread again.
	unread := &MenuSession{ID: "codex-unread", Tool: "codex", Status: session.StatusIdle, AcknowledgedAt: now}
	applyHookStatusToMenuSession(unread, hook, now)
	if unread.Status != session.StatusWaiting {
		t.Fatalf("completion marked unread: status = %q, want %q", unread.Status, session.StatusWaiting)
	}
}

// #2986 item 1: the TUI's published seen mark only covers turns that ended
// before the visit. If the TUI missed a running edge, a Claude Stop newer
// than the visit must still show as waiting on the web, matching the
// cold-read rule.
func TestApplyHookStatusToMenuSession_ClaudeStopAfterVisitIsWaiting(t *testing.T) {
	now := time.Now()
	hook := &session.HookStatus{Status: "waiting", Event: "Stop", UpdatedAt: now.Add(-2 * time.Second)}

	fresh := &MenuSession{ID: "claude-fresh", Tool: "claude", Status: session.StatusIdle, Acknowledged: true, AcknowledgedAt: now.Add(-5 * time.Second)}
	applyHookStatusToMenuSession(fresh, hook, now)
	if fresh.Status != session.StatusWaiting {
		t.Fatalf("Stop after the visit: status = %q, want %q", fresh.Status, session.StatusWaiting)
	}

	// The same Stop before the visit was already seen.
	seen := &MenuSession{ID: "claude-seen", Tool: "claude", Status: session.StatusWaiting, Acknowledged: true, AcknowledgedAt: now}
	applyHookStatusToMenuSession(seen, hook, now)
	if seen.Status != session.StatusIdle {
		t.Fatalf("Stop before the visit: status = %q, want %q", seen.Status, session.StatusIdle)
	}

	// Not seen at all: waiting regardless of the visit time.
	unread := &MenuSession{ID: "claude-unread", Tool: "claude", Status: session.StatusIdle, AcknowledgedAt: now}
	applyHookStatusToMenuSession(unread, hook, now)
	if unread.Status != session.StatusWaiting {
		t.Fatalf("Stop marked unread: status = %q, want %q", unread.Status, session.StatusWaiting)
	}
}

// A restart writes a SessionStart ("waiting") newer than the visit. It is no
// new turn, so a seen Claude session stays idle on the web, as in the TUI.
func TestApplyHookStatusToMenuSession_ClaudeSessionStartAfterVisitStaysIdle(t *testing.T) {
	now := time.Now()
	hook := &session.HookStatus{Status: "waiting", Event: "SessionStart", UpdatedAt: now.Add(-2 * time.Second)}

	seen := &MenuSession{ID: "claude-restarted", Tool: "claude", Status: session.StatusIdle, Acknowledged: true, AcknowledgedAt: now.Add(-5 * time.Second)}
	applyHookStatusToMenuSession(seen, hook, now)
	if seen.Status != session.StatusIdle {
		t.Fatalf("SessionStart after the visit: status = %q, want %q", seen.Status, session.StatusIdle)
	}

	// Never seen: the restart still shows as waiting.
	unread := &MenuSession{ID: "claude-restarted-unread", Tool: "claude", Status: session.StatusIdle, AcknowledgedAt: now.Add(-5 * time.Second)}
	applyHookStatusToMenuSession(unread, hook, now)
	if unread.Status != session.StatusWaiting {
		t.Fatalf("SessionStart marked unread: status = %q, want %q", unread.Status, session.StatusWaiting)
	}
}

// A restart record keeps the turn it replaced (prior_waiting_ns). The web
// overlay orders that turn, not the restart, against the visit: a turn seen
// before the restart stays idle (#2950), an unseen one stays waiting.
func TestApplyHookStatusToMenuSession_RestartOrdersReplacedTurnAgainstVisit(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	hooksDir := session.GetHooksDir()
	if err := os.MkdirAll(hooksDir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	visit := now.Add(-5 * time.Minute)
	for id, turnAt := range map[string]time.Time{
		"restart-over-seen":   visit.Add(-time.Minute),
		"restart-over-unseen": visit.Add(time.Minute),
	} {
		body := fmt.Sprintf(`{"status":"waiting","event":"SessionStart","ts":%d,"prior_waiting_ns":%d}`, now.Add(-time.Minute).Unix(), turnAt.UnixNano())
		if err := os.WriteFile(filepath.Join(hooksDir, id+".json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	hooks := defaultLoadHookStatuses()
	for id, want := range map[string]session.Status{
		"restart-over-seen":   session.StatusIdle,
		"restart-over-unseen": session.StatusWaiting,
	} {
		sess := &MenuSession{ID: id, Tool: "claude", Status: session.StatusIdle, Acknowledged: true, AcknowledgedAt: visit}
		applyHookStatusToMenuSession(sess, hooks[id], now)
		if sess.Status != want {
			t.Errorf("%s: status = %q, want %q", id, sess.Status, want)
		}
	}

	// A seen mark implied by a stored idle row has no visit time. The turn
	// the restart replaced is then unseen, as a plain Stop would be.
	implied := &MenuSession{ID: "restart-over-seen", Tool: "claude", Status: session.StatusIdle, Acknowledged: true}
	applyHookStatusToMenuSession(implied, hooks["restart-over-seen"], now)
	if implied.Status != session.StatusWaiting {
		t.Errorf("no visit time: status = %q, want %q", implied.Status, session.StatusWaiting)
	}
}

// An open menu needs an answer: the TUI publishes it as waiting with the
// interactive-menu substate, and the seen mark must not turn it idle here.
func TestApplyHookStatusToMenuSession_OpenMenuWinsOverSeenMark(t *testing.T) {
	now := time.Now()
	hook := &session.HookStatus{Status: "waiting", Event: "Stop", UpdatedAt: now.Add(-time.Minute)}
	sess := &MenuSession{ID: "claude-menu", Tool: "claude", Status: session.StatusWaiting,
		Substate: string(session.SubstateInteractiveMenu), Acknowledged: true, AcknowledgedAt: now}
	applyHookStatusToMenuSession(sess, hook, now)
	if sess.Status != session.StatusWaiting {
		t.Fatalf("open menu on a seen session: status = %q, want %q", sess.Status, session.StatusWaiting)
	}
}

// Both lifecycle hooks are async: the old process's SessionEnd can land after
// the new SessionStart, so the "dead" record carries the turn the restart
// replaced (prior_waiting_ns). The overlay ignores that exit while the
// restarted process is alive (#3264), but not the turn: unseen, the session
// reads waiting; seen before the visit, it stays idle.
func TestApplyHookStatusToMenuSession_ObsoleteSessionEndKeepsCarriedTurn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	now := time.Now()
	visit := now.Add(-5 * time.Minute)
	began := now.Add(-time.Minute)
	exited := exec.Command("true")
	if err := exited.Run(); err != nil {
		t.Fatal(err)
	}
	start, _ := tmux.ProcessStartTime(os.Getpid())
	hooksDir := session.GetHooksDir()
	if err := os.MkdirAll(hooksDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for id, c := range map[string]struct {
		turnAt time.Time
		want   session.Status
	}{
		"late-end-over-unseen": {visit.Add(time.Minute), session.StatusWaiting},
		"late-end-over-seen":   {visit.Add(-time.Minute), session.StatusIdle},
	} {
		session.MarkInstanceSpawnedForTest(id, began)
		path, err := agentpaths.EffectiveDataPath(filepath.Join("runtime", "restart-resume", id+".swap.json"), "runtime")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		swap, _ := json.Marshal(map[string]any{"old_pid": exited.Process.Pid, "new_pid": os.Getpid(), "new_start": start, "at": began})
		if err := os.WriteFile(path, swap, 0o600); err != nil {
			t.Fatal(err)
		}
		body := fmt.Sprintf(`{"status":"dead","event":"SessionEnd","ts":%d,"prior_waiting_ns":%d}`, now.Add(-10*time.Second).Unix(), c.turnAt.UnixNano())
		if err := os.WriteFile(filepath.Join(hooksDir, id+".json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		hooks := defaultLoadHookStatuses()
		sess := &MenuSession{ID: id, Tool: "claude", Status: session.StatusIdle, Acknowledged: true, AcknowledgedAt: visit}
		applyHookStatusToMenuSession(sess, hooks[id], now)
		if sess.Status != c.want {
			t.Errorf("%s: status = %q, want %q", id, sess.Status, c.want)
		}
	}
}

// The session reader probes a Hermes session's gateway and reports error on a
// 503. The overlay must not turn that back into idle (or waiting) from the
// spawn seed: the live failure wins.
func TestApplyHookStatusToMenuSession_HermesGatewayFailureWins(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	if err := os.MkdirAll(filepath.Join(home, ".agent-deck"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := fmt.Sprintf("[hermes]\ngateway_url = %q\n", srv.URL)
	if err := os.WriteFile(filepath.Join(home, ".agent-deck", "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)

	inst := session.NewInstanceWithTool("hermes-gateway-down", t.TempDir(), "hermes")
	if err := inst.GetTmuxSession().Start("sleep 300"); err != nil {
		t.Fatalf("tmux start: %v", err)
	}
	t.Cleanup(func() { _ = inst.GetTmuxSession().Kill() })
	inst.AcknowledgeVisit()
	if err := inst.UpdateStatus(); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	if got := inst.GetStatusThreadSafe(); got != session.StatusError {
		t.Fatalf("session reader with a 503 gateway = %q, want %q", got, session.StatusError)
	}

	sess := toMenuSession(inst)
	seed := &session.HookStatus{Status: "waiting", Event: "agentdeck_spawn_seed", UpdatedAt: time.Now().Add(-2 * time.Second)}
	applyHookStatusToMenuSession(sess, seed, time.Now())
	if sess.Status != session.StatusError {
		t.Fatalf("overlay over a failing gateway = %q, want %q", sess.Status, session.StatusError)
	}
}

// A visit made in the serving process keeps its nanoseconds, even one that
// falls exactly on a millisecond: a Stop just after it in that millisecond
// is unseen in the overlay too, as in the TUI.
func TestApplyHookStatusToMenuSession_LocalVisitOnMillisecondIsExact(t *testing.T) {
	inst := session.NewInstance("web-visit-ms", t.TempDir())
	inst.Tool = "claude"
	inst.SetTmuxSessionForTest(tmux.NewSession("web-visit-ms", t.TempDir()))
	visit := time.Unix(time.Now().Add(-time.Minute).Unix(), 0).Add(500 * time.Millisecond)
	inst.AcknowledgeVisitAt(visit)

	sess := toMenuSession(inst)
	sess.Status = session.StatusIdle
	stop := &session.HookStatus{Status: "waiting", Event: "Stop", UpdatedAt: visit.Truncate(time.Second),
		ReceivedAt: visit.Add(100 * time.Microsecond)}
	applyHookStatusToMenuSession(sess, stop, time.Now())
	if sess.Status != session.StatusWaiting {
		t.Fatalf("a Stop after a local visit in its millisecond: status = %q, want %q", sess.Status, session.StatusWaiting)
	}
}
