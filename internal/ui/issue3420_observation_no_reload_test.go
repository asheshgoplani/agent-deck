package ui

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// isReloadListenerCmd identifies listenForReloads without invoking it
// (invoking it when ReloadChannel is empty would block indefinitely).
func isReloadListenerCmd(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}
	fn := runtime.FuncForPC(reflect.ValueOf(cmd).Pointer())
	return fn != nil && strings.Contains(fn.Name(), "listenForReloads")
}

// extractFullLoadMsg unpacks a tea.Cmd (single or nested tea.BatchMsg), skips
// blocking reload listeners, executes non-listener commands, and verifies that
// a loadSessionsMsg is actually produced (issue #3420 MINOR).
func extractFullLoadMsg(t *testing.T, cmd tea.Cmd) (loadSessionsMsg, bool) {
	t.Helper()
	if cmd == nil || isReloadListenerCmd(cmd) {
		return loadSessionsMsg{}, false
	}
	msg := cmd()
	if loadMsg, ok := msg.(loadSessionsMsg); ok {
		return loadMsg, true
	}
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, sub := range batch {
			if loadMsg, found := extractFullLoadMsg(t, sub); found {
				return loadMsg, true
			}
		}
	}
	return loadSessionsMsg{}, false
}

// extractFullLoadCmd verifies that cmd yields a loadSessionsMsg (via
// extractFullLoadMsg) and returns a tea.Cmd delivering that verified message,
// or nil if cmd does not produce a loadSessionsMsg.
func extractFullLoadCmd(t *testing.T, cmd tea.Cmd) tea.Cmd {
	t.Helper()
	loadMsg, ok := extractFullLoadMsg(t, cmd)
	if !ok {
		return nil
	}
	return func() tea.Msg { return loadMsg }
}

// runFullLoadToCompletion extracts and verifies a loadSessionsMsg from cmd,
// asserts it succeeded without error, delivers it to h.Update (draining any
// trailing reload), and asserts that h's reload gate and indicators cleared
// cleanly before callers inspect post-reload state (issue #3420 MINOR).
func runFullLoadToCompletion(t *testing.T, h *Home, cmd tea.Cmd) {
	t.Helper()
	loadMsg, ok := extractFullLoadMsg(t, cmd)
	require.True(t, ok, "expected command to yield loadSessionsMsg")
	require.NoError(t, loadMsg.err, "loadSessionsMsg must complete without error")

	for step := 0; step < 8; step++ {
		_, followCmd := h.Update(loadMsg)
		require.Nil(t, h.err, "Home.Update(loadSessionsMsg) must not record an error")
		nextMsg, hasTrailing := extractFullLoadMsg(t, followCmd)
		if !hasTrailing {
			break
		}
		require.NoError(t, nextMsg.err, "trailing loadSessionsMsg must complete without error")
		loadMsg = nextMsg
	}
	require.False(t, h.storageReloadInFlight, "storageReloadInFlight must clear when reload completes")
	require.False(t, h.storageReloadDirty, "storageReloadDirty must clear when reload completes")
	require.False(t, h.isReloading, "isReloading must clear when reload completes")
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

func countFakeTmuxCalls(t *testing.T, callsPath string) int {
	t.Helper()
	raw, err := os.ReadFile(callsPath)
	if os.IsNotExist(err) {
		return 0
	}
	require.NoError(t, err)
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return 0
	}
	return len(strings.Split(trimmed, "\n"))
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
	require.Equal(t, 0, countFakeTmuxCalls(t, callsPath), "control: warm error throttle should skip probes")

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
	require.Equal(t, 0, countFakeTmuxCalls(t, callsPath), "warm error throttle was reset by observation-only write")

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
			// Warm errInst's error throttle before the structural reload.
			require.NoError(t, errInst.UpdateStatus())
			require.NoError(t, os.WriteFile(callsPath, nil, 0o600))

			seqBefore := h.sessionLoadSequence
			tc.mutate(t, storage.GetDB(), errInst, activeInst)

			w.checkAndNotify()
			requireWatcherSignal(t, w)
			_, cmd := h.Update(storageChangedMsg{})
			require.Greater(t, h.sessionLoadSequence, seqBefore, "structural change %s must trigger full reload", tc.name)

			runFullLoadToCompletion(t, h, cmd)

			tc.verify(t, h, errInst, activeInst)

			// Across a structural reload where errInst's own identity/spawn did NOT
			// change, its warm error throttle must carry over.
			reloadedErr := h.getInstanceByID(errInst.ID)
			require.NotNil(t, reloadedErr)
			require.NoError(t, reloadedErr.UpdateStatus())
			require.Equal(t, 0, countFakeTmuxCalls(t, callsPath), "unchanged error instance should retain warm throttle across unrelated structural reload")
		})
	}

	t.Run("spawn_change_invalidates_probe_throttle", func(t *testing.T) {
		h, storage, w, errInst, _, callsPath := setupIssue3420Home(t)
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
		_, cmd := h.Update(storageChangedMsg{})
		require.Greater(t, h.sessionLoadSequence, seqBefore, "spawn change must trigger full reload")
		runFullLoadToCompletion(t, h, cmd)

		reloadedErr := h.getInstanceByID(errInst.ID)
		require.NotNil(t, reloadedErr)
		// Because errInst had a genuine spawn change, old probe throttle must NOT
		// carry over: UpdateStatus must probe tmux again.
		require.NoError(t, reloadedErr.UpdateStatus())
		require.Greater(t, countFakeTmuxCalls(t, callsPath), 0, "genuine spawn change must invalidate carried probe throttle")
	})
}

