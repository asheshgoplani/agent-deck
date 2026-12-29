package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/stretchr/testify/require"
)

// An observer loaded before Start still has the previous timestamps while
// the new pane is up but its launcher has not yet saved the instance.
func TestIssue3622WatcherBetweenStartAndSave(t *testing.T) {
	t.Setenv("ANTIGRAVITY_DATA_DIR", "")
	work := setupAntigravityCrossProfileHome(t, "conv-alpha")
	store := newAntigravityProfileStorage(t, "default")
	statedb.SetGlobal(store.GetDB())
	launcher := saveAntigravityProfileSession(t, store, "child", work, "")
	all, err := store.Load()
	require.NoError(t, err)
	require.Len(t, all, 1)
	watcher := all[0]
	watcher.LastStartedAt = time.Now().Add(-time.Hour)
	watcher.antigravityPendingID = "conv-alpha"
	watcher.antigravityPendingAt = time.Now().Add(-time.Minute)
	prior := issueLaunchToken(launcher.ID)
	current := issueLaunchToken(launcher.ID)
	require.True(t, prior != "" && current != "" && prior != current)
	data := launcher.antigravityDataDir()
	require.NoError(t, os.MkdirAll(filepath.Join(data, "conversations"), 0700))
	for _, id := range []string{"conv-alpha", "conv-bravo"} {
		require.NoError(t, os.WriteFile(filepath.Join(data, "conversations", id+".db"), []byte("synthetic"), 0600))
	}
	writeHook := func(token, id, cwd string) {
		t.Helper()
		raw, e := json.Marshal(map[string]any{"status": "waiting", "session_id": id, "event": "Stop", "ts": time.Now().Unix(), "launch_token": token, "cwd": cwd})
		require.NoError(t, e)
		require.NoError(t, os.WriteFile(filepath.Join(GetHooksDir(), watcher.ID+".json"), raw, 0600))
	}
	writeHook(prior, "conv-alpha", work)
	require.Empty(t, watcher.SyncAntigravitySessionID(), "a previous launch and a shared workspace cannot identify this pane")
	writeHook(current, "conv-alpha", t.TempDir())
	require.Empty(t, watcher.SyncAntigravitySessionID(), "foreign cwd")
	writeHook(current, "conv-missing", work)
	require.Empty(t, watcher.SyncAntigravitySessionID(), "no conversation on disk")
	writeHook(current, "conv-bravo", work)
	t.Run("restart during ownership scan", func(t *testing.T) {
		prev := antigravityProfileScanHook
		t.Cleanup(func() { antigravityProfileScanHook = prev })
		path, err := instanceSpawnLockPath(watcher.ID)
		require.NoError(t, err)
		antigravityProfileScanHook = func() {
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
			// A newly created lock before its PID is written is foreign.
			require.NoError(t, os.WriteFile(path, nil, 0600))
		}
		got := watcher.SyncAntigravitySessionID()
		require.True(t, watcher.foreignAntigravitySpawn())
		require.NoError(t, os.Rename(path, path+".released"))
		require.Empty(t, got, "previous hook claimed during restart")
	})
	require.Equal(t, "conv-bravo", watcher.SyncAntigravitySessionID())
	require.NoError(t, store.SaveWithGroups([]*Instance{launcher}, nil))
	all, err = store.Load()
	require.NoError(t, err)
	require.Len(t, all, 1)
	require.Equal(t, "conv-bravo", all[0].AntigravitySessionID)
	require.Contains(t, all[0].buildAntigravityResumeCommand(), "--conversation conv-bravo")
}

func TestIssue3622LaunchCorrelatesAgyHook(t *testing.T) {
	isolatedHomeDir(t)
	i := NewInstanceWithTool("child", t.TempDir(), "antigravity")
	cmd, _, err := i.prepareCommand(i.buildAntigravityLaunchCommand("my-wrapper agy"))
	require.NoError(t, err)
	i.commitLaunchToken()
	token, ok := currentLaunchToken(i.ID)
	require.True(t, ok && strings.Contains(cmd, LaunchTokenEnv+"="+token+";"))
}

