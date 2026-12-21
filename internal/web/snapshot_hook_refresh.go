package web

import (
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/sessionstatus"
)

// refreshSnapshotHookStatuses re-applies the hook fast-path Status mapping to
// a MenuSnapshot in place, delegating the decision to internal/sessionstatus.
//
// Why this exists: the live web reads from MemoryMenuData, an in-memory cache
// pushed by the TUI's publishWebSessionStates. The TUI's view of hookStatus is
// fed by StatusFileWatcher (inotify); when an inotify event is dropped (queue
// overflow under load) the TUI's hookStatus stays stale, the fast-path window
// expires, UpdateStatus falls through to tmux pane heuristics, and the
// published Status flips to error. The CLI does not have this gap because
// `agent-deck list --json` reads each hook file from disk per call via
// session.RefreshInstancesForCLIStatus (cli_status_refresh.go).
//
// Calling this from the web GET handlers makes the web read path as resilient
// as the CLI without touching the TUI publish pipeline. The mapping logic
// itself lives in internal/sessionstatus so all surfaces converge on the same
// rules (V1.9 PRIORITY plan, theme T1).
//
// loader is injectable so tests don't depend on ~/.agent-deck/hooks/ contents.
// Production wiring uses defaultLoadHookStatuses via Server.hookStatusLoader.
func refreshSnapshotHookStatuses(snapshot *MenuSnapshot, loader func() map[string]*session.HookStatus) {
	if snapshot == nil || loader == nil {
		return
	}
	hooksByInstance := loader()
	if len(hooksByInstance) == 0 {
		return
	}
	now := time.Now()
	for i := range snapshot.Items {
		item := &snapshot.Items[i]
		if item.Type != MenuItemTypeSession || item.Session == nil {
			continue
		}
		applyHookStatusToMenuSession(item.Session, hooksByInstance[item.Session.ID], now)
	}
}

// applyHookStatusToMenuSession bridges the web's MenuSession DTO into the
// shared sessionstatus.Derive helper. The web read-path runs in
// Stale waiting remains durable for tools with start+stop hooks. Legacy Codex
// notify has no start edge, so its stale completion must yield to the live
// snapshot instead (#2189). The session's "seen" mark keeps a turn the user
// already looked at idle.
func applyHookStatusToMenuSession(sess *MenuSession, hs *session.HookStatus, now time.Time) {
	if sess == nil {
		return
	}
	// A failing Hermes gateway probe is newer than any hook: its error wins
	// until a good probe clears it. A stored error without one is lifted.
	if sess.GatewayDown && sess.Status == session.StatusError {
		return
	}
	// The published seen mark covers only turns that ended before the visit,
	// as on the cold read: if the TUI missed a running edge, a Stop newer
	// than the visit is still unseen. A restart is not a turn, only the turn
	// it replaced counts (session.HookTurnUnseen, #2950). An open menu still
	// needs an answer, so the seen mark never hides it.
	acked := sess.Acknowledged && hs != nil && !session.HookTurnUnseen(hs, sess.AcknowledgedAt, sess.VisitExact) &&
		sess.Substate != string(session.SubstateInteractiveMenu)
	out := sessionstatus.Derive(sessionstatus.Input{
		Tool:                   sess.Tool,
		PriorStatus:            sess.Status,
		Hook:                   hs,
		Now:                    now,
		AllowStaleWaiting:      !session.IsCodexCompatible(sess.Tool),
		Acknowledged:           acked,
		InstanceID:             sess.ID,
		PaneEnd:                func() (bool, int, bool) { return menuSessionPaneEnd(sess) },
		PriorErrorFromExitCode: sess.ErrorFromExitCode,
	})
	// Same call as the Codex fast path in Instance.updateStatus: a completion
	// older than the user's last visit was already seen. The seen mark must
	// be set too: a session marked unread can be published before its visit
	// time is cleared.
	if out.Status == session.StatusWaiting && session.IsCodexCompatible(sess.Tool) && acked {
		out.Status = session.StatusIdle
	}
	sess.Status = out.Status
}

// menuSessionPaneEnd reports whether a published session's process has
// ended now: its tmux session is gone, or tmux keeps the dead pane
// (remain-on-exit) and gives its exit code. The overlay asks it only for a
// clean-exit hook (issue #3603), so the GET path probes tmux for a session
// the user just quit, not per row. A row with no tmux name gives no verdict.
// A variable so tests answer it without a tmux server.
var menuSessionPaneEnd = func(sess *MenuSession) (ended bool, exitCode int, haveExitCode bool) {
	if sess == nil || sess.TmuxSession == "" {
		return false, 0, false
	}
	if !tmux.HasSessionOnSocket(sess.TmuxSocketName, sess.TmuxSession) {
		return true, 0, false
	}
	// A nonzero code is kept for the launch, as the status pass keeps it,
	// so it stays final after tmux drops the pane (issue #3603).
	pane := &tmux.Session{Name: sess.TmuxSession, SocketName: sess.TmuxSocketName}
	code, dead := session.SampleLaunchPaneExit(sess.ID, sess.Tool, pane.PaneDeadExitStatus)
	return dead, code, dead
}
