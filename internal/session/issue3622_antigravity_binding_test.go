package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// Issue #3622: an Antigravity child launched in a folder that already holds an
// older agy conversation (A, from a headless `agy -p` run seconds earlier) was
// bound to A instead of its own conversation B, so `session restart` resumed
// the wrong conversation. Timestamps cannot prove ownership: agy can touch an
// older conversation's metadata around startup, which makes A look like it
// was created after the child spawned.

// issue3622StubAgy installs a fake agy that, when the pane starts, rewrites the
// workspace metadata so the pre-existing conversation looks freshly updated,
// then shows a ready composer. It never creates the child's own conversation:
// that is published by the test when it wants to.
func issue3622StubAgy(t *testing.T, home, workDir, dataDir string) {
	t.Helper()
	binDir := filepath.Join(home, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	touchedMeta := filepath.Join(home, "touched-meta.json")
	writeAntigravityMetadataFile(t, touchedMeta, map[string]any{
		// UpdatedAt far in the future: "fresh" by every timestamp rule.
		"conv-alpha": antigravityTestConversationEntry("conv-alpha", workDir, time.Now().Add(time.Hour), false),
	})
	script := `#!/bin/bash
cp ` + touchedMeta + ` ` + filepath.Join(dataDir, "cache", "conversation_metadata.json") + `
printf '────────────────\n>\n────────────────\n? for shortcuts\n'
while IFS= read -r line; do :; done
`
	if err := os.WriteFile(filepath.Join(binDir, "agy"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func writeAntigravityMetadataFile(t *testing.T, path string, conversations map[string]any) {
	t.Helper()
	dir := t.TempDir()
	writeAntigravityMetadata(t, dir, conversations)
	raw, err := os.ReadFile(filepath.Join(dir, "cache", "conversation_metadata.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func issue3622Setup(t *testing.T) (home, workDir, dataDir string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	workDir = filepath.Join(home, "project")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dataDir = filepath.Join(home, ".gemini", "antigravity-cli")
	// Conversation A: a headless run in the same folder before the launch.
	writeAntigravityMetadata(t, dataDir, map[string]any{
		"conv-alpha": antigravityTestConversationEntry("conv-alpha", workDir, time.Now().Add(-7*time.Second), false),
	})
	if err := os.MkdirAll(filepath.Join(dataDir, "conversations"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "conversations", "conv-alpha.db"), []byte("alpha"), 0o600); err != nil {
		t.Fatal(err)
	}
	return home, workDir, dataDir
}

// syncTwice runs the two workspace sightings a disk-scan binding needs.
func issue3622SyncTwice(inst *Instance) string {
	inst.SyncAntigravitySessionID()
	inst.mu.Lock()
	inst.antigravityPendingAt = time.Now().Add(-antigravityScanMinInterval)
	inst.mu.Unlock()
	return inst.SyncAntigravitySessionID()
}

// The launching process must never bind a conversation that existed in the
// folder before the child spawned, however fresh its metadata looks, and must
// bind the child's own conversation once it appears.
func TestIssue3622_LaunchNeverBindsPreexistingConversation(t *testing.T) {
	home, workDir, dataDir := issue3622Setup(t)
	issue3622StubAgy(t, home, workDir, dataDir)

	storage := newTestStorage(t)
	prev := statedb.GetGlobal()
	statedb.SetGlobal(storage.GetDB())
	t.Cleanup(func() { statedb.SetGlobal(prev) })
	inst := NewInstanceWithGroupAndTool("agy-3622-child", workDir, "default", "antigravity")
	inst.Command = "agy"
	t.Cleanup(func() { _ = inst.Kill() })
	if err := inst.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	// Wait until the stub has touched A's metadata.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		raw, _ := os.ReadFile(filepath.Join(dataDir, "cache", "conversation_metadata.json"))
		if len(raw) > 0 && antigravityMetadataUpdatedAfter(t, raw, "conv-alpha", time.Now()) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if got := issue3622SyncTwice(inst); got != "" {
		t.Fatalf("launching process bound %q, a conversation that existed before the child spawned", got)
	}

	// Another process (TUI, daemon, `session show`) reloads the session and
	// scans: it must not bind A either.
	if err := storage.SaveWithGroups([]*Instance{inst}, NewGroupTreeWithGroups([]*Instance{inst}, nil)); err != nil {
		t.Fatalf("save: %v", err)
	}
	loaded, _, err := storage.LoadWithGroups()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	var reloaded *Instance
	for _, l := range loaded {
		if l.ID == inst.ID {
			reloaded = l
		}
	}
	if reloaded == nil {
		t.Fatal("reloaded instance missing")
	}
	if got := issue3622SyncTwice(reloaded); got != "" {
		t.Fatalf("reloaded session bound %q, a conversation that existed before the child spawned", got)
	}

	// The child's own conversation B appears: it is bound.
	writeAntigravityMetadata(t, dataDir, map[string]any{
		"conv-alpha": antigravityTestConversationEntry("conv-alpha", workDir, time.Now().Add(time.Hour), false),
		"conv-bravo": antigravityTestConversationEntry("conv-bravo", workDir, time.Now(), false),
	})
	if got := issue3622SyncTwice(reloaded); got != "conv-bravo" {
		t.Fatalf("after the child's conversation appeared, bound %q, want conv-bravo", got)
	}
}

func antigravityMetadataUpdatedAfter(t *testing.T, raw []byte, id string, after time.Time) bool {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "m.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	meta, _, ok := readAntigravityMetadata(path)
	if !ok {
		return false
	}
	entry, found := meta.Conversations[id]
	if !found {
		return false
	}
	return parseAntigravityTimestamp(entry.Summary.UpdatedAt).After(after)
}

// The hook payload carries the pane's own conversation id. It must replace a
// binding the disk scan made, so a session already bound to the wrong
// conversation recovers and restart resumes the right one.
func TestIssue3622_HookConversationIDReplacesScanBinding(t *testing.T) {
	_, workDir, dataDir := issue3622Setup(t)
	writeAntigravityMetadata(t, dataDir, map[string]any{
		"conv-alpha": antigravityTestConversationEntry("conv-alpha", workDir, time.Now().Add(-7*time.Second), false),
		"conv-bravo": antigravityTestConversationEntry("conv-bravo", workDir, time.Now(), false),
	})
	if err := os.WriteFile(filepath.Join(dataDir, "conversations", "conv-bravo.db"), []byte("bravo"), 0o600); err != nil {
		t.Fatal(err)
	}

	inst := NewInstanceWithGroupAndTool("agy-3622-hook", workDir, "default", "antigravity")
	inst.Command = "agy"
	inst.AntigravityStartedAt = time.Now().Add(-10 * time.Second).UnixMilli()
	inst.AntigravitySessionID = "conv-alpha" // wrong binding from the old scan
	inst.AntigravityDetectedAt = time.Now()

	inst.UpdateHookStatus(&HookStatus{
		Status:    "running",
		Event:     "PreInvocation",
		SessionID: "conv-bravo",
		UpdatedAt: time.Now(),
	})
	inst.UpdateAntigravitySession()

	if got := inst.AntigravitySessionID; got != "conv-bravo" {
		t.Fatalf("after the pane's hook reported conv-bravo, binding = %q, want conv-bravo", got)
	}
	if cmd := inst.buildAntigravityResumeCommand(); cmd != "agy --conversation conv-bravo" {
		t.Fatalf("restart command = %q, want it to resume conv-bravo", cmd)
	}
}

// Hook stdin is untrusted input. Only a well-formed ID, from a hook dated
// after the current spawn, naming a conversation that exists in this
// session's data dir and that no other session owns, may change the binding.
func TestIssue3622_HookBindingGuards(t *testing.T) {
	cases := []struct {
		name     string
		hookID   string
		event    string
		at       func(started time.Time) time.Time
		forkFrom string
		owner    bool // another session already owns hookID
	}{
		{name: "malformed id", hookID: "conv-bravo; rm -rf /", event: "PreInvocation"},
		{name: "hook from before this spawn", hookID: "conv-bravo", event: "PreInvocation",
			at: func(started time.Time) time.Time { return started.Add(-time.Minute) }},
		{name: "terminal event", hookID: "conv-bravo", event: "SessionEnd"},
		{name: "conversation not on disk", hookID: "conv-ghost", event: "PreInvocation"},
		{name: "fork parent", hookID: "conv-bravo", event: "PreInvocation", forkFrom: "conv-bravo"},
		{name: "owned by another session", hookID: "conv-bravo", event: "PreInvocation", owner: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, workDir, dataDir := issue3622Setup(t)
			if err := os.WriteFile(filepath.Join(dataDir, "conversations", "conv-bravo.db"), []byte("bravo"), 0o600); err != nil {
				t.Fatal(err)
			}
			storage := newTestStorage(t)
			prev := statedb.GetGlobal()
			statedb.SetGlobal(storage.GetDB())
			t.Cleanup(func() { statedb.SetGlobal(prev) })

			started := time.Now().Add(-10 * time.Second)
			inst := NewInstanceWithGroupAndTool("agy-3622-guard", workDir, "default", "antigravity")
			inst.Command = "agy"
			inst.AntigravityStartedAt = started.UnixMilli()
			inst.AntigravitySessionID = "conv-alpha"
			inst.AntigravityDetectedAt = time.Now()
			inst.antigravityForkParentID = tc.forkFrom
			all := []*Instance{inst}
			if tc.owner {
				other := NewInstanceWithGroupAndTool("agy-3622-owner", workDir, "default", "antigravity")
				other.Command = "agy"
				other.AntigravitySessionID = tc.hookID
				other.AntigravityDetectedAt = time.Now()
				all = append(all, other)
			}
			if err := storage.SaveWithGroups(all, NewGroupTreeWithGroups(all, nil)); err != nil {
				t.Fatalf("save: %v", err)
			}

			at := time.Now()
			if tc.at != nil {
				at = tc.at(started)
			}
			inst.UpdateHookStatus(&HookStatus{Status: "running", Event: tc.event, SessionID: tc.hookID, UpdatedAt: at})
			inst.SyncAntigravitySessionID()
			if got := inst.AntigravitySessionID; got != "conv-alpha" {
				t.Fatalf("binding = %q, want it unchanged (conv-alpha)", got)
			}
		})
	}
}

// A hook that arrives before agy has written its conversation stays pending
// and binds once the conversation exists; it does not wait for a disk scan.
func TestIssue3622_HookIDBindsOnceConversationExists(t *testing.T) {
	_, workDir, dataDir := issue3622Setup(t)
	inst := NewInstanceWithGroupAndTool("agy-3622-pending", workDir, "default", "antigravity")
	inst.Command = "agy"
	inst.AntigravityStartedAt = time.Now().Add(-time.Second).UnixMilli()
	inst.antigravitySpawnKnownIDs = map[string]bool{"conv-alpha": true}

	inst.UpdateHookStatus(&HookStatus{Status: "running", Event: "SessionStart", SessionID: "conv-bravo", UpdatedAt: time.Now()})
	if got := inst.SyncAntigravitySessionID(); got != "" {
		t.Fatalf("bound %q before the conversation existed", got)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "conversations", "conv-bravo.db"), []byte("bravo"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := inst.SyncAntigravitySessionID(); got != "conv-bravo" {
		t.Fatalf("after conv-bravo was written, bound %q, want conv-bravo", got)
	}
}

// The pre-spawn snapshot round-trips through tool_data and is dropped once the
// session is bound.
func TestIssue3622_SpawnSnapshotPersistence(t *testing.T) {
	m := toolDataFields{}
	if applyAntigravitySpawnKnown(m, nil) {
		t.Fatal("nil snapshot wrote a key")
	}
	if !applyAntigravitySpawnKnown(m, map[string]bool{"conv-b": true, "conv-a": true}) {
		t.Fatal("snapshot not written")
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	got := ReadAntigravitySpawnKnownFromToolData(raw)
	if len(got) != 2 || got[0] != "conv-a" || got[1] != "conv-b" {
		t.Fatalf("round trip = %v", got)
	}
	bad := json.RawMessage(`{"antigravity_spawn_known_ids":["ok-id","bad id; x",""]}`)
	if got := ReadAntigravitySpawnKnownFromToolData(bad); len(got) != 1 || got[0] != "ok-id" {
		t.Fatalf("invalid IDs kept: %v", got)
	}
	if antigravitySpawnKnownForLoad("conv-bound", []string{"conv-a"}) != nil {
		t.Fatal("bound session kept its spawn snapshot")
	}
	if k := antigravitySpawnKnownForLoad("", []string{}); k == nil {
		t.Fatal("empty stored snapshot read as no snapshot")
	}
}
