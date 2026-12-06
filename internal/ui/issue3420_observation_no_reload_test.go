package ui

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// issue3420LoadCapture observes tea.Cmds constructed by Home.sessionLoadCmd via
// Home's explicit onSessionLoadCmd test seam (issue #3420 round 3 MINOR). This
// lets tests run each load command in isolation and verify the loadSessionsMsg
// it produces without relying on function-name reflection or executing sibling
// batch commands (such as blocking reload listeners, preview fetches, or remote
// session polls).
type issue3420LoadCapture struct {
	h    *Home
	cmds []tea.Cmd
}

func newIssue3420LoadCapture(h *Home) *issue3420LoadCapture {
	c := &issue3420LoadCapture{h: h}
	h.onSessionLoadCmd = func(cmd tea.Cmd) {
		c.cmds = append(c.cmds, cmd)
	}
	return c
}

// update delivers msg to Home.Update and returns every sessionLoadCmd emitted
// during that Update call. Whenever a load command is issued, it also verifies
// Home.Update returned a non-nil tea.Cmd.
func (c *issue3420LoadCapture) update(t *testing.T, msg tea.Msg) []tea.Cmd {
	t.Helper()
	before := len(c.cmds)
	_, retCmd := c.h.Update(msg)
	emitted := append([]tea.Cmd(nil), c.cmds[before:]...)
	if len(emitted) > 0 {
		require.NotNil(t, retCmd, "Home.Update(%T) issued %d sessionLoadCmd(s) but returned nil tea.Cmd", msg, len(emitted))
	}
	return emitted
}

// runLoadCmd executes a captured sessionLoadCmd in isolation and asserts it
// yields a loadSessionsMsg.
func runLoadCmd(t *testing.T, cmd tea.Cmd) loadSessionsMsg {
	t.Helper()
	require.NotNil(t, cmd, "expected non-nil sessionLoadCmd")
	msg := cmd()
	loadMsg, ok := msg.(loadSessionsMsg)
	require.True(t, ok, "sessionLoadCmd must yield loadSessionsMsg, got %T", msg)
	return loadMsg
}

// runFullLoadToCompletion executes cmd (and any trailing reload emitted while
// delivering its loadSessionsMsg), asserting every load completes without error
// and leaves Home's reload gate and indicators clear.
func (c *issue3420LoadCapture) runFullLoadToCompletion(t *testing.T, cmd tea.Cmd) {
	t.Helper()
	loadMsg := runLoadCmd(t, cmd)
	require.NoError(t, loadMsg.err, "loadSessionsMsg must complete without error")

	for step := 0; step < 8; step++ {
		nextCmds := c.update(t, loadMsg)
		require.Nil(t, c.h.err, "Home.Update(loadSessionsMsg) must not record an error")
		require.LessOrEqual(t, len(nextCmds), 1, "at most one trailing reload may be scheduled per completion")
		if len(nextCmds) == 0 {
			break
		}
		loadMsg = runLoadCmd(t, nextCmds[0])
		require.NoError(t, loadMsg.err, "trailing loadSessionsMsg must complete without error")
	}
	require.False(t, c.h.storageReloadInFlight, "storageReloadInFlight must clear when reload completes")
	require.False(t, c.h.storageReloadDirty, "storageReloadDirty must clear when reload completes")
	require.False(t, c.h.isReloading, "isReloading must clear when reload completes")
}

// setupIssue3420Home creates an isolated Home with two fixture instances
// (errInst in StatusError and activeInst in StatusWaiting), a fake tmux counter
// that reports no live sessions, and a settled StorageWatcher.
func setupIssue3420Home(t *testing.T) (*Home, *session.Storage, *StorageWatcher, *session.Instance, *session.Instance, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("AGENTDECK_SKIP_UPDATE_CHECK", "1")
	t.Setenv("AGENTDECK_SUPPRESS_TMUX_WARNING", "1")
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)

	// Fake tmux that counts launches and reports no live sessions so an
	// error-status instance warms lastErrorCheck without touching a real server.
	tmuxDir := t.TempDir()
	callsPath := filepath.Join(tmuxDir, "calls")
	fakeTmux := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
