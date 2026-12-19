package session

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The first process gets a hook before agy has finished creating its database.
// A second start can snapshot exactly the same set of IDs before the file arrives.
func TestIssue3622_PendingHookAcrossLaunch(t *testing.T) {
	t.Run("failed-write", pendingHookAcrossLaunchRetry)
	for _, tc := range []struct {
		name                            string
		restart, changeList, beforeSave bool
		want                            string
	}{
		{"same-run", false, false, false, "conv-first"},
		{"restart-more-ids", true, true, false, ""},
		{"restart-same-ids", true, false, false, ""},
		{"restart-before-save", true, false, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, work, data := issue3622Setup(t)
			store := issue3622UseStorage(t)
			inst := NewInstanceWithGroupAndTool("binding-"+tc.name, work, "default", "antigravity")
			inst.Command = "agy"
			now := time.Now().Truncate(time.Second)
			inst.LastStartedAt = now.Add(-time.Minute)
			inst.captureAntigravitySpawnSnapshot()
			save := func(i *Instance) { require.NoError(t, store.SaveWithGroups([]*Instance{i}, nil)) }
			save(inst)
			watcher := issue3622Reload(t, store, inst.ID)
			hook := &HookStatus{Status: "running", Event: "SessionStart", SessionID: "conv-first", Cwd: work, UpdatedAt: now.Add(-30 * time.Second)}
			watcher.UpdateHookStatus(hook)
			require.Empty(t, watcher.SyncAntigravitySessionID())
			require.Equal(t, "conv-first", watcher.antigravityHookID)
			if tc.restart {
				launcher := issue3622Reload(t, store, inst.ID)
				if tc.changeList {
					issue3622WriteDB(t, data, "conv-extra")
				}
				launcher.LastStartedAt = now
				launcher.captureAntigravitySpawnSnapshot()
				if !tc.beforeSave {
					save(launcher)
					current := issue3622Reload(t, store, inst.ID)
					require.True(t, current.LastStartedAt.After(hook.UpdatedAt))
					current.UpdateHookStatus(hook)
					require.Empty(t, current.antigravityHookID)
				}
			}
			issue3622WriteDB(t, data, "conv-first")
			got := watcher.SyncAntigravitySessionID()
			current := issue3622Reload(t, store, inst.ID)
			links, err := store.GetDB().ListSessionLinks(inst.ID)
			require.NoError(t, err)
			link := ""
			for _, l := range links {
				if l.Harness == "antigravity" && l.Authoritative {
					link = l.NativeID
				}
			}
			require.Equal(t, tc.want, got)
			require.Equal(t, tc.want, current.AntigravitySessionID)
			require.Equal(t, tc.want, link)
			if tc.restart {
				require.Equal(t, "agy", current.buildAntigravityResumeCommand())
			}
			// A repeated status tick must not reintroduce the old hook.
			watcher.UpdateHookStatus(hook)
			require.Equal(t, tc.want, watcher.SyncAntigravitySessionID())
			if tc.restart {
				issue3622WriteDB(t, data, "conv-current")
				current.UpdateHookStatus(&HookStatus{Status: "running", Event: "SessionStart", SessionID: "conv-current", Cwd: work, UpdatedAt: now})
				require.Equal(t, "conv-current", current.SyncAntigravitySessionID())
			}
		})
	}
}

// A clear can be a second explicit operation even if the snapshot was already unknown.
func TestIssue3622_RepeatClearDuringSelection(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"no-edit", "conv-alpha"},
		{"set-then-clear", ""},
		{"clear-again", ""},
		{"clear-in-process", ""},
		{"clear-in-db", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, work, _ := issue3622Setup(t)
			s := issue3622UseStorage(t)
			inst := NewInstanceWithGroupAndTool("binding-"+tc.name, work, "default", "antigravity")
			inst.Command = "agy --conversation conv-alpha"
			save := func(i *Instance) { require.NoError(t, s.SaveWithGroups([]*Instance{i}, nil)) }
			set := func(i *Instance, v string) {
				_, _, err := SetField(i, FieldAntigravitySessionID, v, nil)
				require.NoError(t, err)
				save(i)
			}
			save(inst)
			set(inst, "")
			launcher := issue3622Reload(t, s, inst.ID)
			pending := launcher.captureAntigravitySpawnSnapshot()
			require.NotNil(t, pending)
			switch tc.name {
			case "clear-in-process":
				set(launcher, "")
			case "clear-in-db":
				require.NoError(t, s.GetDB().WriteAntigravitySessionBinding(inst.ID, "", time.Time{}))
			case "clear-again", "set-then-clear":
				editor := issue3622Reload(t, s, inst.ID)
				if tc.name == "set-then-clear" {
					set(editor, "conv-wanted")
				}
				set(editor, "")
			}
			require.Empty(t, issue3622Reload(t, s, inst.ID).AntigravitySessionID)
			launcher.commitAntigravitySelection(pending)
			require.Equal(t, tc.want, launcher.SyncAntigravitySessionID())
			save(launcher)
			require.Equal(t, tc.want, issue3622Reload(t, s, inst.ID).AntigravitySessionID)
		})
	}
}