// TestIssue3420_CoalescesInvalidationsDuringInFlightLoad verifies that while a
// full reload is in flight, N further storageChangedMsg invalidations enqueue
// zero concurrent loads and coalesce into exactly ONE trailing load after the
// in-flight load completes, propagating changes committed during the load.
func TestIssue3420_CoalescesInvalidationsDuringInFlightLoad(t *testing.T) {
	h, storage, w, _, activeInst, _ := setupIssue3420Home(t)
	db := storage.GetDB()

	// Structural change #1 starts Load #1.
	_, err := db.DB().Exec("UPDATE instances SET title = ? WHERE id = ?", "rev-1", activeInst.ID)
	require.NoError(t, err)
	w.checkAndNotify()
	requireWatcherSignal(t, w)

	seq0 := h.sessionLoadSequence
	_, batch1 := h.Update(storageChangedMsg{})
	require.Equal(t, seq0+1, h.sessionLoadSequence, "first structural change should launch Load #1")
	// Execute Load #1's DB read BEFORE change #2 lands (simulating an in-flight
	// load held behind a barrier before delivering loadSessionsMsg to Home).
	load1Msg, ok := extractFullLoadMsg(t, batch1)
	require.True(t, ok, "Load #1 batch must yield loadSessionsMsg")
	require.NoError(t, load1Msg.err)

	// While Load #1 is still in flight, commit structural change #2 and fire N=6
	// invalidations into Home.Update.
	_, err = db.DB().Exec("UPDATE instances SET title = ? WHERE id = ?", "rev-2-during-load", activeInst.ID)
	require.NoError(t, err)
	w.checkAndNotify()
	requireWatcherSignal(t, w)

	const nInvalidations = 6
	for i := 0; i < nInvalidations; i++ {
		_, _ = h.Update(storageChangedMsg{})
		require.Equal(t, seq0+1, h.sessionLoadSequence,
			"invalidation %d during in-flight load must NOT spawn another concurrent load", i+1)
	}

	// Now Load #1 completes and delivers its loadSessionsMsg.
	// Home must apply Load #1 AND return exactly ONE trailing load command.
	_, afterLoad1Cmd := h.Update(load1Msg)
	require.Equal(t, seq0+2, h.sessionLoadSequence, "completing Load #1 with dirty flag must schedule exactly ONE trailing load")
	require.NotNil(t, afterLoad1Cmd, "expected trailing load command after Load #1")

	// Extract and execute the single trailing load (Load #2).
	load2Msg, ok := extractFullLoadMsg(t, afterLoad1Cmd)
	require.True(t, ok, "trailing command must yield loadSessionsMsg")
	require.NoError(t, load2Msg.err)

	_, afterLoad2Cmd := h.Update(load2Msg)
	require.Equal(t, seq0+2, h.sessionLoadSequence, "must NOT schedule a third load after trailing load settles")
	_, hasThird := extractFullLoadMsg(t, afterLoad2Cmd)
	require.False(t, hasThird, "no extra trailing load should be emitted once settled")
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
// when an in-flight watcher-driven load completes with a stale watcher ticket
// (or error), storageReloadInFlight is always cleared and any coalesced
// storageReloadDirty invalidation launches its trailing reload rather than
// leaving the gate permanently stuck (issue #3420 MAJOR1).
func TestIssue3420_StaleAndFailedLoadClearsGateAndRunsTrailingReload(t *testing.T) {
	t.Run("stale_watcher_ticket_with_dirty_runs_trailing_reload", func(t *testing.T) {
		h, storage, w, _, activeInst, _ := setupIssue3420Home(t)
		db := storage.GetDB()

		_, err := db.DB().Exec("UPDATE instances SET title = ? WHERE id = ?", "before-stale", activeInst.ID)
		require.NoError(t, err)
		w.checkAndNotify()
		requireWatcherSignal(t, w)

		seq0 := h.sessionLoadSequence
		_, batch1 := h.Update(storageChangedMsg{})
		require.True(t, h.storageReloadInFlight, "in-flight gate must be armed")
		require.Equal(t, seq0+1, h.sessionLoadSequence)
		load1Cmd := extractFullLoadCmd(t, batch1)
		require.NotNil(t, load1Cmd)
		load1Msg := load1Cmd()

		// Advance the watcher's sequence so load1Msg's watcherTicket is now stale.
		_ = w.issueLoad()

		// Commit a newer structural change and deliver a storageChangedMsg while
		// load1 is in flight (marks storageReloadDirty = true).
		_, err = db.DB().Exec("UPDATE instances SET title = ? WHERE id = ?", "after-stale-recovery", activeInst.ID)
		require.NoError(t, err)
		_, _ = h.Update(storageChangedMsg{})
		require.True(t, h.storageReloadDirty, "invalidation during in-flight load must set dirty flag")

		// Deliver the stale load1Msg. Gate must clear and launch trailing reload!
		_, trailingCmd := h.Update(load1Msg)
		require.NotNil(t, trailingCmd, "stale load with dirty flag must launch trailing reload instead of sticking gate")
		require.Equal(t, seq0+2, h.sessionLoadSequence, "trailing reload must advance sessionLoadSequence")

		trailingMsg := trailingCmd()
		load2, ok := trailingMsg.(loadSessionsMsg)
		require.True(t, ok, "trailing command must yield loadSessionsMsg, got %T", trailingMsg)
		require.NoError(t, load2.err)
		_, _ = h.Update(load2)

		require.False(t, h.storageReloadInFlight, "gate must be clear after trailing reload completes")
		require.False(t, h.storageReloadDirty, "dirty flag must be clear after trailing reload completes")
		require.False(t, h.isReloading, "isReloading must be clear after trailing reload completes")
		require.Equal(t, "after-stale-recovery", h.getInstanceByID(activeInst.ID).GetTitleThreadSafe())
	})

	t.Run("stale_watcher_ticket_without_dirty_clears_gate_for_next_change", func(t *testing.T) {
		h, storage, w, _, activeInst, _ := setupIssue3420Home(t)
		db := storage.GetDB()

		_, err := db.DB().Exec("UPDATE instances SET title = ? WHERE id = ?", "stale-no-dirty", activeInst.ID)
		require.NoError(t, err)
		w.checkAndNotify()
		requireWatcherSignal(t, w)

		seq0 := h.sessionLoadSequence
		_, batch1 := h.Update(storageChangedMsg{})
		load1Cmd := extractFullLoadCmd(t, batch1)
		require.NotNil(t, load1Cmd)
		load1Msg := load1Cmd()

		// Make load1's ticket stale without setting dirty.
		_ = w.issueLoad()
		_, _ = h.Update(load1Msg)

		require.False(t, h.storageReloadInFlight, "stale load must clear storageReloadInFlight so future reloads are not ignored")
		require.False(t, h.isReloading, "stale load must clear isReloading")

		// A subsequent storage change must NOT be ignored!
		_, err = db.DB().Exec("UPDATE instances SET title = ? WHERE id = ?", "next-after-stale", activeInst.ID)
		require.NoError(t, err)
		w.checkAndNotify()
		requireWatcherSignal(t, w)
		_, batch2 := h.Update(storageChangedMsg{})
		require.Greater(t, h.sessionLoadSequence, seq0+1, "subsequent change after stale load must launch a reload")
		runFullLoadToCompletion(t, h, batch2)
		require.Equal(t, "next-after-stale", h.getInstanceByID(activeInst.ID).GetTitleThreadSafe())
	})

	t.Run("failed_load_clears_gate_and_runs_trailing_reload", func(t *testing.T) {
		h, storage, w, _, activeInst, _ := setupIssue3420Home(t)
		db := storage.GetDB()

		_, err := db.DB().Exec("UPDATE instances SET title = ? WHERE id = ?", "before-err", activeInst.ID)
		require.NoError(t, err)
		w.checkAndNotify()
		requireWatcherSignal(t, w)

		seq0 := h.sessionLoadSequence
		_, batch1 := h.Update(storageChangedMsg{})
		require.True(t, h.storageReloadInFlight)
		load1Msg, ok := extractFullLoadMsg(t, batch1)
		require.True(t, ok)

		// Commit a newer change and mark dirty while Load #1 is in flight.
		_, err = db.DB().Exec("UPDATE instances SET title = ? WHERE id = ?", "recovered-after-err", activeInst.ID)
		require.NoError(t, err)
		_, _ = h.Update(storageChangedMsg{})
		require.True(t, h.storageReloadDirty)

		// Deliver a failed loadSessionsMsg for Load #1.
		failedMsg := load1Msg
		failedMsg.err = errors.New("injected sqlite busy error")
		failedMsg.instances = nil
		failedMsg.persistedSnapshot = nil
		_, trailingCmd := h.Update(failedMsg)
		require.Equal(t, seq0+2, h.sessionLoadSequence, "failed load with dirty flag must launch trailing reload")
		h.err = nil
		runFullLoadToCompletion(t, h, trailingCmd)
		require.Equal(t, "recovered-after-err", h.getInstanceByID(activeInst.ID).GetTitleThreadSafe())
	})

	t.Run("replaced_watcher_stale_load_clears_gate", func(t *testing.T) {
		h, storage, w1, _, activeInst, _ := setupIssue3420Home(t)
		db := storage.GetDB()

		_, err := db.DB().Exec("UPDATE instances SET title = ? WHERE id = ?", "before-swap", activeInst.ID)
		require.NoError(t, err)
		w1.checkAndNotify()
		requireWatcherSignal(t, w1)

		_, batch1 := h.Update(storageChangedMsg{})
		require.True(t, h.storageReloadInFlight)
		load1Msg, ok := extractFullLoadMsg(t, batch1)
		require.True(t, ok)

		// Swap storageWatcher while Load #1 is in flight.
		w2, err := NewStorageWatcher(db)
		require.NoError(t, err)
		t.Cleanup(func() { _ = w2.Close() })
		h.storageWatcher = w2

		_, _ = h.Update(load1Msg)
		require.False(t, h.storageReloadInFlight, "stale load from replaced watcher must clear gate")
		require.False(t, h.isReloading, "stale load from replaced watcher must clear isReloading")
	})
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
	db := storage.GetDB()

	origErrStatus := errInst.GetStatusThreadSafe()
	_, err := db.DB().Exec("UPDATE instances SET status = ? WHERE id = ?", string(session.StatusIdle), errInst.ID)
	require.NoError(t, err)
	_, err = db.DB().Exec("UPDATE instances SET status = ? WHERE id = ?", "bogus_unknown_status", activeInst.ID)
	require.NoError(t, err)

	seqBefore := h.sessionLoadSequence
	w.checkAndNotify()
	requireWatcherSignal(t, w)
	_, cmd := h.Update(storageChangedMsg{})

	require.Greater(t, h.sessionLoadSequence, seqBefore,
		"unknown persisted status must be rejected by in-place path and fall back to full reload")
	// Before the full reload completes, errInst must not have been partially mutated in place.
	require.Equal(t, origErrStatus, errInst.GetStatusThreadSafe(),
		"validation must reject unknown status before mutating any sibling instance")
	runFullLoadToCompletion(t, h, cmd)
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
}

// runIssue3420RandomConvergenceSequence drives a random interleaved sequence of
// observation writes, structural writes, session additions/deletions, watcher
// polls, in-order and out-of-order loads, stale-ticket loads, and failed loads,
// then drains and asserts that:
//  1. storageReloadInFlight, storageReloadDirty, and isReloading all clear;
//  2. the watcher settles with no lingering signal;
//  3. final in-memory state matches a fresh full load from SQLite field-for-field;
//  4. a subsequent structural write still reloads cleanly (gate is not stuck).
func runIssue3420RandomConvergenceSequence(t *testing.T, seed int64, ops []byte) {
	t.Helper()
	h, storage, w, _, _, _ := setupIssue3420Home(t)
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
		op := int(opByte) % 11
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
				seqBefore := h.sessionLoadSequence
				_, cmd := h.Update(storageChangedMsg{})
				if h.sessionLoadSequence > seqBefore {
					// Half the time capture DB read now (simulating an in-flight
					// read before later writes); half defer DB read until delivery.
					if rng.Intn(2) == 0 {
						m, ok := extractFullLoadMsg(t, cmd)
						require.True(t, ok, "expected loadSessionsMsg when sessionLoadSequence advanced")
						pendingLoads = append(pendingLoads, inflightLoad{msg: &m})
					} else {
						pendingLoads = append(pendingLoads, inflightLoad{cmd: cmd})
					}
				}
			default:
			}
		case 8: // Deliver a pending load (in-order or out-of-order)
			if len(pendingLoads) > 0 {
				idx := rng.Intn(len(pendingLoads))
				item := pendingLoads[idx]
				pendingLoads = append(pendingLoads[:idx], pendingLoads[idx+1:]...)
				var loadMsg loadSessionsMsg
				if item.msg != nil {
					loadMsg = *item.msg
				} else {
					var ok bool
					loadMsg, ok = extractFullLoadMsg(t, item.cmd)
					require.True(t, ok)
				}
				_, followCmd := h.Update(loadMsg)
				if nextMsg, ok := extractFullLoadMsg(t, followCmd); ok {
					pendingLoads = append(pendingLoads, inflightLoad{msg: &nextMsg})
				}
			}
		case 9: // Inject stale watcher ticket before delivering a pending load
			if len(pendingLoads) > 0 {
				idx := rng.Intn(len(pendingLoads))
				item := pendingLoads[idx]
				pendingLoads = append(pendingLoads[:idx], pendingLoads[idx+1:]...)
				var loadMsg loadSessionsMsg
				if item.msg != nil {
					loadMsg = *item.msg
				} else {
					var ok bool
					loadMsg, ok = extractFullLoadMsg(t, item.cmd)
					require.True(t, ok)
				}
				_ = w.issueLoad() // Makes loadMsg's watcherTicket stale.
				_, followCmd := h.Update(loadMsg)
				if nextMsg, ok := extractFullLoadMsg(t, followCmd); ok {
					pendingLoads = append(pendingLoads, inflightLoad{msg: &nextMsg})
				}
			}
		case 10: // Inject a failed load completion for a pending load
			if len(pendingLoads) > 0 {
				idx := rng.Intn(len(pendingLoads))
				item := pendingLoads[idx]
				pendingLoads = append(pendingLoads[:idx], pendingLoads[idx+1:]...)
				var loadMsg loadSessionsMsg
				if item.msg != nil {
					loadMsg = *item.msg
				} else {
					var ok bool
					loadMsg, ok = extractFullLoadMsg(t, item.cmd)
					require.True(t, ok)
				}
				loadMsg.err = errors.New("injected transient load failure")
				loadMsg.instances = nil
				loadMsg.persistedSnapshot = nil
				_, followCmd := h.Update(loadMsg)
				if nextMsg, ok := extractFullLoadMsg(t, followCmd); ok {
					pendingLoads = append(pendingLoads, inflightLoad{msg: &nextMsg})
				}
			}
		}
	}

	// Convergence phase 1: drain all queued in-flight loads.
	for drain := 0; len(pendingLoads) > 0; drain++ {
		require.Less(t, drain, 64, "drain loop did not terminate (possible reload livelock)")
		item := pendingLoads[0]
		pendingLoads = pendingLoads[1:]
		var loadMsg loadSessionsMsg
		if item.msg != nil {
			loadMsg = *item.msg
		} else {
			var ok bool
			loadMsg, ok = extractFullLoadMsg(t, item.cmd)
			require.True(t, ok)
		}
		_, followCmd := h.Update(loadMsg)
		if nextMsg, ok := extractFullLoadMsg(t, followCmd); ok {
			pendingLoads = append(pendingLoads, inflightLoad{msg: &nextMsg})
		}
	}

	// Convergence phase 2: settle watcher until quiescent.
	for settle := 0; settle < 16; settle++ {
		w.checkAndNotify()
		select {
		case <-w.ReloadChannel():
			seqBefore := h.sessionLoadSequence
			_, cmd := h.Update(storageChangedMsg{})
			if h.sessionLoadSequence > seqBefore {
				h.err = nil
				runFullLoadToCompletion(t, h, cmd)
			}
		default:
			goto converged
		}
	}
	t.Fatal("watcher did not settle within 16 convergence ticks")

converged:
	// Invariant 1: reload gate and loading indicators are completely clear.
	require.False(t, h.storageReloadInFlight, "storageReloadInFlight must clear after convergence")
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
		_, cmd := h.Update(storageChangedMsg{})
		require.Greater(t, h.sessionLoadSequence, seqBefore, "post-convergence structural write must still trigger reload")
		h.err = nil
		runFullLoadToCompletion(t, h, cmd)
		require.Equal(t, finalTitle, h.getInstanceByID(id).GetTitleThreadSafe())
	}
}

// TestIssue3420_PropertyRandomSequenceAlwaysConverges exercises 20 randomized
// 40-step sequences of interleaved observation writes, structural writes,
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
	f.Fuzz(func(t *testing.T, seed int64, ops []byte) {
		if len(ops) > 64 {
			ops = ops[:64]
		}
		runIssue3420RandomConvergenceSequence(t, seed, ops)
	})
}