if [ "$1" = -u ]; then shift; fi
if [ "$1" = -L ] || [ "$1" = -S ]; then shift 2; fi
case "$1" in
has-session) exit 1 ;;
list-sessions|list-windows|list-panes) exit 1 ;;
*) exit 1 ;;
esac
`, callsPath)
	require.NoError(t, os.WriteFile(filepath.Join(tmuxDir, "tmux"), []byte(fakeTmux), 0o755))
	t.Setenv("PATH", tmuxDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	tmux.ResetSocketSessionCacheForTest()
	t.Cleanup(tmux.ResetSocketSessionCacheForTest)

	storage, err := session.NewStorageWithProfile("_issue3420")
	require.NoError(t, err)
	t.Cleanup(func() { _ = storage.Close() })

	h := NewHome()
	if h.storageWatcher != nil {
		_ = h.storageWatcher.Close()
	}
	h.storage = storage
	h.profile = "_issue3420"
	h.width, h.height = 120, 40

	errInst := session.NewInstanceWithTool("ghost-err", t.TempDir(), "claude")
	errInst.Status = session.StatusError
	errInst.CreatedAt = time.Now().Add(-time.Hour)
	errInst.LastStartedAt = time.Now().Add(-30 * time.Minute)

	activeInst := session.NewInstanceWithTool("active-worker", t.TempDir(), "claude")
	activeInst.Status = session.StatusWaiting
	activeInst.CreatedAt = time.Now().Add(-time.Hour)
	activeInst.LastStartedAt = time.Now().Add(-30 * time.Minute)

	h.instances = []*session.Instance{errInst, activeInst}
	h.instanceByID = map[string]*session.Instance{
		errInst.ID:    errInst,
		activeInst.ID: activeInst,
	}
	h.groupTree = session.NewGroupTree(h.instances)
	require.NoError(t, storage.SaveWithGroups(h.instances, h.groupTree))

	w, err := NewStorageWatcher(storage.GetDB())
	require.NoError(t, err)
	t.Cleanup(func() { _ = w.Close() })
	h.storageWatcher = w

	// Settle the initial load through Home so h.instances matches SQLite and
	// the watcher has acknowledged the baseline snapshot.
	w.checkAndNotify()
	requireWatcherSignal(t, w)
	initCmd := h.sessionLoadCmd(nil, false)
	_, _ = h.Update(initCmd())
	w.checkAndNotify()
	requireNoWatcherSignal(t, w)

	loadedErr := h.getInstanceByID(errInst.ID)
	loadedActive := h.getInstanceByID(activeInst.ID)
	require.NotNil(t, loadedErr)
	require.NotNil(t, loadedActive)
	return h, storage, w, loadedErr, loadedActive, callsPath
}

// fakeTmuxCallsFor returns the fake tmux invocations that target inst's own
// tmux session. The calls file is shared by every tmux exec in the test
// binary (the fake is found through PATH), so counting every line also
// counted unrelated listings and leftover async calls; on CI that made the
// warm-throttle assertions flaky (F3 of the #3425 review). Probes of inst
// always name its unique session, so only those lines prove a probe.
func fakeTmuxCallsFor(t *testing.T, callsPath string, inst *session.Instance) []string {
	t.Helper()
	require.NotNil(t, inst)
	ts := inst.GetTmuxSession()
	require.NotNil(t, ts, "instance %s has no tmux session to match probes against", inst.ID)
	name := ts.TmuxName()
	require.NotEmpty(t, name)
	raw, err := os.ReadFile(callsPath)
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	var calls []string
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.Contains(line, name) {
			calls = append(calls, line)
		}
	}
	return calls
}

// TestIssue3420_ObservationOnlyChangeAppliesInPlaceWithoutFullReload verifies
// that observation-only writes (last_activity_at, hook_lag, status,
// last_accessed) update existing instances in place without triggering a full
// registry reload or resetting an unrelated error instance's probe throttle.
func TestIssue3420_ObservationOnlyChangeAppliesInPlaceWithoutFullReload(t *testing.T) {
	h, storage, w, errInst, activeInst, callsPath := setupIssue3420Home(t)
	db := storage.GetDB()

	// Warm errInst's 30s error existence-check throttle.
	require.NoError(t, errInst.UpdateStatus())
	require.NoError(t, os.WriteFile(callsPath, nil, 0o600))
	// Control: while throttle is warm, a second UpdateStatus spawns 0 probes.
	require.NoError(t, errInst.UpdateStatus())
	require.Empty(t, fakeTmuxCallsFor(t, callsPath, errInst), "control: warm error throttle should skip probes")

	// 1. Commit an observation-only WriteLastActivityAt on activeInst.
	obsActivity := time.Now().Truncate(time.Second)
	require.NoError(t, db.WriteLastActivityAt(activeInst.ID, obsActivity))

	seqBefore := h.sessionLoadSequence
	w.checkAndNotify()
	requireWatcherSignal(t, w)
	_, _ = h.Update(storageChangedMsg{})

	require.Equal(t, seqBefore, h.sessionLoadSequence, "observation-only WriteLastActivityAt must NOT issue a full reload")
	require.False(t, h.isReloading, "observation-only update must NOT set isReloading")
	require.Same(t, errInst, h.getInstanceByID(errInst.ID), "error instance must NOT be reconstructed on observation-only write")
	require.Same(t, activeInst, h.getInstanceByID(activeInst.ID), "active instance must be updated in place")
	require.Equal(t, obsActivity.Unix(), activeInst.LastActivityAt().Unix(), "in-place last_activity_at must be applied")

	// Warm throttle on errInst must still skip probes.
	require.NoError(t, os.WriteFile(callsPath, nil, 0o600))
	require.NoError(t, errInst.UpdateStatus())
	require.Empty(t, fakeTmuxCallsFor(t, callsPath, errInst), "warm error throttle was reset by observation-only write")

	// Settled: no further signal until another write occurs.
	w.checkAndNotify()
	requireNoWatcherSignal(t, w)

	// 2. Commit observation-only status + last_accessed + hook_lag writes.
	obsAccessed := time.Now().Add(-5 * time.Second).Truncate(time.Second)
	_, err := db.DB().Exec("UPDATE instances SET status = ?, last_accessed = ? WHERE id = ?",
		string(session.StatusRunning), obsAccessed.Unix(), activeInst.ID)
	require.NoError(t, err)
	hookLagRaw := json.RawMessage(`{"hook_ts":1700000000,"first_idle_at":1700000005,"last_idle_at":1700000020,"last_sample_at":1700000020,"last_sample_at_ms":1700000020000}`)
	require.NoError(t, db.WriteToolDataExtra(activeInst.ID, "hook_lag", hookLagRaw))

	w.checkAndNotify()
	requireWatcherSignal(t, w)
	_, _ = h.Update(storageChangedMsg{})

	require.Equal(t, seqBefore, h.sessionLoadSequence, "status/last_accessed/hook_lag writes must NOT trigger full reload")
	require.Same(t, errInst, h.getInstanceByID(errInst.ID), "error instance must NOT be replaced")
	require.Same(t, activeInst, h.getInstanceByID(activeInst.ID), "active instance must NOT be replaced")
	require.Equal(t, session.StatusRunning, activeInst.GetStatusThreadSafe(), "observed status must be applied in place")
	require.Equal(t, obsAccessed.Unix(), activeInst.GetLastAccessedAtThreadSafe().Unix(), "observed last_accessed must be applied in place")

	// 3. Heartbeat / metadata-only Touch must not signal or replace instances.
	require.NoError(t, db.Touch())
	w.checkAndNotify()
	requireNoWatcherSignal(t, w)
	require.Same(t, errInst, h.getInstanceByID(errInst.ID))
}

// TestIssue3420_StructuralChangesTriggerFullReload verifies that every
// structural change (identity, lifecycle, membership, config, native bindings,
// spawn changes, groups, and unknown tool_data keys) still triggers a full
// reload, and that transient probe state is carried only across unchanged
// session/spawn identity.
func TestIssue3420_StructuralChangesTriggerFullReload(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(t *testing.T, db *statedb.StateDB, errInst, activeInst *session.Instance)
		verify func(t *testing.T, h *Home, errInst, activeInst *session.Instance)
	}{
		{
			name: "title_change",
			mutate: func(t *testing.T, db *statedb.StateDB, _, activeInst *session.Instance) {
				_, err := db.DB().Exec("UPDATE instances SET title = ? WHERE id = ?", "renamed-worker", activeInst.ID)
				require.NoError(t, err)
			},
			verify: func(t *testing.T, h *Home, _, activeInst *session.Instance) {
				require.Equal(t, "renamed-worker", h.getInstanceByID(activeInst.ID).GetTitleThreadSafe())
			},
		},
		{
			name: "account_change",
			mutate: func(t *testing.T, db *statedb.StateDB, _, activeInst *session.Instance) {
				_, err := db.DB().Exec("UPDATE instances SET account = ? WHERE id = ?", "work-acct", activeInst.ID)
				require.NoError(t, err)
			},
			verify: func(t *testing.T, h *Home, _, activeInst *session.Instance) {
				require.Equal(t, "work-acct", h.getInstanceByID(activeInst.ID).GetAccountThreadSafe())
			},
		},
		{
			name: "command_wrapper_path_tool_change",
			mutate: func(t *testing.T, db *statedb.StateDB, _, activeInst *session.Instance) {
				_, err := db.DB().Exec("UPDATE instances SET command = ?, wrapper = ? WHERE id = ?", "codex", "env FOO=1", activeInst.ID)
				require.NoError(t, err)
			},
			verify: func(t *testing.T, h *Home, _, activeInst *session.Instance) {
				loaded := h.getInstanceByID(activeInst.ID)
				require.Equal(t, "codex", loaded.Command)
				require.Equal(t, "env FOO=1", loaded.Wrapper)
			},
		},
		{
			name: "native_binding_in_tool_data",
			mutate: func(t *testing.T, db *statedb.StateDB, _, activeInst *session.Instance) {
				require.NoError(t, db.WriteToolDataExtra(activeInst.ID, "claude_session_id", json.RawMessage(`"claude-sess-xyz"`)))
			},
			verify: func(t *testing.T, h *Home, _, activeInst *session.Instance) {
				require.Equal(t, "claude-sess-xyz", h.getInstanceByID(activeInst.ID).ClaudeSessionID)
			},
		},
		{
			name: "unknown_tool_data_field_conservative_reload",
			mutate: func(t *testing.T, db *statedb.StateDB, _, activeInst *session.Instance) {
				require.NoError(t, db.WriteToolDataExtra(activeInst.ID, "unknown_future_field", json.RawMessage(`"enabled"`)))
			},
			verify: func(t *testing.T, h *Home, _, activeInst *session.Instance) {
				require.NotNil(t, h.getInstanceByID(activeInst.ID))
			},
		},
		{
			name: "malformed_tool_data_conservative_reload",
			mutate: func(t *testing.T, db *statedb.StateDB, _, activeInst *session.Instance) {
				_, err := db.DB().Exec("UPDATE instances SET tool_data = ? WHERE id = ?", "{not-valid-json", activeInst.ID)
				require.NoError(t, err)
			},
			verify: func(t *testing.T, h *Home, _, activeInst *session.Instance) {
				require.NotNil(t, h.getInstanceByID(activeInst.ID))
			},
		},
		{
			name: "session_addition",
			mutate: func(t *testing.T, db *statedb.StateDB, _, _ *session.Instance) {
				require.NoError(t, db.SaveInstance(&statedb.InstanceRow{
					ID: "added-row", Title: "added", Tool: "shell", Status: "idle",
					ProjectPath: t.TempDir(), CreatedAt: time.Now(), ToolData: json.RawMessage(`{}`),
				}))
			},
			verify: func(t *testing.T, h *Home, _, _ *session.Instance) {
				require.NotNil(t, h.getInstanceByID("added-row"))
			},
		},
		{
			name: "session_deletion",
			mutate: func(t *testing.T, db *statedb.StateDB, _, activeInst *session.Instance) {
				require.NoError(t, db.DeleteInstance(activeInst.ID))
			},
			verify: func(t *testing.T, h *Home, _, activeInst *session.Instance) {
				require.Nil(t, h.getInstanceByID(activeInst.ID))
			},
		},
		{
			name: "group_membership_and_order",
			mutate: func(t *testing.T, db *statedb.StateDB, _, activeInst *session.Instance) {
				_, err := db.DB().Exec("UPDATE instances SET group_path = ?, sort_order = ? WHERE id = ?", "ops/sub", 99, activeInst.ID)
				require.NoError(t, err)
			},
			verify: func(t *testing.T, h *Home, _, activeInst *session.Instance) {
				loaded := h.getInstanceByID(activeInst.ID)
				require.Equal(t, "ops/sub", loaded.GroupPath)
				require.Equal(t, 99, loaded.Order)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, storage, w, errInst, activeInst, callsPath := setupIssue3420Home(t)
			loads := newIssue3420LoadCapture(h)
			// Warm errInst's error throttle before the structural reload.
			require.NoError(t, errInst.UpdateStatus())
			require.NoError(t, os.WriteFile(callsPath, nil, 0o600))

			seqBefore := h.sessionLoadSequence
			tc.mutate(t, storage.GetDB(), errInst, activeInst)

			w.checkAndNotify()
			requireWatcherSignal(t, w)
			emitted := loads.update(t, storageChangedMsg{})
			require.Greater(t, h.sessionLoadSequence, seqBefore, "structural change %s must trigger full reload", tc.name)
			require.Len(t, emitted, 1, "structural change %s must issue exactly one load command", tc.name)

			loads.runFullLoadToCompletion(t, emitted[0])

			tc.verify(t, h, errInst, activeInst)

			// Across a structural reload where errInst's own identity/spawn did NOT
			// change, its warm error throttle must carry over.
			reloadedErr := h.getInstanceByID(errInst.ID)
			require.NotNil(t, reloadedErr)
			require.NoError(t, reloadedErr.UpdateStatus())
			require.Empty(t, fakeTmuxCallsFor(t, callsPath, reloadedErr), "unchanged error instance should retain warm throttle across unrelated structural reload")
		})
	}

	t.Run("spawn_change_invalidates_probe_throttle", func(t *testing.T) {
		h, storage, w, errInst, _, callsPath := setupIssue3420Home(t)
		loads := newIssue3420LoadCapture(h)
		require.NoError(t, errInst.UpdateStatus())
		require.NoError(t, os.WriteFile(callsPath, nil, 0o600))

		// Genuine spawn change on errInst (new last_started_at).
		newStart := time.Now().Truncate(time.Second)
		rawStart, err := json.Marshal(newStart.Unix())
		require.NoError(t, err)
		require.NoError(t, storage.GetDB().WriteToolDataExtra(errInst.ID, "last_started_at", rawStart))

		seqBefore := h.sessionLoadSequence
		w.checkAndNotify()
		requireWatcherSignal(t, w)
		emitted := loads.update(t, storageChangedMsg{})
		require.Greater(t, h.sessionLoadSequence, seqBefore, "spawn change must trigger full reload")
		require.Len(t, emitted, 1)
		loads.runFullLoadToCompletion(t, emitted[0])

		reloadedErr := h.getInstanceByID(errInst.ID)
		require.NotNil(t, reloadedErr)
		// Because errInst had a genuine spawn change, old probe throttle must NOT
		// carry over: UpdateStatus must probe tmux again.
		require.NoError(t, reloadedErr.UpdateStatus())
		require.NotEmpty(t, fakeTmuxCallsFor(t, callsPath, reloadedErr), "genuine spawn change must invalidate carried probe throttle")
	})
}

// TestIssue3420_CoalescesInvalidationsDuringInFlightLoad verifies that while a
// full reload is in flight, N further storageChangedMsg invalidations enqueue
// zero concurrent loads and coalesce into exactly ONE trailing load after the
// in-flight load completes, propagating changes committed during the load.
func TestIssue3420_CoalescesInvalidationsDuringInFlightLoad(t *testing.T) {
	h, storage, w, _, activeInst, _ := setupIssue3420Home(t)
	loads := newIssue3420LoadCapture(h)
	db := storage.GetDB()

	// Structural change #1 starts Load #1.
	_, err := db.DB().Exec("UPDATE instances SET title = ? WHERE id = ?", "rev-1", activeInst.ID)
	require.NoError(t, err)
	w.checkAndNotify()
	requireWatcherSignal(t, w)

	seq0 := h.sessionLoadSequence
	emitted1 := loads.update(t, storageChangedMsg{})
	require.Equal(t, seq0+1, h.sessionLoadSequence, "first structural change should launch Load #1")
	require.Len(t, emitted1, 1, "Load #1 must issue exactly one sessionLoadCmd")
	// Execute Load #1's DB read BEFORE change #2 lands (simulating an in-flight
	// load held behind a barrier before delivering loadSessionsMsg to Home).
	load1Msg := runLoadCmd(t, emitted1[0])
	require.NoError(t, load1Msg.err)

	// While Load #1 is still in flight, commit structural change #2 and fire N=6
	// invalidations into Home.Update.
	_, err = db.DB().Exec("UPDATE instances SET title = ? WHERE id = ?", "rev-2-during-load", activeInst.ID)
	require.NoError(t, err)
	w.checkAndNotify()
	requireWatcherSignal(t, w)

	const nInvalidations = 6
	for i := 0; i < nInvalidations; i++ {
		emittedDuring := loads.update(t, storageChangedMsg{})
		require.Empty(t, emittedDuring, "invalidation %d during in-flight load must not emit a load command", i+1)
		require.Equal(t, seq0+1, h.sessionLoadSequence,
			"invalidation %d during in-flight load must NOT spawn another concurrent load", i+1)
	}

	// Now Load #1 completes and delivers its loadSessionsMsg.
	// Home must apply Load #1 AND return exactly ONE trailing load command.
	trailingCmds := loads.update(t, load1Msg)
	require.Equal(t, seq0+2, h.sessionLoadSequence, "completing Load #1 with dirty flag must schedule exactly ONE trailing load")
	require.Len(t, trailingCmds, 1, "expected exactly one trailing load command after Load #1")

	// Execute the single trailing load (Load #2).
	load2Msg := runLoadCmd(t, trailingCmds[0])
	require.NoError(t, load2Msg.err)

	afterLoad2Cmds := loads.update(t, load2Msg)
	require.Equal(t, seq0+2, h.sessionLoadSequence, "must NOT schedule a third load after trailing load settles")
	require.Empty(t, afterLoad2Cmds, "no extra trailing load should be emitted once settled")
	require.False(t, h.storageReloadInFlight)
	require.False(t, h.storageReloadDirty)
	require.False(t, h.isReloading)
	require.Equal(t, "rev-2-during-load", h.getInstanceByID(activeInst.ID).GetTitleThreadSafe(),
		"structural change committed during Load #1 must propagate via the single trailing load")

	// Watcher must be completely settled now.
	w.checkAndNotify()
	requireNoWatcherSignal(t, w)
}

// TestIssue3420_StaleAndFailedLoadClearsGateAndRunsTrailingReload verifies that
// when an in-flight watcher-driven load completes with a stale watcher ticket,
// replaced watcher, error, or is superseded by a newer non-watcher load,
// storageReloadInFlight always clears cleanly and any coalesced
// storageReloadDirty invalidation launches its trailing reload rather than
// leaving the gate permanently stuck (issue #3420 MAJOR).
func TestIssue3420_StaleAndFailedLoadClearsGateAndRunsTrailingReload(t *testing.T) {
	t.Run("stale_watcher_ticket_with_dirty_runs_trailing_reload", func(t *testing.T) {
		h, storage, w, _, activeInst, _ := setupIssue3420Home(t)
		loads := newIssue3420LoadCapture(h)
		db := storage.GetDB()

		_, err := db.DB().Exec("UPDATE instances SET title = ? WHERE id = ?", "before-stale", activeInst.ID)
		require.NoError(t, err)
		w.checkAndNotify()
		requireWatcherSignal(t, w)

		seq0 := h.sessionLoadSequence
		emitted1 := loads.update(t, storageChangedMsg{})
		require.True(t, h.storageReloadInFlight, "in-flight gate must be armed")
		require.Equal(t, seq0+1, h.sessionLoadSequence)
		require.Len(t, emitted1, 1)
		load1Msg := runLoadCmd(t, emitted1[0])

		// Advance the watcher's sequence so load1Msg's watcherTicket is now stale.
		_ = w.issueLoad()

		// Commit a newer structural change and deliver a storageChangedMsg while
		// load1 is in flight (marks storageReloadDirty = true).
		_, err = db.DB().Exec("UPDATE instances SET title = ? WHERE id = ?", "after-stale-recovery", activeInst.ID)
		require.NoError(t, err)
		require.Empty(t, loads.update(t, storageChangedMsg{}))
		require.True(t, h.storageReloadDirty, "invalidation during in-flight load must set dirty flag")

		// Deliver the stale load1Msg. Gate must clear and launch trailing reload!
		trailingCmds := loads.update(t, load1Msg)
		require.Len(t, trailingCmds, 1, "stale load with dirty flag must launch trailing reload instead of sticking gate")
		require.Equal(t, seq0+2, h.sessionLoadSequence, "trailing reload must advance sessionLoadSequence")

		load2 := runLoadCmd(t, trailingCmds[0])
		require.NoError(t, load2.err)
		require.Empty(t, loads.update(t, load2))

		require.False(t, h.storageReloadInFlight, "gate must be clear after trailing reload completes")
		require.False(t, h.storageReloadDirty, "dirty flag must be clear after trailing reload completes")
		require.False(t, h.isReloading, "isReloading must be clear after trailing reload completes")
		require.Equal(t, "after-stale-recovery", h.getInstanceByID(activeInst.ID).GetTitleThreadSafe())
	})

	t.Run("stale_watcher_ticket_without_dirty_clears_gate_for_next_change", func(t *testing.T) {
		h, storage, w, _, activeInst, _ := setupIssue3420Home(t)
		loads := newIssue3420LoadCapture(h)
		db := storage.GetDB()

		_, err := db.DB().Exec("UPDATE instances SET title = ? WHERE id = ?", "stale-no-dirty", activeInst.ID)
		require.NoError(t, err)
		w.checkAndNotify()
		requireWatcherSignal(t, w)

		seq0 := h.sessionLoadSequence
		emitted1 := loads.update(t, storageChangedMsg{})
		require.Len(t, emitted1, 1)
		load1Msg := runLoadCmd(t, emitted1[0])

		// Make load1's ticket stale without setting dirty.
		_ = w.issueLoad()
		require.Empty(t, loads.update(t, load1Msg))

		require.False(t, h.storageReloadInFlight, "stale load must clear storageReloadInFlight so future reloads are not ignored")
		require.False(t, h.isReloading, "stale load must clear isReloading")

		// A subsequent storage change must NOT be ignored!
		_, err = db.DB().Exec("UPDATE instances SET title = ? WHERE id = ?", "next-after-stale", activeInst.ID)
		require.NoError(t, err)
		w.checkAndNotify()
		requireWatcherSignal(t, w)
		emitted2 := loads.update(t, storageChangedMsg{})
		require.Greater(t, h.sessionLoadSequence, seq0+1, "subsequent change after stale load must launch a reload")
		require.Len(t, emitted2, 1)
		loads.runFullLoadToCompletion(t, emitted2[0])
		require.Equal(t, "next-after-stale", h.getInstanceByID(activeInst.ID).GetTitleThreadSafe())
	})

	t.Run("failed_load_clears_gate_and_runs_trailing_reload", func(t *testing.T) {
		h, storage, w, _, activeInst, _ := setupIssue3420Home(t)
		loads := newIssue3420LoadCapture(h)
		db := storage.GetDB()

		_, err := db.DB().Exec("UPDATE instances SET title = ? WHERE id = ?", "before-err", activeInst.ID)
		require.NoError(t, err)
		w.checkAndNotify()
		requireWatcherSignal(t, w)

		seq0 := h.sessionLoadSequence
		emitted1 := loads.update(t, storageChangedMsg{})
		require.True(t, h.storageReloadInFlight)
		require.Len(t, emitted1, 1)
		load1Msg := runLoadCmd(t, emitted1[0])

		// Commit a newer change and mark dirty while Load #1 is in flight.
		_, err = db.DB().Exec("UPDATE instances SET title = ? WHERE id = ?", "recovered-after-err", activeInst.ID)
		require.NoError(t, err)
		require.Empty(t, loads.update(t, storageChangedMsg{}))
		require.True(t, h.storageReloadDirty)

		// Deliver a failed loadSessionsMsg for Load #1.
		failedMsg := load1Msg
		failedMsg.err = errors.New("injected sqlite busy error")
		failedMsg.instances = nil
		failedMsg.persistedSnapshot = nil
		trailingCmds := loads.update(t, failedMsg)
		require.Equal(t, seq0+2, h.sessionLoadSequence, "failed load with dirty flag must launch trailing reload")
		require.Len(t, trailingCmds, 1)
		h.err = nil
		loads.runFullLoadToCompletion(t, trailingCmds[0])
		require.Equal(t, "recovered-after-err", h.getInstanceByID(activeInst.ID).GetTitleThreadSafe())
	})

	t.Run("replaced_watcher_stale_load_clears_gate", func(t *testing.T) {
		h, storage, w1, _, activeInst, _ := setupIssue3420Home(t)
		loads := newIssue3420LoadCapture(h)
		db := storage.GetDB()

		_, err := db.DB().Exec("UPDATE instances SET title = ? WHERE id = ?", "before-swap", activeInst.ID)
		require.NoError(t, err)
		w1.checkAndNotify()
		requireWatcherSignal(t, w1)

		emitted1 := loads.update(t, storageChangedMsg{})
		require.True(t, h.storageReloadInFlight)
		require.Len(t, emitted1, 1)
		load1Msg := runLoadCmd(t, emitted1[0])

		// Swap storageWatcher while Load #1 is in flight.
		w2, err := NewStorageWatcher(db)
		require.NoError(t, err)
		t.Cleanup(func() { _ = w2.Close() })
		h.storageWatcher = w2

		require.Empty(t, loads.update(t, load1Msg))
		require.False(t, h.storageReloadInFlight, "stale load from replaced watcher must clear gate")
		require.False(t, h.isReloading, "stale load from replaced watcher must clear isReloading")
	})

	t.Run("superseded_by_newer_non_watcher_load_stale_ticket_clears_gate", func(t *testing.T) {
		h, storage, w, _, activeInst, _ := setupIssue3420Home(t)
		loads := newIssue3420LoadCapture(h)
		db := storage.GetDB()

		_, err := db.DB().Exec("UPDATE instances SET title = ? WHERE id = ?", "before-supersede", activeInst.ID)
		require.NoError(t, err)
		w.checkAndNotify()
		requireWatcherSignal(t, w)

		seq0 := h.sessionLoadSequence
		emitted1 := loads.update(t, storageChangedMsg{})
		require.True(t, h.storageReloadInFlight, "watcher load must arm gate")
		require.Equal(t, seq0+1, h.sessionLoadSequence)
		require.Len(t, emitted1, 1)
		load1Msg := runLoadCmd(t, emitted1[0])

		// Supersede the in-flight watcher load with a newer non-watcher load.
		emitted2 := loads.update(t, importReloadMsg{})
		require.Equal(t, seq0+2, h.sessionLoadSequence, "non-watcher load must advance sessionLoadSequence")
		require.Len(t, emitted2, 1)
		load2Msg := runLoadCmd(t, emitted2[0])

		// Advance watcher sequence so load2's watcherTicket is also stale.
		_ = w.issueLoad()

		// Deliver the superseding load2 (stale ticket) and the superseded load1.
		require.Empty(t, loads.update(t, load2Msg))
		require.False(t, h.storageReloadInFlight, "superseding non-watcher load completion must clear watcher reload gate")
		require.False(t, h.isReloading, "superseding non-watcher load completion must clear isReloading")

		// Late arrival of superseded load1 must remain a harmless no-op.
		require.Empty(t, loads.update(t, load1Msg))
		require.False(t, h.storageReloadInFlight)

		// A later storage change must start a fresh reload and converge.
		_, err = db.DB().Exec("UPDATE instances SET title = ? WHERE id = ?", "after-superseded-recovery", activeInst.ID)
		require.NoError(t, err)
		w.checkAndNotify()
		requireWatcherSignal(t, w)
		seqBeforeNext := h.sessionLoadSequence
		emittedNext := loads.update(t, storageChangedMsg{})
		require.Greater(t, h.sessionLoadSequence, seqBeforeNext, "later storage change must start a new reload after gate clears")
		require.Len(t, emittedNext, 1)
		loads.runFullLoadToCompletion(t, emittedNext[0])
		require.Equal(t, "after-superseded-recovery", h.getInstanceByID(activeInst.ID).GetTitleThreadSafe())
	})

	t.Run("superseded_watcher_load_hands_over_gate_until_newer_completes", func(t *testing.T) {
		h, storage, w, _, activeInst, _ := setupIssue3420Home(t)
		loads := newIssue3420LoadCapture(h)
		db := storage.GetDB()

		_, err := db.DB().Exec("UPDATE instances SET title = ? WHERE id = ?", "watcher-v1", activeInst.ID)
		require.NoError(t, err)
		w.checkAndNotify()
		requireWatcherSignal(t, w)

		seq0 := h.sessionLoadSequence
		emitted1 := loads.update(t, storageChangedMsg{})
		require.True(t, h.storageReloadInFlight)
		require.Equal(t, seq0+1, h.sessionLoadSequence)
		require.Len(t, emitted1, 1)
		load1Msg := runLoadCmd(t, emitted1[0])

		// Supersede with a newer non-watcher load (ctrl+r). The explicit load
		// capture isolates sessionLoadCmd without invoking fetchRemoteSessions.
		emitted2 := loads.update(t, tea.KeyMsg{Type: tea.KeyCtrlR})
		require.Equal(t, seq0+2, h.sessionLoadSequence)
		require.Len(t, emitted2, 1)
		load2Msg := runLoadCmd(t, emitted2[0])

		// Commit a newer structural change and send storageChangedMsg while load2 is in flight.
		_, err = db.DB().Exec("UPDATE instances SET title = ? WHERE id = ?", "during-superseding-load", activeInst.ID)
		require.NoError(t, err)
		require.Empty(t, loads.update(t, storageChangedMsg{}))
		require.True(t, h.storageReloadInFlight, "gate must stay armed while superseding load is in flight")
		require.True(t, h.storageReloadDirty, "invalidation during superseding load must set dirty")
		require.Equal(t, seq0+2, h.sessionLoadSequence, "must not spawn concurrent load while superseding load is in flight")

		// Superseded load1 arrives first: must NOT clear gate early or invalidate load2.
		require.Empty(t, loads.update(t, load1Msg), "superseded watcher load must not start trailing reload while newer load is in flight")
		require.True(t, h.storageReloadInFlight, "gate must stay armed until superseding load completes")
		require.True(t, h.storageReloadDirty, "dirty flag must be preserved for superseding load")
		require.Equal(t, seq0+2, h.sessionLoadSequence)

		// Now superseding load2 completes: clears gate and runs the single trailing reload.
		trailingCmds := loads.update(t, load2Msg)
		require.Equal(t, seq0+3, h.sessionLoadSequence, "superseding load completion must launch trailing reload when dirty")
		require.Len(t, trailingCmds, 1)
		loads.runFullLoadToCompletion(t, trailingCmds[0])
		require.Equal(t, "during-superseding-load", h.getInstanceByID(activeInst.ID).GetTitleThreadSafe())

		// A later storage change still starts a fresh load cleanly.
		_, err = db.DB().Exec("UPDATE instances SET title = ? WHERE id = ?", "after-handover-change", activeInst.ID)
		require.NoError(t, err)
		w.checkAndNotify()
		requireWatcherSignal(t, w)
		seqBeforeNext := h.sessionLoadSequence
		emittedNext := loads.update(t, storageChangedMsg{})
		require.Greater(t, h.sessionLoadSequence, seqBeforeNext)
		require.Len(t, emittedNext, 1)
		loads.runFullLoadToCompletion(t, emittedNext[0])
		require.Equal(t, "after-handover-change", h.getInstanceByID(activeInst.ID).GetTitleThreadSafe())
	})

	t.Run("earlier_non_watcher_load_does_not_gate_newer_watcher_reload", func(t *testing.T) {
		h, storage, w, _, activeInst, _ := setupIssue3420Home(t)
		loads := newIssue3420LoadCapture(h)
		db := storage.GetDB()

		// A non-watcher load (import / ctrl+r / initial) does not arm the
		// watcher reload gate (F1 of the #3425 review: arming it hung
		// TestStorageWatcherAccountOneRefreshComposition and let the late
		// old load apply as current).
		emitted1 := loads.update(t, importReloadMsg{})
		require.False(t, h.storageReloadInFlight, "a non-watcher load must not arm the watcher reload gate")
		require.Len(t, emitted1, 1)
		load1Msg := runLoadCmd(t, emitted1[0])

		// A structural change starts its own watcher reload right away.
		_, err := db.DB().Exec("UPDATE instances SET title = ? WHERE id = ?", "newer-watcher-load", activeInst.ID)
		require.NoError(t, err)
		w.checkAndNotify()
		requireWatcherSignal(t, w)
		emitted2 := loads.update(t, storageChangedMsg{})
		require.Len(t, emitted2, 1, "storage change while only a non-watcher load is outstanding must start a reload")
		require.True(t, h.storageReloadInFlight)
		require.False(t, h.storageReloadDirty)
		load2Msg := runLoadCmd(t, emitted2[0])

		// The newer watcher load completes first and clears the gate.
		require.Empty(t, loads.update(t, load2Msg))
		require.False(t, h.storageReloadInFlight)
		require.False(t, h.isReloading)
		require.Equal(t, "newer-watcher-load", h.getInstanceByID(activeInst.ID).GetTitleThreadSafe())

		// The older non-watcher load arrives late: it is stale and must not
		// revert the newer state or start another load.
		require.Empty(t, loads.update(t, load1Msg))
		require.False(t, h.storageReloadInFlight)
		require.Equal(t, "newer-watcher-load", h.getInstanceByID(activeInst.ID).GetTitleThreadSafe(), "late older load reverted newer state")
	})
}

func TestIssue3420_ThreeLoadCompletionInterleavingsDrainDirtyEpisode(t *testing.T) {
	finishOrders := [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}}
	for _, order := range finishOrders {
		for outcomeMask := 0; outcomeMask < 8; outcomeMask++ {
			name := fmt.Sprintf("finish_%d%d%d_outcomes_%03b", order[0], order[1], order[2], outcomeMask)
			t.Run(name, func(t *testing.T) {
				h, storage, w, _, activeInst, _ := setupIssue3420Home(t)
				loads := newIssue3420LoadCapture(h)
				baseSeq := h.sessionLoadSequence
				_, err := storage.GetDB().DB().Exec("UPDATE instances SET title = ? WHERE id = ?", "fresh-after-dirty", activeInst.ID)
				require.NoError(t, err)

				// A watcher load, a non-watcher load, then another watcher load.
				h.startWatcherReload()
				h.sessionLoadCmd(nil, false)
				h.startWatcherReload()
				require.Equal(t, baseSeq+3, h.lastStartedLoadSeq)
				require.True(t, h.lastFinishedLoadSeq < h.lastStartedLoadSeq)
				h.storageReloadDirty = true
				cmds := append([]tea.Cmd(nil), loads.cmds...)
				require.Len(t, cmds, 3)
				msgs := make([]loadSessionsMsg, len(cmds))
				for i, cmd := range cmds {
					msgs[i] = runLoadCmd(t, cmd)
					if outcomeMask&(1<<i) != 0 {
						msgs[i].err = errors.New("injected load failure")
						msgs[i].instances = nil
						msgs[i].persistedSnapshot = nil
					}
				}
				// Force stale watcher-ticket outcomes alongside the naturally stale
				// sequence outcomes for the superseded A and B completions.
				_ = w.issueLoad()

				var trailing []tea.Cmd
				for _, i := range order {
					trailing = append(trailing, loads.update(t, msgs[i])...)
				}
				require.Len(t, trailing, 1, "one dirty episode must start exactly one trailing load")
				require.Equal(t, baseSeq+4, h.lastStartedLoadSeq)
				loads.runFullLoadToCompletion(t, trailing[0])
				require.Equal(t, h.lastStartedLoadSeq, h.lastFinishedLoadSeq)
				require.False(t, h.storageReloadInFlight)
				require.False(t, h.storageReloadDirty)
				require.Equal(t, "fresh-after-dirty", h.getInstanceByID(activeInst.ID).GetTitleThreadSafe())
			})
		}
	}
}

// TestIssue3420_HookLagOnlyObservationRefreshesRenderSnapshot verifies that a
// hook_lag-only observation update sets changed and refreshes the TUI's
// sessionRenderSnapshot so SubstateHookLag is immediately visible to the
// renderer (issue #3420 MAJOR2).
func TestIssue3420_HookLagOnlyObservationRefreshesRenderSnapshot(t *testing.T) {
	h, storage, w, _, activeInst, _ := setupIssue3420Home(t)
	db := storage.GetDB()

	// Align persisted and in-memory status to running first so the subsequent
	// hook_lag write is purely a hook_lag-only observation (no status/last_accessed/
	// last_activity_at delta).
	_, err := db.DB().Exec("UPDATE instances SET status = ? WHERE id = ?", string(session.StatusRunning), activeInst.ID)
	require.NoError(t, err)
	w.checkAndNotify()
	requireWatcherSignal(t, w)
	_, _ = h.Update(storageChangedMsg{})
	require.Equal(t, session.StatusRunning, activeInst.GetStatusThreadSafe())

	// Seed a matching hook timestamp without binding a new ClaudeSessionID
	// (binding a new session ID would write a structural change to SQLite).
	hookAt := time.Unix(1700000000, 0)
	activeInst.UpdateHookStatus(&session.HookStatus{
		Status:    "running",
		Event:     "UserPromptSubmit",
		UpdatedAt: hookAt,
	})
	// Settle any last_activity_at flush from UpdateHookStatus so only hook_lag
	// changes in the step under test.
	w.checkAndNotify()
	select {
	case <-w.ReloadChannel():
		_, _ = h.Update(storageChangedMsg{})
	default:
	}

	// Seed the tmux session's cached substate to SubstateIdleAtEmptyPrompt via
	// a fake capture-pane (matching a Claude pane sitting at an empty prompt
	// while the hook still reports running).
	captureDir := t.TempDir()
	captureTmux := "#!/bin/sh\nprintf 'Claude Code\\n\\n❯ \\n'\n"
	require.NoError(t, os.WriteFile(filepath.Join(captureDir, "tmux"), []byte(captureTmux), 0o755))
	t.Setenv("PATH", captureDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	activeInst.GetTmuxSession().Command = "claude"
	require.Equal(t, tmux.SubstateIdleAtEmptyPrompt, activeInst.GetTmuxSession().GetSubstate(),
		"precondition: tmux pane substate must be idle-at-empty-prompt")

	h.refreshSessionRenderSnapshot(h.instances)
	require.Equal(t, session.SubstateNone, activeInst.CachedSubstate(),
		"precondition: running + idle-at-empty-prompt without hook_lag reconciles to SubstateNone")
	require.Equal(t, session.SubstateNone, h.getSessionRenderState(activeInst).substate,
		"precondition: render snapshot substate should start empty")

	// Commit ONLY a hook_lag observation (no status, last_accessed, or last_activity_at change).
	hookLagRaw := json.RawMessage(`{"hook_ts":1700000000,"first_idle_at":1700000005,"last_idle_at":1700000020,"last_sample_at":1700000020,"last_sample_at_ms":1700000020000}`)
	require.NoError(t, db.WriteToolDataExtra(activeInst.ID, "hook_lag", hookLagRaw))

	seqBefore := h.sessionLoadSequence
	w.checkAndNotify()
	requireWatcherSignal(t, w)
	_, _ = h.Update(storageChangedMsg{})

	require.Equal(t, seqBefore, h.sessionLoadSequence, "hook_lag-only observation must not trigger a full reload")
	require.Equal(t, session.SubstateHookLag, activeInst.CachedSubstate(), "in-memory instance must adopt persisted hook_lag")
	require.Equal(t, session.SubstateHookLag, h.getSessionRenderState(activeInst).substate,
		"hook_lag-only observation must refresh sessionRenderSnapshot so UI is not stale")
}

// TestIssue3420_UnknownPersistedStatusFallsBackToFullReload verifies that an
// unrecognized persisted row.Status is rejected by the in-place fast path
// BEFORE mutating any sibling row, and falls back to a full reload instead of
// injecting an invalid status directly into in-memory state (issue #3420 MINOR).
func TestIssue3420_UnknownPersistedStatusFallsBackToFullReload(t *testing.T) {
	h, storage, w, errInst, activeInst, _ := setupIssue3420Home(t)
	loads := newIssue3420LoadCapture(h)
	db := storage.GetDB()

	origErrStatus := errInst.GetStatusThreadSafe()
	_, err := db.DB().Exec("UPDATE instances SET status = ? WHERE id = ?", string(session.StatusIdle), errInst.ID)
	require.NoError(t, err)
	_, err = db.DB().Exec("UPDATE instances SET status = ? WHERE id = ?", "bogus_unknown_status", activeInst.ID)
	require.NoError(t, err)

	seqBefore := h.sessionLoadSequence
	w.checkAndNotify()
	requireWatcherSignal(t, w)
	emitted := loads.update(t, storageChangedMsg{})

	require.Greater(t, h.sessionLoadSequence, seqBefore,
		"unknown persisted status must be rejected by in-place path and fall back to full reload")
	require.Len(t, emitted, 1)
	// Before the full reload completes, errInst must not have been partially mutated in place.
	require.Equal(t, origErrStatus, errInst.GetStatusThreadSafe(),
		"validation must reject unknown status before mutating any sibling instance")
	loads.runFullLoadToCompletion(t, emitted[0])
}

// TestIssue3420_InPlaceStatusReconciliation verifies that valid in-place status
// updates reconcile acknowledgment and render snapshot consistently with the
// full load path (issue #3420 MINOR).
func TestIssue3420_InPlaceStatusReconciliation(t *testing.T) {
	h, storage, w, _, activeInst, _ := setupIssue3420Home(t)
	db := storage.GetDB()

	// Transition waiting -> idle: tmux session should be acknowledged.
	_, err := db.DB().Exec("UPDATE instances SET status = ? WHERE id = ?", string(session.StatusIdle), activeInst.ID)
	require.NoError(t, err)
	seqBefore := h.sessionLoadSequence
	w.checkAndNotify()
	requireWatcherSignal(t, w)
	_, _ = h.Update(storageChangedMsg{})
	require.Equal(t, seqBefore, h.sessionLoadSequence)
	require.Equal(t, session.StatusIdle, activeInst.GetStatusThreadSafe())
	require.True(t, activeInst.GetTmuxSession().IsAcknowledged(), "in-place transition to idle must acknowledge tmux session")
	require.Equal(t, session.StatusIdle, h.getSessionRenderState(activeInst).status)

	// Transition idle -> running: running is authoritative and must clear acknowledgment.
	_, err = db.DB().Exec("UPDATE instances SET status = ? WHERE id = ?", string(session.StatusRunning), activeInst.ID)
	require.NoError(t, err)
	w.checkAndNotify()
	requireWatcherSignal(t, w)
	_, _ = h.Update(storageChangedMsg{})
	require.Equal(t, seqBefore, h.sessionLoadSequence)
	require.Equal(t, session.StatusRunning, activeInst.GetStatusThreadSafe())
	require.False(t, activeInst.GetTmuxSession().IsAcknowledged(), "in-place transition to running must clear acknowledgment")
	require.Equal(t, session.StatusRunning, h.getSessionRenderState(activeInst).status)

	// Unchanged status = idle, but tmux session drifted to unacknowledged:
	// an observation-only write must still reconcile acknowledgment to true.
	_, err = db.DB().Exec("UPDATE instances SET status = ? WHERE id = ?", string(session.StatusIdle), activeInst.ID)
	require.NoError(t, err)
	w.checkAndNotify()
	requireWatcherSignal(t, w)
	_, _ = h.Update(storageChangedMsg{})
	require.Equal(t, session.StatusIdle, activeInst.GetStatusThreadSafe())
	require.True(t, activeInst.GetTmuxSession().IsAcknowledged())

	// Simulate acknowledgment drift while status stays idle.
	activeInst.GetTmuxSession().ResetAcknowledged()
	require.False(t, activeInst.GetTmuxSession().IsAcknowledged(), "precondition: drifted to unacknowledged")

	// Commit an observation-only change with status still idle.
	obsAccessed := time.Now().Add(time.Minute).Truncate(time.Second)
	_, err = db.DB().Exec("UPDATE instances SET last_accessed = ? WHERE id = ?", obsAccessed.Unix(), activeInst.ID)
	require.NoError(t, err)
	w.checkAndNotify()
	requireWatcherSignal(t, w)
	_, _ = h.Update(storageChangedMsg{})
	require.Equal(t, seqBefore, h.sessionLoadSequence, "unchanged-status observation must stay on in-place path")
	require.True(t, activeInst.GetTmuxSession().IsAcknowledged(),
		"unchanged StatusIdle observation must still reconcile tmux acknowledgment")

	// Unchanged status = running, but tmux session drifted to acknowledged:
	// an observation-only write must still clear acknowledgment.
	_, err = db.DB().Exec("UPDATE instances SET status = ? WHERE id = ?", string(session.StatusRunning), activeInst.ID)
	require.NoError(t, err)
	w.checkAndNotify()
	requireWatcherSignal(t, w)
	_, _ = h.Update(storageChangedMsg{})
	require.Equal(t, session.StatusRunning, activeInst.GetStatusThreadSafe())
	require.False(t, activeInst.GetTmuxSession().IsAcknowledged())

	activeInst.GetTmuxSession().Acknowledge()
	require.True(t, activeInst.GetTmuxSession().IsAcknowledged(), "precondition: drifted to acknowledged")

	obsAccessed2 := obsAccessed.Add(time.Minute)
	_, err = db.DB().Exec("UPDATE instances SET last_accessed = ? WHERE id = ?", obsAccessed2.Unix(), activeInst.ID)
	require.NoError(t, err)
	w.checkAndNotify()
	requireWatcherSignal(t, w)
	_, _ = h.Update(storageChangedMsg{})
	require.Equal(t, seqBefore, h.sessionLoadSequence)
	require.False(t, activeInst.GetTmuxSession().IsAcknowledged(),
		"unchanged StatusRunning observation must still clear tmux acknowledgment")
}

// runIssue3420RandomConvergenceSequence drives a random interleaved sequence of
// observation writes, unchanged-status acknowledgment drift observations,
// structural writes, session additions/deletions, watcher polls, superseding
// non-watcher loads, in-order and out-of-order loads, stale-ticket loads, and
// failed loads, then drains and asserts that:
//  1. storageReloadInFlight, storageReloadDirty, and isReloading all clear;
//  2. the watcher settles with no lingering signal;
//  3. final in-memory state (including tmux acknowledgment and render snapshot)
//     matches a fresh full load from SQLite;
//  4. a subsequent structural write still reloads cleanly (gate is not stuck).
func runIssue3420RandomConvergenceSequence(t *testing.T, seed int64, ops []byte) {
	t.Helper()
	h, storage, w, _, _, _ := setupIssue3420Home(t)
	loads := newIssue3420LoadCapture(h)
	db := storage.GetDB()
	rng := rand.New(rand.NewSource(seed))

	validStatuses := []session.Status{
		session.StatusRunning,
		session.StatusWaiting,
		session.StatusIdle,
		session.StatusError,
		session.StatusStopped,
	}

	type inflightLoad struct {
		cmd tea.Cmd
		msg *loadSessionsMsg
	}
	var pendingLoads []inflightLoad
	enqueueEmitted := func(emitted []tea.Cmd) {
		for _, c := range emitted {
			// Half the time capture DB read now (simulating an in-flight read
			// before later writes); half defer DB read until delivery.
			if rng.Intn(2) == 0 {
				m := runLoadCmd(t, c)
				pendingLoads = append(pendingLoads, inflightLoad{msg: &m})
			} else {
				pendingLoads = append(pendingLoads, inflightLoad{cmd: c})
			}
		}
	}
	materialize := func(item inflightLoad) loadSessionsMsg {
		if item.msg != nil {
			return *item.msg
		}
		return runLoadCmd(t, item.cmd)
	}
	knownIDs := func() []string {
		rows, err := db.LoadInstances()
		require.NoError(t, err)
		ids := make([]string, 0, len(rows))
		for _, r := range rows {
			ids = append(ids, r.ID)
		}
		return ids
	}

	nextBaseTime := time.Now().Truncate(time.Second)
	nextHookTS := int64(1700001000)
	nextAddedIdx := 0

	pickID := func() string {
		ids := knownIDs()
		if len(ids) == 0 {
			return ""
		}
		return ids[rng.Intn(len(ids))]
	}

	for step, opByte := range ops {
		op := int(opByte) % 14
		switch op {
		case 0: // Observation write: last_activity_at
			if id := pickID(); id != "" {
				nextBaseTime = nextBaseTime.Add(time.Second)
				require.NoError(t, db.WriteLastActivityAt(id, nextBaseTime))
			}
		case 1: // Observation write: valid status + last_accessed
			if id := pickID(); id != "" {
				nextBaseTime = nextBaseTime.Add(time.Second)
				st := validStatuses[rng.Intn(len(validStatuses))]
				_, err := db.DB().Exec("UPDATE instances SET status = ?, last_accessed = ? WHERE id = ?",
					string(st), nextBaseTime.Unix(), id)
				require.NoError(t, err)
			}
		case 2: // Observation write: hook_lag
			if id := pickID(); id != "" {
				nextHookTS += 10
				raw := json.RawMessage(fmt.Sprintf(
					`{"hook_ts":%d,"first_idle_at":%d,"last_idle_at":%d,"last_sample_at":%d,"last_sample_at_ms":%d}`,
					nextHookTS, nextHookTS+2, nextHookTS+5, nextHookTS+5, (nextHookTS+5)*1000))
				require.NoError(t, db.WriteToolDataExtra(id, "hook_lag", raw))
			}
		case 3: // Structural write: title / account / order
			if id := pickID(); id != "" {
				_, err := db.DB().Exec("UPDATE instances SET title = ?, account = ?, sort_order = ? WHERE id = ?",
					fmt.Sprintf("title-%d-%d", seed, step),
					fmt.Sprintf("acct-%d", step%3),
					step%7, id)
				require.NoError(t, err)
			}
		case 4: // Structural write: native tool_data binding
			if id := pickID(); id != "" {
				raw := json.RawMessage(fmt.Sprintf(`"claude-sid-%d-%d"`, seed, step))
				require.NoError(t, db.WriteToolDataExtra(id, "claude_session_id", raw))
			}
		case 5: // Structural write: add instance (bounded to keep test fast)
			if len(knownIDs()) < 5 {
				nextAddedIdx++
				newID := fmt.Sprintf("prop-%d-%d", seed, nextAddedIdx)
				require.NoError(t, db.SaveInstance(&statedb.InstanceRow{
					ID:          newID,
					Title:       "added-" + newID,
					ProjectPath: t.TempDir(),
					GroupPath:   session.DefaultGroupPath,
					Order:       nextAddedIdx,
					Tool:        "claude",
					Command:     "claude",
					Status:      string(validStatuses[rng.Intn(len(validStatuses))]),
					CreatedAt:   time.Now().Add(-time.Minute).Truncate(time.Second),
					ToolData:    json.RawMessage(`{}`),
				}))
			}
		case 6: // Structural write: delete instance (keep at least 1)
			ids := knownIDs()
			if len(ids) > 1 {
				require.NoError(t, db.DeleteInstance(ids[rng.Intn(len(ids))]))
			}
		case 7: // Watcher poll + deliver storageChangedMsg
			w.checkAndNotify()
			select {
			case <-w.ReloadChannel():
				enqueueEmitted(loads.update(t, storageChangedMsg{}))
			default:
			}
		case 8: // Deliver a pending load (in-order or out-of-order)
			if len(pendingLoads) > 0 {
				idx := rng.Intn(len(pendingLoads))
				item := pendingLoads[idx]
				pendingLoads = append(pendingLoads[:idx], pendingLoads[idx+1:]...)
				loadMsg := materialize(item)
				enqueueEmitted(loads.update(t, loadMsg))
			}
		case 9: // Inject stale watcher ticket before delivering a pending load
			if len(pendingLoads) > 0 {
				idx := rng.Intn(len(pendingLoads))
				item := pendingLoads[idx]
				pendingLoads = append(pendingLoads[:idx], pendingLoads[idx+1:]...)
				loadMsg := materialize(item)
				_ = w.issueLoad() // Makes loadMsg's watcherTicket stale.
				enqueueEmitted(loads.update(t, loadMsg))
			}
		case 10: // Inject a failed load completion for a pending load
			if len(pendingLoads) > 0 {
				idx := rng.Intn(len(pendingLoads))
				item := pendingLoads[idx]
				pendingLoads = append(pendingLoads[:idx], pendingLoads[idx+1:]...)
				loadMsg := materialize(item)
				loadMsg.err = errors.New("injected transient load failure")
				loadMsg.instances = nil
				loadMsg.persistedSnapshot = nil
				enqueueEmitted(loads.update(t, loadMsg))
			}
		case 11: // Superseded load: start a non-watcher load (importReloadMsg or ctrl+r)
			if step%2 == 0 {
				enqueueEmitted(loads.update(t, importReloadMsg{}))
			} else {
				enqueueEmitted(loads.update(t, tea.KeyMsg{Type: tea.KeyCtrlR}))
			}
		case 12: // Unchanged-status observation with drifted tmux acknowledgment
			if len(h.instances) > 0 {
				inst := h.instances[rng.Intn(len(h.instances))]
				if ts := inst.GetTmuxSession(); ts != nil {
					switch inst.GetStatusThreadSafe() {
					case session.StatusIdle:
						ts.ResetAcknowledged()
					case session.StatusRunning, session.StatusStarting, session.StatusWaiting:
						ts.Acknowledge()
					}
				}
				// Write an observation-only last_accessed bump WITHOUT changing
				// persisted status so the watcher takes the unchanged-status path.
				nextBaseTime = nextBaseTime.Add(time.Second)
				_, err := db.DB().Exec("UPDATE instances SET last_accessed = ? WHERE id = ?",
					nextBaseTime.Unix(), inst.ID)
				require.NoError(t, err)
			}
		case 13: // The user looks at a waiting session (attach / notification switch)
			for _, inst := range h.instances {
				if inst.GetStatusThreadSafe() == session.StatusWaiting && inst.GetTmuxSession() != nil {
					inst.AcknowledgeVisit()
					require.NoError(t, db.SetAcknowledged(inst.ID, true))
					break
				}
			}
		}
	}

	// Convergence phase 1: drain all queued in-flight loads.
	for drain := 0; len(pendingLoads) > 0; drain++ {
		require.Less(t, drain, 64, "drain loop did not terminate (possible reload livelock)")
		item := pendingLoads[0]
		pendingLoads = pendingLoads[1:]
		loadMsg := materialize(item)
		enqueueEmitted(loads.update(t, loadMsg))
	}

	// Convergence phase 2: settle watcher until quiescent.
	for settle := 0; settle < 16; settle++ {
		w.checkAndNotify()
		select {
		case <-w.ReloadChannel():
			emitted := loads.update(t, storageChangedMsg{})
			if len(emitted) > 0 {
				require.Len(t, emitted, 1)
				h.err = nil
				loads.runFullLoadToCompletion(t, emitted[0])
			}
		default:
			goto converged
		}
	}
	t.Fatal("watcher did not settle within 16 convergence ticks")

converged:
	// Invariant 1: reload gate and loading indicators are completely clear.
	require.False(t, h.storageReloadInFlight, "storageReloadInFlight must clear after convergence")
	require.Equal(t, h.lastStartedLoadSeq, h.lastFinishedLoadSeq, "every started full load must have a delivered completion")
	require.False(t, h.storageReloadDirty, "storageReloadDirty must clear after convergence")
	require.False(t, h.isReloading, "isReloading must clear after convergence")

	// Invariant 2: watcher is completely quiet.
	w.checkAndNotify()
	requireNoWatcherSignal(t, w)

	// Invariant 3: final in-memory state matches a fresh full load from SQLite.
	freshInstances, _, _, err := storage.LoadWithGroupsSnapshot()
	require.NoError(t, err)
	require.Len(t, h.instances, len(freshInstances), "instance count must match fresh full load")
	freshByID := make(map[string]*session.Instance, len(freshInstances))
	for _, fi := range freshInstances {
		freshByID[fi.ID] = fi
	}
	for _, got := range h.instances {
		want, ok := freshByID[got.ID]
		require.True(t, ok, "in-memory instance %s missing from fresh full load", got.ID)
		require.Equal(t, want.Title, got.GetTitleThreadSafe(), "Title mismatch on %s", got.ID)
		require.Equal(t, want.Account, got.GetAccountThreadSafe(), "Account mismatch on %s", got.ID)
		require.Equal(t, want.GroupPath, got.GroupPath, "GroupPath mismatch on %s", got.ID)
		require.Equal(t, want.Order, got.Order, "Order mismatch on %s", got.ID)
		require.Equal(t, want.Status, got.GetStatusThreadSafe(), "Status mismatch on %s", got.ID)
		require.Equal(t, want.ClaudeSessionID, got.ClaudeSessionID, "ClaudeSessionID mismatch on %s", got.ID)
		require.Equal(t, want.LastAccessedAt.Unix(), got.GetLastAccessedAtThreadSafe().Unix(), "LastAccessedAt mismatch on %s", got.ID)
		require.Equal(t, want.LastActivityAt().Unix(), got.LastActivityAt().Unix(), "LastActivityAt mismatch on %s", got.ID)
		// Tmux acknowledgment parity for all statuses reconciled by ApplyObservedStatus.
		if want.GetTmuxSession() != nil && got.GetTmuxSession() != nil {
			switch want.Status {
			case session.StatusIdle, session.StatusRunning, session.StatusStarting, session.StatusWaiting:
				require.Equal(t, want.GetTmuxSession().IsAcknowledged(), got.GetTmuxSession().IsAcknowledged(),
					"tmux acknowledgment mismatch on %s (status=%s)", got.ID, want.Status)
			}
		}
		// Render snapshot parity: UI render state must not lag behind in-memory status/title.
		rs := h.getSessionRenderState(got)
		require.Equal(t, want.Status, rs.status, "render snapshot status mismatch on %s", got.ID)
		require.Equal(t, want.Title, rs.title, "render snapshot title mismatch on %s", got.ID)
	}

	// Invariant 4: gate is not stuck — one final structural write still reloads cleanly.
	if id := pickID(); id != "" {
		finalTitle := fmt.Sprintf("post-converge-%d", seed)
		_, err := db.DB().Exec("UPDATE instances SET title = ? WHERE id = ?", finalTitle, id)
		require.NoError(t, err)
		w.checkAndNotify()
		requireWatcherSignal(t, w)
		seqBefore := h.sessionLoadSequence
		emitted := loads.update(t, storageChangedMsg{})
		require.Greater(t, h.sessionLoadSequence, seqBefore, "post-convergence structural write must still trigger reload")
		require.Len(t, emitted, 1)
		h.err = nil
		loads.runFullLoadToCompletion(t, emitted[0])
		require.Equal(t, finalTitle, h.getInstanceByID(id).GetTitleThreadSafe())
	}
}

// TestIssue3420_PropertyRandomSequenceAlwaysConverges exercises 20 randomized
// 40-step sequences of interleaved observation writes, unchanged-status
// acknowledgment drift, structural writes, superseding non-watcher loads,
// stale-ticket loads, out-of-order loads, and failed loads (issue #3420 STRETCH).
func TestIssue3420_PropertyRandomSequenceAlwaysConverges(t *testing.T) {
	for seed := int64(1); seed <= 20; seed++ {
		seed := seed
		t.Run(fmt.Sprintf("seed_%02d", seed), func(t *testing.T) {
			r := rand.New(rand.NewSource(seed * 7919))
			ops := make([]byte, 40)
			for i := range ops {
				ops[i] = byte(r.Intn(256))
			}
			runIssue3420RandomConvergenceSequence(t, seed, ops)
		})
	}
}

// FuzzIssue3420_RandomSequenceAlwaysConverges provides a Go fuzz target over
// arbitrary operation sequences for the #3420 convergence state machine.
func FuzzIssue3420_RandomSequenceAlwaysConverges(f *testing.F) {
	f.Add(int64(1), []byte{0, 7, 3, 7, 9, 1, 7, 8, 10, 7, 8})
	f.Add(int64(2), []byte{3, 7, 5, 7, 10, 6, 7, 9, 2, 7, 8})
	f.Add(int64(3), []byte{1, 2, 0, 7, 4, 7, 9, 3, 7, 8, 8})
	f.Add(int64(4), []byte{3, 7, 11, 3, 7, 8, 9, 12, 7, 11, 8, 8})
	f.Add(int64(5), []byte{7, 13, 1, 7, 12, 7, 13, 0, 7, 8})
	f.Fuzz(func(t *testing.T, seed int64, ops []byte) {
		if len(ops) > 64 {
			ops = ops[:64]
		}
		runIssue3420RandomConvergenceSequence(t, seed, ops)
	})
}

// TestIssue3420_ObservationKeepsAcknowledgedWaitingSession covers F2 of the
// #3425 review: the user looks at a waiting session (attach or notification
// switch: AcknowledgeVisit plus the persisted acknowledged column). Before the
// TUI persists idle, an unrelated observation-only write (here last_accessed)
// runs the in-place path. The persisted row is still waiting, but its seen
// mark is set, so the session must stay acknowledged, exactly as a full load
// rebuilds it.
func TestIssue3420_ObservationKeepsAcknowledgedWaitingSession(t *testing.T) {
	h, storage, w, _, activeInst, _ := setupIssue3420Home(t)
	db := storage.GetDB()
	require.Equal(t, session.StatusWaiting, activeInst.GetStatusThreadSafe())
	require.NotNil(t, activeInst.GetTmuxSession())

	// The user acknowledges the waiting session (home.go attach path).
	activeInst.AcknowledgeVisit()
	require.NoError(t, db.SetAcknowledged(activeInst.ID, true))
	require.True(t, activeInst.GetTmuxSession().IsAcknowledged(), "precondition: acknowledged")
	// The ack write is not a registry change: no reload is pending.
	w.checkAndNotify()
	requireNoWatcherSignal(t, w)

	// An observation-only write lands while the row is still waiting.
	seqBefore := h.sessionLoadSequence
	_, err := db.DB().Exec("UPDATE instances SET last_accessed = ? WHERE id = ?", time.Now().Add(time.Minute).Unix(), activeInst.ID)
	require.NoError(t, err)
	w.checkAndNotify()
	requireWatcherSignal(t, w)
	_, _ = h.Update(storageChangedMsg{})
	require.Equal(t, seqBefore, h.sessionLoadSequence, "observation-only write must stay on the in-place path")
	require.True(t, activeInst.GetTmuxSession().IsAcknowledged(),
		"in-place waiting observation reset the user's acknowledgment (full load keeps it)")

	// Parity: a fresh full load from the same rows also keeps it acknowledged.
	_, _ = h.Update(h.sessionLoadCmd(nil, false)())
	reloaded := h.getInstanceByID(activeInst.ID)
	require.NotNil(t, reloaded)
	require.True(t, reloaded.GetTmuxSession().IsAcknowledged(), "full load must keep the acknowledged waiting session seen")
}
