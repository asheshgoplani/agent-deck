package ui

import (
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// #3823: the mark_read key (default alt+u) marks the selected waiting
// session seen without attaching to it. It calls the same visit helper an
// attach calls (acknowledgeWaitingVisit), so the in-memory seen mark and the
// state.db row change together, only a waiting row turns seen, and the visit
// time is taken before the status is read.

// markReadKey is the default chord for mark_read, as the terminal delivers it.
var markReadKey = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'u'}, Alt: true}

// markReadHome returns a Home with one local session in status, selected, on
// real storage (issue3472Home), with the row under the cursor and the state.db
// that storage uses.
func markReadHome(t *testing.T, status session.Status) (*Home, *session.Instance, *statedb.StateDB) {
	t.Helper()
	h, inst, db := issue3472Home(t, status)
	h.flatItems = []session.Item{{Type: session.ItemTypeSession, Session: inst}}
	h.cursor = 0
	return h, inst, db
}

// footerText is the footer message mark_read left, notice or error alike.
func footerText(h *Home) string {
	if h.err == nil {
		return ""
	}
	return h.err.Error()
}

// The default chord is alt+u, it is its own action, and the pressed key
// reaches the handler: pressing it on a waiting row marks it seen.
func TestMarkRead_DefaultChordMarksWaitingRowSeen(t *testing.T) {
	require.Equal(t, "alt+u", defaultHotkeyBindings[hotkeyMarkRead])
	require.NotEqual(t, defaultHotkeyBindings[hotkeyMarkUnread], defaultHotkeyBindings[hotkeyMarkRead])

	h, inst, db := markReadHome(t, session.StatusWaiting)
	require.False(t, inst.GetTmuxSession().IsAcknowledged())

	_, _ = h.handleMainKey(markReadKey)

	require.True(t, inst.GetTmuxSession().IsAcknowledged(), "in-memory seen mark")
	require.True(t, storedAck(t, db, inst.ID), "state.db acknowledged")
	require.False(t, inst.AcknowledgedAt().IsZero(), "visit time recorded")
	require.Contains(t, footerText(h), "Marked")
	require.True(t, isFooterNotice(h.err), "success is a notice, not an error")
}

func TestMarkRead_StoreFailureDoesNotReportSuccess(t *testing.T) {
	h, _, db := markReadHome(t, session.StatusWaiting)
	require.NoError(t, db.Close())

	_, _ = h.handleMainKey(markReadKey)

	require.False(t, isFooterNotice(h.err), "a failed store must not produce a success notice")
	require.Contains(t, footerText(h), "cannot verify the saved visit")
}

func TestMarkRead_RejectedVisitDoesNotReportSuccess(t *testing.T) {
	h, inst, db := markReadHome(t, session.StatusWaiting)
	pane := inst.GetTmuxSession()
	require.NoError(t, pane.Start("sleep 300"))
	t.Cleanup(func() { _ = pane.Kill() })
	session.SetMarkSeenHookForTest(func() {
		require.NoError(t, pane.RespawnPane("sleep 300"))
	})
	t.Cleanup(func() { session.SetMarkSeenHookForTest(nil) })

	_, _ = h.handleMainKey(markReadKey)

	require.False(t, storedAck(t, db, inst.ID), "a rejected visit must not be stored")
	require.Contains(t, footerText(h), "was not marked read")
}

// A visit stored by another process is consumed by the running TUI's status
// sweep, rather than only appearing in a freshly loaded CLI process.
func TestMarkRead_SharedVisitReachesRunningHome(t *testing.T) {
	h, inst, db := markReadHome(t, session.StatusWaiting)
	inst.Tool = "claude"
	pane := inst.GetTmuxSession()
	require.NoError(t, pane.Start("sleep 300"))
	t.Cleanup(func() { _ = pane.Kill() })
	stop := time.Now().Add(-time.Minute)
	inst.UpdateHookStatus(&session.HookStatus{Status: "waiting", Event: "Stop", UpdatedAt: stop, ReceivedAt: stop})
	visit := time.Now()
	marked, err := db.SetAcknowledgedAt(inst.ID, visit)
	require.NoError(t, err)
	require.True(t, marked)
	require.False(t, inst.GetTmuxSession().IsAcknowledged())

	tmux.SetServerAliveForTest(t, true)
	h.backgroundStatusUpdate()

	require.True(t, inst.GetTmuxSession().IsAcknowledged(), "the running Home did not apply the shared visit")
	require.False(t, inst.AcknowledgedAt().Before(visit.Truncate(time.Millisecond)), "the shared visit time was not retained")
}