func TestIssue3622LaunchDuringWorkspaceScan(t *testing.T) {
	t.Setenv("ANTIGRAVITY_DATA_DIR", "")
	work := setupAntigravityCrossProfileHome(t, "conv-alpha")
	store := newAntigravityProfileStorage(t, "default")
	statedb.SetGlobal(store.GetDB())
	watcher := saveAntigravityProfileSession(t, store, "child", work, "")
	watcher.antigravityPendingID = "conv-alpha"
	watcher.antigravityPendingAt = time.Now().Add(-time.Minute)
	prev := antigravityProfileScanHook
	t.Cleanup(func() { antigravityProfileScanHook = prev })
	launched := false
	antigravityProfileScanHook = func() {
		if !launched {
			launched = issueLaunchToken(watcher.ID) != ""
		}
	}
	require.Empty(t, watcher.SyncAntigravitySessionID())
	require.True(t, launched)
}

func TestIssue3622CompatibleLaunches(t *testing.T) {
	_, work := setupAntigravityDataDirEnv(t, `
[tools.customagy]
command = "my-wrapper agy"
compatible_with = "antigravity"
`)
	for _, tool := range []string{"agy", "customagy"} {
		t.Run(tool, func(t *testing.T) {
			i := NewInstanceWithTool("child", work, tool)
			i.Tool = tool
			i.Command = "agy --conversation conv-child"
			cmd, _, err := i.prepareCommand(i.buildGenericCommand(i.Command))
			require.NoError(t, err)
			i.commitLaunchToken()
			token, ok := currentLaunchToken(i.ID)
			require.True(t, ok && strings.Contains(cmd, LaunchTokenEnv+"="+token))
			require.Equal(t, "conv-child", i.SyncAntigravitySessionID())
		})
	}
}

func TestIssue3622ForkOwnership(t *testing.T) {
	for _, path := range []string{"poll", "wait"} {
		for _, scenario := range []string{"existing-db", "relaunched", "fresh"} {
			t.Run(path+"/"+scenario, func(t *testing.T) {
				t.Setenv("ANTIGRAVITY_DATA_DIR", "")
				work := setupAntigravityCrossProfileHome(t, "conv-parent")
				store := newAntigravityProfileStorage(t, "default")
				statedb.SetGlobal(store.GetDB())
				i := saveAntigravityProfileSession(t, store, "child", work, "")
				i.antigravityForkParentID = "conv-parent"
				i.AntigravityStartedAt = time.Now().Add(-time.Minute).UnixMilli()
				dir := i.antigravityDataDir()
				if scenario == "existing-db" {
					require.NoError(t, os.MkdirAll(filepath.Join(dir, "conversations"), 0700))
					require.NoError(t, os.WriteFile(filepath.Join(dir, "conversations", "conv-child.db"), []byte("synthetic"), 0600))
				}
				require.True(t, issueLaunchToken(i.ID) != "")
				i.captureAntigravityForkKnownConversations()
				i.antigravityForkSentAt = time.Now().Add(-time.Second)
				writeAntigravityMetadata(t, dir, map[string]any{"conv-child": antigravityTestConversationEntry("conv-child", work, time.Now(), false)})
				i.antigravityPendingID = "conv-child"
				i.antigravityPendingAt = time.Now().Add(-time.Minute)
				if scenario == "relaunched" {
					prev := antigravityProfileScanHook
					t.Cleanup(func() { antigravityProfileScanHook = prev })
					antigravityProfileScanHook = func() { require.True(t, issueLaunchToken(i.ID) != "") }
				}
				if path == "poll" {
					i.SyncAntigravitySessionID()
				} else {
					i.waitForAntigravityForkChild(i.antigravityForkSentAt, nil, 50*time.Millisecond)
				}
				require.Equal(t, scenario == "fresh", i.AntigravitySessionID == "conv-child")
			})
		}
	}
}
