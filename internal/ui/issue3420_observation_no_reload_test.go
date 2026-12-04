package ui

import (
	"encoding/json"
	"fmt"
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

// extractLoadCmd unpacks a tea.Cmd (single or tea.BatchMsg) and returns any
// command that produces a loadSessionsMsg without blocking on listenForReloads.
// Since listenForReloads blocks on ReloadChannel(), callers check
// h.sessionLoadSequence before/after h.Update to know whether a load cmd was
// issued, and only invoke commands[0] when a BatchMsg was returned.
func extractFullLoadCmd(t *testing.T, cmd tea.Cmd) tea.Cmd {
	t.Helper()
	if cmd == nil {
		return nil
	}
	// A full reload returns tea.Batch(loadCmd, listenForReloads).
	// A non-load return (observation-only or coalesced) returns only
	// listenForReloads (which would block if called), so only inspect
	// commands when h.sessionLoadSequence actually advanced.
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, sub := range batch {
			if sub != nil {
				return sub
			}
		}
	}
	return nil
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

			loadCmd := extractFullLoadCmd(t, cmd)
			require.NotNil(t, loadCmd, "expected sessionLoadCmd in batch")
			_, _ = h.Update(loadCmd())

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
		loadCmd := extractFullLoadCmd(t, cmd)
		require.NotNil(t, loadCmd)
		_, _ = h.Update(loadCmd())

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
	load1Cmd := extractFullLoadCmd(t, batch1)
	require.NotNil(t, load1Cmd)

	// Execute Load #1's DB read BEFORE change #2 lands (simulating an in-flight
	// load held behind a barrier before delivering loadSessionsMsg to Home).
	load1Msg := load1Cmd()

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
	load2Msg := afterLoad1Cmd()
	if batch, ok := load2Msg.(tea.BatchMsg); ok {
		var found tea.Msg
		for _, sub := range batch {
			if sub == nil {
				continue
			}
			m := sub()
			if _, isLoad := m.(loadSessionsMsg); isLoad {
				found = m
				break
			}
		}
		require.NotNil(t, found, "trailing batch must contain loadSessionsMsg")
		load2Msg = found
	}
	_, ok := load2Msg.(loadSessionsMsg)
	require.True(t, ok, "trailing command must yield loadSessionsMsg, got %T", load2Msg)

	_, afterLoad2Cmd := h.Update(load2Msg)
	require.Equal(t, seq0+2, h.sessionLoadSequence, "must NOT schedule a third load after trailing load settles")
	require.Nil(t, afterLoad2Cmd, "no extra trailing command should be emitted once settled")
	require.Equal(t, "rev-2-during-load", h.getInstanceByID(activeInst.ID).GetTitleThreadSafe(),
		"structural change committed during Load #1 must propagate via the single trailing load")

	// Watcher must be completely settled now.
	w.checkAndNotify()
	requireNoWatcherSignal(t, w)
}
