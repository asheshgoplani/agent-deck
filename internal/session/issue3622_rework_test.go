package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// Review round 1 on #3622. Each test below reproduced a wrong binding at the
// first fix (7b3ad0f9).

func issue3622Reload(t *testing.T, storage *Storage, id string) *Instance {
	t.Helper()
	loaded, _, err := storage.LoadWithGroups()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	for _, l := range loaded {
		if l.ID == id {
			return l
		}
	}
	t.Fatal("reloaded instance missing")
	return nil
}

func issue3622UseStorage(t *testing.T) *Storage {
	t.Helper()
	storage := newTestStorage(t)
	prev := statedb.GetGlobal()
	statedb.SetGlobal(storage.GetDB())
	t.Cleanup(func() { statedb.SetGlobal(prev) })
	return storage
}

func issue3622WaitForStub(t *testing.T, dataDir string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		raw, _ := os.ReadFile(filepath.Join(dataDir, "cache", "conversation_metadata.json"))
		if len(raw) > 0 && antigravityMetadataUpdatedAfter(t, raw, "conv-alpha", time.Now()) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("stub agy never touched conv-alpha's metadata")
}

func issue3622WriteDB(t *testing.T, dataDir string, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if err := os.WriteFile(filepath.Join(dataDir, "conversations", id+".db"), []byte(id), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// Conversation A exists only as conversations/A.db (agy's metadata cache has
// no entry for it yet) when the child spawns. agy then writes A's metadata,
// fresh and for this workspace. The snapshot must still hold A.
func TestIssue3622_SnapshotHoldsConversationOnlyOnDisk(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	workDir := filepath.Join(home, "project")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(home, ".gemini", "antigravity-cli")
	writeAntigravityMetadata(t, dataDir, map[string]any{})
	if err := os.MkdirAll(filepath.Join(dataDir, "conversations"), 0o755); err != nil {
		t.Fatal(err)
	}
	issue3622WriteDB(t, dataDir, "conv-alpha")
	issue3622StubAgy(t, home, workDir, dataDir)
	issue3622UseStorage(t)

	inst := NewInstanceWithGroupAndTool("agy-3622-dbonly", workDir, "default", "antigravity")
	inst.Command = "agy"
	t.Cleanup(func() { _ = inst.Kill() })
	if err := inst.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	issue3622WaitForStub(t, dataDir)
	if got := issue3622SyncTwice(inst); got != "" {
		t.Fatalf("bound %q, a conversation whose .db existed before the child spawned", got)
	}
}

// Conversations of other folders, and any id agy lists anywhere, existed
// before the spawn too: none of them can be this child's.
func TestIssue3622_SnapshotHoldsEveryConversationOnDisk(t *testing.T) {
	_, workDir, dataDir := issue3622Setup(t)
	other := t.TempDir()
	writeAntigravityMetadata(t, dataDir, map[string]any{
		"conv-alpha": antigravityTestConversationEntry("conv-alpha", workDir, time.Now().Add(-7*time.Second), false),
		"conv-other": antigravityTestConversationEntry("conv-other", other, time.Now().Add(-time.Hour), false),
	})
	issue3622WriteDB(t, dataDir, "conv-disk")
	inst := NewInstanceWithGroupAndTool("agy-3622-wide", workDir, "default", "antigravity")
	inst.Command = "agy"
	inst.captureAntigravitySpawnSnapshot()
	inst.mu.RLock()
	snap := inst.antigravitySpawnKnownIDs
	inst.mu.RUnlock()
	for _, id := range []string{"conv-alpha", "conv-other", "conv-disk"} {
		if !snap[id] {
			t.Errorf("snapshot %v misses %s, which existed before the spawn", snap, id)
		}
	}
}

// A data dir that cannot be read at spawn gives an unknown snapshot, not an
// empty one: the session stays unbound rather than binding a conversation
// that may have existed.
func TestIssue3622_UnreadableSnapshotStaysUnbound(t *testing.T) {
	_, workDir, dataDir := issue3622Setup(t)
	metaPath := filepath.Join(dataDir, "cache", "conversation_metadata.json")
	good, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(metaPath, good[:len(good)/2], 0o600); err != nil { // torn write
		t.Fatal(err)
	}
	// conv-alpha has no .db, so only the torn cache could have listed it.
	if err := os.Rename(filepath.Join(dataDir, "conversations", "conv-alpha.db"), filepath.Join(t.TempDir(), "a.db")); err != nil {
		t.Fatal(err)
	}
	inst := NewInstanceWithGroupAndTool("agy-3622-torn", workDir, "default", "antigravity")
	inst.Command = "agy"
	inst.AntigravityStartedAt = time.Now().UnixMilli()
	inst.captureAntigravitySpawnSnapshot()
	time.Sleep(1100 * time.Millisecond)
	writeAntigravityMetadata(t, dataDir, map[string]any{
		"conv-alpha": antigravityTestConversationEntry("conv-alpha", workDir, time.Now().Add(time.Hour), false),
	})
	if got := issue3622SyncTwice(inst); got != "" {
		t.Fatalf("bound %q after an unreadable data dir at spawn; want unbound", got)
	}
}

// Another process (TUI, daemon, web) that loads the row between the launch's
// pre-spawn insert and its post-start save must not bind A either.
func TestIssue3622_OtherProcessBeforePostStartSaveStaysUnbound(t *testing.T) {
	home, workDir, dataDir := issue3622Setup(t)
	issue3622StubAgy(t, home, workDir, dataDir)
	storage := issue3622UseStorage(t)

	inst := NewInstanceWithGroupAndTool("agy-3622-xproc", workDir, "default", "antigravity")
	inst.Command = "agy"
	t.Cleanup(func() { _ = inst.Kill() })
	// launch_cmd.go inserts the row before the spawn.
	if err := storage.SaveWithGroups([]*Instance{inst}, NewGroupTreeWithGroups([]*Instance{inst}, nil)); err != nil {
		t.Fatalf("save: %v", err)
	}
	// A process that loaded the row before the spawn knows no snapshot.
	early := issue3622Reload(t, storage, inst.ID)
	if err := inst.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	issue3622WaitForStub(t, dataDir)
	if got := issue3622SyncTwice(early); got != "" {
		t.Fatalf("a process that loaded the row before the spawn bound %q", got)
	}
	// A process that loads the row after the spawn, before the post-start save.
	late := issue3622Reload(t, storage, inst.ID)
	if got := issue3622SyncTwice(late); got != "" {
		t.Fatalf("a process that loaded the row after the spawn bound %q", got)
	}
	if err := storage.SaveWithGroups([]*Instance{inst}, NewGroupTreeWithGroups([]*Instance{inst}, nil)); err != nil {
		t.Fatalf("save: %v", err)
	}
	if final := issue3622Reload(t, storage, inst.ID); final.AntigravitySessionID != "" {
		t.Fatalf("row bound %q after the launcher's post-start save", final.AntigravitySessionID)
	}
}

// `session set <id> antigravity-session-id X` is explicit: the next hook from
// the pane must not replace it.
func TestIssue3622_HookNeverReplacesExplicitBinding(t *testing.T) {
	_, workDir, dataDir := issue3622Setup(t)
	issue3622WriteDB(t, dataDir, "conv-live", "conv-wanted")
	storage := issue3622UseStorage(t)

	inst := NewInstanceWithGroupAndTool("agy-3622-set", workDir, "default", "antigravity")
	inst.Command = "agy"
	inst.AntigravityStartedAt = time.Now().Add(-10 * time.Second).UnixMilli()
	inst.antigravitySpawnKnownIDs = map[string]bool{"conv-alpha": true}
	inst.AntigravitySessionID = "conv-live"
	inst.AntigravityDetectedAt = time.Now()
	all := []*Instance{inst}
	if err := storage.SaveWithGroups(all, NewGroupTreeWithGroups(all, nil)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := SetField(inst, FieldAntigravitySessionID, "conv-wanted", nil); err != nil {
		t.Fatal(err)
	}
	inst.UpdateHookStatus(&HookStatus{Status: "waiting", Event: "Stop", SessionID: "conv-live", UpdatedAt: time.Now()})
	inst.UpdateAntigravitySession()
	if got := inst.AntigravitySessionID; got != "conv-wanted" {
		t.Fatalf("binding after hook = %q, want the explicitly set conv-wanted", got)
	}
	if got := issue3622Reload(t, storage, inst.ID).AntigravitySessionID; got != "conv-wanted" {
		t.Fatalf("stored binding after hook = %q, want conv-wanted", got)
	}
}

// Clearing the binding ("start fresh on next restart") is explicit too: the
// pane's next hook must not bind the conversation that was cleared, in this
// process or in another one that loads the row.
func TestIssue3622_HookNeverUndoesExplicitClear(t *testing.T) {
	_, workDir, dataDir := issue3622Setup(t)
	issue3622WriteDB(t, dataDir, "conv-live")
	storage := issue3622UseStorage(t)

	inst := NewInstanceWithGroupAndTool("agy-3622-clear", workDir, "default", "antigravity")
	inst.Command = "agy"
	inst.AntigravityStartedAt = time.Now().Add(-10 * time.Second).UnixMilli()
	inst.antigravitySpawnKnownIDs = map[string]bool{"conv-alpha": true}
	inst.AntigravitySessionID = "conv-live"
	inst.AntigravityDetectedAt = time.Now()
	all := []*Instance{inst}
	if err := storage.SaveWithGroups(all, NewGroupTreeWithGroups(all, nil)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := SetField(inst, FieldAntigravitySessionID, "", nil); err != nil {
		t.Fatal(err)
	}
	if err := storage.SaveWithGroups(all, NewGroupTreeWithGroups(all, nil)); err != nil {
		t.Fatal(err)
	}
	other := issue3622Reload(t, storage, inst.ID)
	for name, target := range map[string]*Instance{"this process": inst, "another process": other} {
		target.UpdateHookStatus(&HookStatus{Status: "waiting", Event: "Stop", SessionID: "conv-live", UpdatedAt: time.Now()})
		target.UpdateAntigravitySession()
		if got := target.AntigravitySessionID; got != "" {
			t.Fatalf("%s: binding after hook = %q, want it to stay cleared", name, got)
		}
	}
}

// A scan or restart binding is not replaced by a hook either: a hook fills
// only an empty binding.
func TestIssue3622_HookNeverReplacesABinding(t *testing.T) {
	_, workDir, dataDir := issue3622Setup(t)
	issue3622WriteDB(t, dataDir, "conv-bravo")
	inst := NewInstanceWithGroupAndTool("agy-3622-keep", workDir, "default", "antigravity")
	inst.Command = "agy"
	inst.AntigravityStartedAt = time.Now().Add(-10 * time.Second).UnixMilli()
	inst.antigravitySpawnKnownIDs = map[string]bool{"conv-alpha": true}
	inst.AntigravitySessionID = "conv-bravo"
	inst.AntigravityDetectedAt = time.Now()
	inst.UpdateHookStatus(&HookStatus{Status: "running", Event: "PreInvocation", SessionID: "conv-alpha", UpdatedAt: time.Now()})
	inst.UpdateAntigravitySession()
	if got := inst.AntigravitySessionID; got != "conv-bravo" {
		t.Fatalf("binding after hook = %q, want conv-bravo kept", got)
	}
}

// An empty binding is filled only with a conversation proven new to this
// run: not one in the pre-spawn snapshot (a stale sidecar anchor, an old
// conversation), and not one a hook from another folder reports (a nested agy).
func TestIssue3622_HookFillsOnlyWithConversationNewToThisRun(t *testing.T) {
	t.Run("stale anchor", func(t *testing.T) {
		_, workDir, dataDir := issue3622Setup(t)
		issue3622WriteDB(t, dataDir, "conv-old")
		inst := NewInstanceWithGroupAndTool("agy-3622-anchor", workDir, "default", "antigravity")
		inst.Command = "agy"
		WriteHookSessionAnchor(inst.ID, "conv-old")
		t.Cleanup(func() { ClearHookSessionAnchor(inst.ID) })
		inst.captureAntigravitySpawnSnapshot()
		inst.AntigravityStartedAt = time.Now().Add(-2 * time.Second).UnixMilli()
		inst.UpdateHookStatus(&HookStatus{Status: "running", Event: "SessionStart", UpdatedAt: time.Now()})
		if got := inst.SyncAntigravitySessionID(); got != "" {
			t.Fatalf("bound %q from the previous process's anchor", got)
		}
	})
	t.Run("pre-existing conversation", func(t *testing.T) {
		_, workDir, _ := issue3622Setup(t)
		inst := NewInstanceWithGroupAndTool("agy-3622-old", workDir, "default", "antigravity")
		inst.Command = "agy"
		inst.captureAntigravitySpawnSnapshot()
		inst.AntigravityStartedAt = time.Now().Add(-2 * time.Second).UnixMilli()
		inst.UpdateHookStatus(&HookStatus{Status: "running", Event: "PreInvocation", SessionID: "conv-alpha", UpdatedAt: time.Now()})
		if got := inst.SyncAntigravitySessionID(); got != "" {
			t.Fatalf("bound %q, which existed before the spawn", got)
		}
	})
	t.Run("hook from another folder", func(t *testing.T) {
		_, workDir, dataDir := issue3622Setup(t)
		inst := NewInstanceWithGroupAndTool("agy-3622-nested", workDir, "default", "antigravity")
		inst.Command = "agy"
		inst.captureAntigravitySpawnSnapshot()
		inst.AntigravityStartedAt = time.Now().Add(-2 * time.Second).UnixMilli()
		issue3622WriteDB(t, dataDir, "conv-nested")
		inst.UpdateHookStatus(&HookStatus{Status: "running", Event: "PreInvocation", SessionID: "conv-nested", Cwd: t.TempDir(), UpdatedAt: time.Now()})
		if got := inst.SyncAntigravitySessionID(); got != "" {
			t.Fatalf("bound %q from a hook in another folder", got)
		}
	})
	t.Run("no snapshot", func(t *testing.T) {
		_, workDir, dataDir := issue3622Setup(t)
		inst := NewInstanceWithGroupAndTool("agy-3622-nosnap", workDir, "default", "antigravity")
		inst.Command = "agy"
		inst.AntigravityStartedAt = time.Now().Add(-2 * time.Second).UnixMilli()
		issue3622WriteDB(t, dataDir, "conv-bravo")
		inst.UpdateHookStatus(&HookStatus{Status: "running", Event: "PreInvocation", SessionID: "conv-alpha", UpdatedAt: time.Now()})
		if got := inst.SyncAntigravitySessionID(); got != "" {
			t.Fatalf("bound %q with no pre-spawn snapshot to prove it new", got)
		}
	})
	t.Run("new conversation binds", func(t *testing.T) {
		_, workDir, dataDir := issue3622Setup(t)
		inst := NewInstanceWithGroupAndTool("agy-3622-new", workDir, "default", "antigravity")
		inst.Command = "agy"
		inst.captureAntigravitySpawnSnapshot()
		inst.AntigravityStartedAt = time.Now().Add(-2 * time.Second).UnixMilli()
		issue3622WriteDB(t, dataDir, "conv-bravo")
		inst.UpdateHookStatus(&HookStatus{Status: "running", Event: "PreInvocation", SessionID: "conv-bravo", Cwd: workDir, UpdatedAt: time.Now()})
		if got := inst.SyncAntigravitySessionID(); got != "conv-bravo" {
			t.Fatalf("bound %q, want the run's own new conversation conv-bravo", got)
		}
	})
}

// A daemon may have loaded the row before a separate CLI process changed it.
// The old watcher must respect both an explicit choice and an invalidated
// snapshot, including when a later restart has already taken a new snapshot.
func TestIssue3622_PreviouslyLoadedWatcher(t *testing.T) {
	for _, tc := range []struct{ action, want string }{
		{"set", "conv-wanted"},
		{"clear", ""},
		{"new snapshot", ""},
		{"unchanged", "conv-live"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			_, workDir, dataDir := issue3622Setup(t)
			storage := issue3622UseStorage(t)
			inst := NewInstanceWithGroupAndTool("agy-explicit", workDir, "default", "antigravity")
			inst.Command = "agy"
			inst.captureAntigravitySpawnSnapshot()
			all := []*Instance{inst}
			if err := storage.SaveWithGroups(all, NewGroupTreeWithGroups(all, nil)); err != nil {
				t.Fatal(err)
			}
			watcher := issue3622Reload(t, storage, inst.ID)
			issue3622WriteDB(t, dataDir, "conv-live", "conv-wanted")
			cli := issue3622Reload(t, storage, inst.ID)
			switch tc.action {
			case "new snapshot":
				cli.captureAntigravitySpawnSnapshot()
			case "set", "clear":
				if _, _, err := SetField(cli, FieldAntigravitySessionID, "conv-wanted", nil); err != nil {
					t.Fatal(err)
				}
				if tc.action == "clear" {
					if _, _, err := SetField(cli, FieldAntigravitySessionID, "", nil); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := storage.SaveWithGroups([]*Instance{cli}, nil); err != nil {
				t.Fatal(err)
			}
			watcher.UpdateHookStatus(&HookStatus{Status: "waiting", Event: "Stop", SessionID: "conv-live", Cwd: workDir, UpdatedAt: time.Now()})
			if got := watcher.SyncAntigravitySessionID(); got != tc.want {
				t.Errorf("sync returned %q, want %q", got, tc.want)
			}
			links, err := storage.GetDB().ListSessionLinks(inst.ID)
			if err != nil {
				t.Fatal(err)
			}
			var bound string
			for _, link := range links {
				if link.Harness == "antigravity" && link.Authoritative {
					bound = link.NativeID
				}
			}
			if bound != tc.want {
				t.Errorf("authoritative conversation = %q, want %q", bound, tc.want)
			}
			for name, row := range map[string]*Instance{"watcher": watcher, "stored": issue3622Reload(t, storage, inst.ID)} {
				if got := row.AntigravitySessionID; got != tc.want {
					t.Errorf("%s binding = %q, want %q, resume = %q", name, got, tc.want, row.buildAntigravityResumeCommand())
				}
				if tc.action == "clear" && antigravitySpawnSnapshotUsable(row.antigravitySpawnKnownIDs) {
					t.Errorf("%s retained a usable snapshot after clear", name)
				}
			}
		})
	}
}