// It is an action like mark_unread: a user can rebind it, and the old chord
// then does nothing.
func TestMarkRead_IsRebindable(t *testing.T) {
	bindings := resolveHotkeys(map[string]string{hotkeyMarkRead: "ctrl+g"})
	require.Equal(t, "ctrl+g", bindings[hotkeyMarkRead])
	lookup, _ := buildHotkeyLookup(bindings)
	require.Equal(t, defaultHotkeyBindings[hotkeyMarkRead], lookup["ctrl+g"], "the new key reaches the action")
	_, stillBound := lookup["alt+u"]
	require.False(t, stillBound, "the default chord no longer reaches it once rebound")
}

// A running, starting, idle or stopped row is left as it is: nothing is
// marked in memory or in state.db, and the footer says it was not waiting.
func TestMarkRead_LeavesOtherStatusesUnchanged(t *testing.T) {
	for _, status := range []session.Status{
		session.StatusRunning, session.StatusStarting, session.StatusIdle, session.StatusStopped,
	} {
		t.Run(string(status), func(t *testing.T) {
			h, inst, db := markReadHome(t, status)
			before := storedAck(t, db, inst.ID)

			_, _ = h.handleMainKey(markReadKey)

			require.Equal(t, status, inst.GetStatusThreadSafe(), "status")
			require.False(t, inst.GetTmuxSession().IsAcknowledged(), "in-memory seen mark")
			require.Equal(t, before, storedAck(t, db, inst.ID), "state.db acknowledged")
			require.True(t, inst.AcknowledgedAt().IsZero(), "no visit time")
			require.Contains(t, footerText(h), "not waiting")
		})
	}
}

// The seen mark ends when the session next goes from running to waiting, as
// after an attach: marking read must not leave a mark that hides it.
func TestMarkRead_NextRunningToWaitingShowsWaitingAgain(t *testing.T) {
	h, inst, _ := markReadHome(t, session.StatusWaiting)
	inst.Tool = "claude"
	pane := inst.GetTmuxSession()
	require.NoError(t, pane.Start("sleep 300"))
	t.Cleanup(func() { _ = pane.Kill() })

	_, _ = h.handleMainKey(markReadKey)
	require.True(t, pane.IsAcknowledged())

	// The session runs a new turn, then stops after the visit: UpdateStatus
	// sees the running edge (clearing the mark) and the new waiting edge.
	later := time.Now().Add(time.Minute)
	inst.UpdateHookStatus(&session.HookStatus{Status: "running", Event: "UserPromptSubmit", UpdatedAt: later, ReceivedAt: later})
	require.NoError(t, inst.UpdateStatus())
	require.Equal(t, session.StatusRunning, inst.GetStatusThreadSafe())

	inst.UpdateHookStatus(&session.HookStatus{Status: "waiting", Event: "Stop", UpdatedAt: later.Add(time.Second), ReceivedAt: later.Add(time.Second)})
	require.NoError(t, inst.UpdateStatus())

	require.False(t, pane.IsAcknowledged(), "the seen mark survived a new turn, so the new waiting is hidden")
	require.Equal(t, session.StatusWaiting, inst.GetStatusThreadSafe())
}

// A turn that ends between the visit time and the write is a turn the user
// has not seen: the stored visit time is the one taken before the status was
// read, so a Stop newer than it still reads as unseen.
func TestMarkRead_StopBetweenVisitTimeAndWriteStaysWaiting(t *testing.T) {
	h, inst, db := markReadHome(t, session.StatusWaiting)
	inst.Tool = "claude"
	pane := inst.GetTmuxSession()
	require.NoError(t, pane.Start("sleep 300"))
	t.Cleanup(func() { _ = pane.Kill() })
	var stop time.Time
	interleavings := 0
	session.SetMarkSeenHookForTest(func() {
		interleavings++
		stop = time.Now().Add(time.Second)
		inst.UpdateHookStatus(&session.HookStatus{Status: "waiting", Event: "Stop", UpdatedAt: stop, ReceivedAt: stop})
	})
	t.Cleanup(func() { session.SetMarkSeenHookForTest(nil) })

	_, _ = h.handleMainKey(markReadKey)

	require.Greater(t, interleavings, 0, "the Stop must land during the visit")
	require.False(t, pane.IsAcknowledged(), "a newer turn must remain unseen")
	require.False(t, storedAck(t, db, inst.ID), "a rejected visit must not be stored")
	require.Contains(t, footerText(h), "was not marked read")
	require.NoError(t, inst.UpdateStatus())
	require.Equal(t, session.StatusWaiting, inst.GetStatusThreadSafe())
}