// A failed write must retry the original observation even if a new launch
// recorded the same snapshot in the meantime, within the same second.
func pendingHookAcrossLaunchRetry(t *testing.T) {
	_, work, _ := issue3622Setup(t)
	store := issue3622UseStorage(t)
	inst := NewInstanceWithGroupAndTool("retry", work, "default", "antigravity")
	inst.Command = "agy"
	inst.captureAntigravitySpawnSnapshot()
	require.NoError(t, store.SaveWithGroups([]*Instance{inst}, nil))
	watcher := issue3622Reload(t, store, inst.ID)

	db := store.GetDB().DB()
	_, err := db.Exec(`CREATE TRIGGER fail_claim BEFORE UPDATE ON instances
		WHEN json_extract(NEW.tool_data, '$.antigravity_session_id') = 'conv-first'
		BEGIN SELECT RAISE(FAIL, 'claim unavailable'); END`)
	require.NoError(t, err)
	require.Empty(t, watcher.bindAntigravityConversation("conv-first"))
	require.NotNil(t, watcher.antigravityBindingPending)
	_, err = db.Exec("DROP TRIGGER fail_claim")
	require.NoError(t, err)

	inst.captureAntigravitySpawnSnapshot()
	require.Empty(t, watcher.SyncAntigravitySessionID())
	require.Nil(t, watcher.antigravityBindingPending)
	require.Empty(t, issue3622Reload(t, store, inst.ID).AntigravitySessionID)
}

// A fork wait loops outside the sync lock. It must not retry its old child
// against the new launch after losing the first conditional write.
func TestIssue3622_ForkWaitAcrossLaunch(t *testing.T) {
	_, work, data := issue3622Setup(t)
	store := issue3622UseStorage(t)
	inst := NewInstanceWithGroupAndTool("fork-wait", work, "default", "antigravity")
	inst.Command = "agy"
	inst.antigravityForkParentID = "conv-alpha"
	inst.captureAntigravityForkKnownConversations()
	require.NoError(t, store.SaveWithGroups([]*Instance{inst}, nil))
	sent := time.Now().Add(-time.Second)
	launcher := issue3622Reload(t, store, inst.ID)
	launcher.captureAntigravityForkKnownConversations()
	writeAntigravityMetadata(t, data, map[string]any{
		"conv-child": antigravityTestConversationEntry("conv-child", work, time.Now(), false),
	})
	require.False(t, inst.waitForAntigravityForkChild(sent, nil, time.Second))
	require.Empty(t, issue3622Reload(t, store, inst.ID).AntigravitySessionID)
	require.True(t, launcher.waitForAntigravityForkChild(sent, nil, time.Second))
}

// Remote launches cannot scan the local data directory. They still accept
// a conversation from their own tmux environment.
func TestIssue3622_RemoteLaunchDiscardsLocalSnapshot(t *testing.T) {
	_, work, _ := issue3622Setup(t)
	store := issue3622UseStorage(t)
	inst := NewInstanceWithGroupAndTool("remote", work, "default", "antigravity")
	inst.Command = "agy"
	inst.captureAntigravitySpawnSnapshot()
	require.NoError(t, store.SaveWithGroups([]*Instance{inst}, nil))
	old := issue3622Reload(t, store, inst.ID)

	inst.SSHHost = "devbox"
	inst.captureAntigravitySpawnSnapshot()
	require.Empty(t, old.bindAntigravityConversation("conv-old"))
	require.Nil(t, issue3622Reload(t, store, inst.ID).antigravitySpawnKnownIDs)
	require.Equal(t, "conv-remote", inst.bindAntigravityConversation("conv-remote"))
}