// The mark is claimed only for the waiting row the visit acknowledged. A row
// that moved on to another status while the mark was being written is
// reported as not marked: "seen" would be a claim about a row the user is no
// longer looking at.
func TestMarkRead_RowThatMovedOnIsNotCalledMarked(t *testing.T) {
	h, inst, db := markReadHome(t, session.StatusWaiting)
	inst.Tool = "claude"
	session.SetMarkSeenHookForTest(func() {
		if _, err := db.WriteStatusIfCurrent(inst.ID, string(session.StatusWaiting), string(session.StatusStopped), inst.Tool); err != nil {
			t.Errorf("move the row on: %v", err)
		}
	})
	t.Cleanup(func() { session.SetMarkSeenHookForTest(nil) })

	_, _ = h.handleMainKey(markReadKey)

	require.NotContains(t, footerText(h), "Marked", "a row that moved on must not be reported as marked")
	require.Contains(t, footerText(h), "not saved or session state changed")
}

// A status sweep can settle the acknowledged row to idle before the handler
// reads it back: the visit stuck, so the key still says marked.
func TestMarkRead_SweptIdleRowIsStillMarked(t *testing.T) {
	h, inst, db := markReadHome(t, session.StatusWaiting)
	inst.Tool = "claude"
	session.SetMarkSeenHookForTest(func() {
		applied, err := db.WriteStatusIfCurrent(inst.ID, string(session.StatusWaiting), string(session.StatusIdle), inst.Tool)
		if err != nil || !applied {
			t.Errorf("settle the row to idle: applied=%v err=%v", applied, err)
		}
	})
	t.Cleanup(func() { session.SetMarkSeenHookForTest(nil) })

	_, _ = h.handleMainKey(markReadKey)

	rows, err := db.ReadAllStatuses()
	require.NoError(t, err)
	require.Equal(t, string(session.StatusIdle), rows[inst.ID].Status, "the sweep must have settled the row to idle")
	require.Contains(t, footerText(h), "Marked")
	require.NotContains(t, footerText(h), "not saved")
}

// The footer prints the session title, which can carry terminal control
// sequences a session set: the notice shows it cleaned, as other footer text
// does.
func TestMarkRead_NoticeCleansTheTitle(t *testing.T) {
	h, inst, _ := markReadHome(t, session.StatusWaiting)
	inst.Title = "build\x1b]52;c;ZXZpbA==\x07 job"

	_, _ = h.handleMainKey(markReadKey)

	require.True(t, inst.GetTmuxSession().IsAcknowledged())
	require.NotContains(t, footerText(h), "\x1b", "an escape sequence in the title reached the footer")
	require.NotContains(t, footerText(h), "\x07", "a BEL in the title reached the footer")
	require.Contains(t, footerText(h), "job")
}

// A remote row has no acknowledge verb to forward to yet: the key says so,
// changes nothing and starts no command.
func TestMarkRead_RemoteRowSaysNotAvailable(t *testing.T) {
	h, _, _ := markReadHome(t, session.StatusWaiting)
	remote := session.RemoteSessionInfo{ID: "r1", Title: "remote work", Status: "waiting", RemoteName: "dev", Tool: "claude"}
	h.flatItems = []session.Item{{Type: session.ItemTypeRemoteSession, RemoteSession: &remote, RemoteName: "dev"}}
	h.cursor = 0

	_, cmd := h.handleMainKey(markReadKey)

	require.Nil(t, cmd, "no command is started for a remote row")
	require.Contains(t, footerText(h), "not available for remote sessions")
	require.False(t, isFooterNotice(h.err), "a refusal is an error, not a success notice")
	require.Equal(t, "waiting", remote.Status, "the remote row is untouched")
}

// On a group header or an empty list the key explains itself and does nothing.
func TestMarkRead_NonSessionRowExplainsItself(t *testing.T) {
	h, inst, _ := markReadHome(t, session.StatusWaiting)
	h.flatItems = []session.Item{{Type: session.ItemTypeGroup}}
	h.cursor = 0

	_, cmd := h.handleMainKey(markReadKey)

	require.Nil(t, cmd)
	require.Contains(t, footerText(h), "select a session first")
	require.False(t, inst.GetTmuxSession().IsAcknowledged(), "no session was marked")
}
