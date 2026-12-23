package session

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

func stubAntigravityPaneOpenPaths(t *testing.T, fn func(*Instance, *StatusUpdatePass) ([]string, error)) {
	t.Helper()
	orig := antigravityPaneOpenPaths
	antigravityPaneOpenPaths = fn
	t.Cleanup(func() { antigravityPaneOpenPaths = orig })
}

func TestIsAntigravityArgs(t *testing.T) {
	cases := []struct {
		args string
		want bool
	}{
		{"agy --dangerously-skip-permissions --conversation conv-1", true},
		{"/home/user/.local/bin/agy --no-server", true},
		{"antigravity --model gemini-pro", true},
		{"/usr/local/bin/antigravity-cli", true},
		{"/bin/sh /tmp/test/agy --conversation conv-1", true},
		{"node /opt/agy/bin/antigravity", true},
		{"bash -c 'echo agy'", false},
		{"git commit -m 'fix agy session refresh'", false},
		{"bwrap --bind / / -- agy-launch --no-server", false},
		{"sleep 30", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := isAntigravityArgs(tc.args); got != tc.want {
			t.Errorf("isAntigravityArgs(%q) = %v, want %v", tc.args, got, tc.want)
		}
	}
}

func TestExtractAntigravityPresenceLockID(t *testing.T) {
	home := t.TempDir()
	dataDir := filepath.Join(home, ".gemini", "antigravity-cli")
	allowed := []string{filepath.Join(dataDir, "presence")}

	const mainID = "c5705fc4-7020-4a0e-9fd4-f9910b54fe43"
	cases := []struct {
		name string
		path string
		want string
	}{
		{"active presence lock", filepath.Join(dataDir, "presence", mainID+".lock"), mainID},
		{"conversation db ignored (subagents also open these)", filepath.Join(dataDir, "conversations", mainID+".db"), ""},
		{"deleted presence lock ignored", filepath.Join(dataDir, "presence", mainID+".lock") + " (deleted)", ""},
		{"unrelated presence dir ignored", filepath.Join(home, "other", "presence", mainID+".lock"), ""},
		{"non-lock file in presence dir ignored", filepath.Join(dataDir, "presence", mainID+".tmp"), ""},
		{"invalid id rejected", filepath.Join(dataDir, "presence", "bad id.lock"), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := extractAntigravityPresenceLockID(tc.path, allowed); got != tc.want {
				t.Fatalf("extractAntigravityPresenceLockID(%q) = %q, want %q", tc.path, got, tc.want)
			}
		})
	}
}

func TestLiveAntigravityConversationID_Semantics(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ANTIGRAVITY_DATA_DIR", "")
	dataDir := filepath.Join(home, ".gemini", "antigravity-cli")

	const (
		mainID = "fc4c5141-50c1-416e-b859-0f724913010c"
		subID  = "e7bd7f73-7277-4511-9706-de75a22128b8"
		other  = "3eecd5c8-90d9-4deb-85fb-8152c9cde740"
	)

	makeInst := func() *Instance {
		inst := NewInstanceWithTool("agy-live", home, "antigravity")
		inst.tmuxSession = &tmux.Session{Name: "test-agy-live"}
		return inst
	}

	t.Run("ignores subagent conversation db and returns foreground presence lock", func(t *testing.T) {
		stubAntigravityPaneOpenPaths(t, func(*Instance, *StatusUpdatePass) ([]string, error) {
			return []string{
				filepath.Join(dataDir, "conversations", mainID+".db"),
				filepath.Join(dataDir, "conversations", subID+".db"),
				filepath.Join(dataDir, "presence", mainID+".lock"),
			}, nil
		})
		if got := makeInst().LiveAntigravityConversationID(); got != mainID {
			t.Fatalf("LiveAntigravityConversationID() = %q, want %q", got, mainID)
		}
	})

	t.Run("fails closed when multiple presence locks are open", func(t *testing.T) {
		stubAntigravityPaneOpenPaths(t, func(*Instance, *StatusUpdatePass) ([]string, error) {
			return []string{
				filepath.Join(dataDir, "presence", mainID+".lock"),
				filepath.Join(dataDir, "presence", other+".lock"),
			}, nil
		})
		if got := makeInst().LiveAntigravityConversationID(); got != "" {
			t.Fatalf("LiveAntigravityConversationID() = %q, want empty on ambiguous locks", got)
		}
	})

	t.Run("fails closed on probe error", func(t *testing.T) {
		stubAntigravityPaneOpenPaths(t, func(*Instance, *StatusUpdatePass) ([]string, error) {
			return []string{filepath.Join(dataDir, "presence", mainID+".lock")}, errors.New("partial proc scan")
		})
		if got := makeInst().LiveAntigravityConversationID(); got != "" {
			t.Fatalf("LiveAntigravityConversationID() = %q, want empty on probe error", got)
		}
	})

	t.Run("skips remote and sandboxed sessions", func(t *testing.T) {
		called := false
		stubAntigravityPaneOpenPaths(t, func(*Instance, *StatusUpdatePass) ([]string, error) {
			called = true
			return []string{filepath.Join(dataDir, "presence", mainID+".lock")}, nil
		})
		remote := makeInst()
		remote.SSHHost = "devbox"
		if got := remote.LiveAntigravityConversationID(); got != "" {
			t.Fatalf("remote got %q, want empty", got)
		}
		sandboxed := makeInst()
		sandboxed.Sandbox = &SandboxConfig{Enabled: true}
		if got := sandboxed.LiveAntigravityConversationID(); got != "" {
			t.Fatalf("sandboxed got %q, want empty", got)
		}
		if called {
			t.Fatal("open-path probe must not run for remote or sandboxed sessions")
		}
	})

	t.Run("accepts default in-namespace presence path for mount-namespaced account wrapper", func(t *testing.T) {
		cfgDir := filepath.Join(home, ".agent-deck")
		if err := os.MkdirAll(cfgDir, 0o755); err != nil {
			t.Fatal(err)
		}
		altDataDir := filepath.Join(home, ".gemini2", "antigravity-cli")
		cfg := "[profiles.agy2.antigravity]\ndata_dir = \"" + altDataDir + "\"\n"
		if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("AGENT_DECK_HOME", cfgDir)
		ClearUserConfigCache()
		t.Cleanup(ClearUserConfigCache)

		// Inside `bwrap --bind ~/.gemini2 ~/.gemini`, `/proc/<pid>/fd` reports
		// the child's mount-namespace path `~/.gemini/antigravity-cli/presence/<id>.lock`.
		stubAntigravityPaneOpenPaths(t, func(*Instance, *StatusUpdatePass) ([]string, error) {
			return []string{filepath.Join(dataDir, "presence", mainID+".lock")}, nil
		})
		inst := makeInst()
		inst.setAccountThreadSafe("agy2")
		if got := inst.LiveAntigravityConversationID(); got != mainID {
			t.Fatalf("LiveAntigravityConversationID() for bwrap account = %q, want %q", got, mainID)
		}
	})
}

// Reproduces the /clear bug: a session starts bound to conv-old, the user runs
// /clear inside agy so the live process switches to presence/conv-new.lock, and
// SyncAntigravitySessionID must update memory, state.db, and the resume command.
func TestSyncAntigravitySessionID_RebindsOnClearAndPersists(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ANTIGRAVITY_DATA_DIR", "")
	dataDir := filepath.Join(home, ".gemini", "antigravity-cli")

	storage := newTestStorage(t)
	db := storage.GetDB()
	if db == nil {
		t.Fatal("test storage has no state database")
	}
	prev := statedb.GetGlobal()
	statedb.SetGlobal(db)
	t.Cleanup(func() { statedb.SetGlobal(prev) })

	const (
		oldID = "77e53aa2-0ed7-44d7-b2fd-ac5c4988fa43"
		newID = "c5705fc4-7020-4a0e-9fd4-f9910b54fe43"
	)

	inst := NewInstanceWithTool("agy-clear-rebind", home, "antigravity")
	inst.Command = "agy"
	inst.AntigravitySessionID = oldID
	inst.AntigravityDetectedAt = time.Now().Add(-time.Hour)
	inst.tmuxSession = &tmux.Session{Name: "test-agy-clear"}

	if err := storage.SaveWithGroups([]*Instance{inst}, NewGroupTreeWithGroups([]*Instance{inst}, nil)); err != nil {
		t.Fatalf("seed save: %v", err)
	}

	activeID := oldID
	stubAntigravityPaneOpenPaths(t, func(*Instance, *StatusUpdatePass) ([]string, error) {
		return []string{filepath.Join(dataDir, "presence", activeID+".lock")}, nil
	})

	// Before /clear: binding stays at oldID.
	if got := inst.SyncAntigravitySessionID(); got != oldID {
		t.Fatalf("before /clear: SyncAntigravitySessionID() = %q, want %q", got, oldID)
	}

	// Simulate /clear: agy releases oldID.lock and opens newID.lock.
	activeID = newID
	if got := inst.SyncAntigravitySessionID(); got != newID {
		t.Fatalf("after /clear: SyncAntigravitySessionID() = %q, want %q", got, newID)
	}
	if inst.AntigravitySessionID != newID {
		t.Fatalf("in-memory AntigravitySessionID = %q, want %q", inst.AntigravitySessionID, newID)
	}
	if cmd := inst.buildAntigravityResumeCommand(); !strings.Contains(cmd, "--conversation "+newID) {
		t.Fatalf("buildAntigravityResumeCommand() = %q, want --conversation %s", cmd, newID)
	}

	// Verify SQLite state.db was updated so a post-crash reload resumes newID.
	rows, err := db.LoadInstances()
	if err != nil {
		t.Fatalf("LoadInstances: %v", err)
	}
	var persisted string
	for _, r := range rows {
		if r.ID == inst.ID {
			persisted = ReadAntigravitySessionIDFromToolData(r.ToolData)
		}
	}
	if persisted != newID {
		t.Fatalf("persisted antigravity_session_id = %q, want %q", persisted, newID)
	}
}

func TestSyncAntigravitySessionID_RespectsForkParentExclusion(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ANTIGRAVITY_DATA_DIR", "")
	dataDir := filepath.Join(home, ".gemini", "antigravity-cli")

	const (
		parentID = "parent-conv-1111"
		childID  = "child-conv-2222"
	)

	inst := NewInstanceWithTool("agy-fork-child", home, "antigravity")
	inst.Command = "agy"
	inst.antigravityForkParentID = parentID
	inst.tmuxSession = &tmux.Session{Name: "test-agy-fork"}

	activeID := parentID
	stubAntigravityPaneOpenPaths(t, func(*Instance, *StatusUpdatePass) ([]string, error) {
		return []string{filepath.Join(dataDir, "presence", activeID+".lock")}, nil
	})

	// Before /fork completes, agy still holds the parent's presence lock.
	if got := inst.SyncAntigravitySessionID(); got != "" {
		t.Fatalf("fork child adopted excluded parent: %q", got)
	}

	// Once /fork creates the child conversation, live lock binds immediately.
	activeID = childID
	if got := inst.SyncAntigravitySessionID(); got != childID {
		t.Fatalf("fork child after switch: got %q, want %q", got, childID)
	}
}

func TestUpdateAntigravitySession_SteadyStateBackoffAndRotation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ANTIGRAVITY_DATA_DIR", "")
	dataDir := filepath.Join(home, ".gemini", "antigravity-cli")

	const (
		oldID = "conv-steady-old"
		newID = "conv-steady-new"
	)

	probes := 0
	activeID := oldID
	stubAntigravityPaneOpenPaths(t, func(*Instance, *StatusUpdatePass) ([]string, error) {
		probes++
		return []string{filepath.Join(dataDir, "presence", activeID+".lock")}, nil
	})

	inst := NewInstanceWithTool("agy-backoff", home, "antigravity")
	inst.Command = "agy"
	inst.AntigravitySessionID = oldID
	inst.tmuxSession = &tmux.Session{Name: "test-agy-backoff"}

	// First tick probes once.
	inst.UpdateAntigravitySession()
	if probes != 1 {
		t.Fatalf("probes after first tick = %d, want 1", probes)
	}

	// Immediate second tick backs off until antigravityRotationScanInterval.
	activeID = newID
	inst.UpdateAntigravitySession()
	if probes != 1 {
		t.Fatalf("probes during backoff = %d, want 1", probes)
	}
	if inst.AntigravitySessionID != oldID {
		t.Fatalf("AntigravitySessionID mutated during backoff: %q", inst.AntigravitySessionID)
	}

	// After the rotation interval elapses, the next tick catches the /clear.
	inst.mu.Lock()
	inst.lastAntigravityLiveProbeAt = time.Now().Add(-antigravityRotationScanInterval - time.Second)
	inst.mu.Unlock()
	inst.UpdateAntigravitySession()
	if probes != 2 {
		t.Fatalf("probes after interval = %d, want 2", probes)
	}
	if inst.AntigravitySessionID != newID {
		t.Fatalf("AntigravitySessionID after rotation interval = %q, want %q", inst.AntigravitySessionID, newID)
	}
}

// End-to-end Linux check against real /proc/<pid>/fd and a real tmux pane
// holding a presence/<id>.lock file descriptor open.
func TestLiveAntigravityConversationID_RealProcFD(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("real /proc/<pid>/fd test runs on Linux")
	}
	skipIfNoTmuxBinary(t)

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ANTIGRAVITY_DATA_DIR", "")
	presenceDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
	if err := os.MkdirAll(presenceDir, 0o755); err != nil {
		t.Fatal(err)
	}

	const convID = "c5705fc4-7020-4a0e-9fd4-f9910b54fe43"
	lockPath := filepath.Join(presenceDir, convID+".lock")
	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// Verify /bin/sh exists before spawning.
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}

	// Build a tiny script named `agy` that holds lockPath open on fd 3 while
	// sleeping so `ps -o args=` shows `/bin/sh .../bin/agy`.
	binDir := filepath.Join(home, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeAgy := filepath.Join(binDir, "agy")
	script := "#!/bin/sh\nexec 3<'" + lockPath + "'\nsleep 30\n"
	if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	inst := NewInstanceWithTool("test-agy-procfd", home, "shell")
	inst.Command = fakeAgy
	if err := inst.Start(); err != nil {
		t.Fatalf("Start() failed: %v", err)
	}
	t.Cleanup(func() { _ = inst.Kill() })
	inst.mu.Lock()
	inst.Tool = "antigravity"
	inst.mu.Unlock()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if got := inst.LiveAntigravityConversationID(); got == convID {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("LiveAntigravityConversationID() did not detect %q from live /proc/<pid>/fd within 5s", convID)
}

func BenchmarkUpdateAntigravitySession_BoundSteadyState(b *testing.B) {
	home := b.TempDir()
	b.Setenv("HOME", home)
	inst := NewInstanceWithTool("agy-bench", home, "antigravity")
	inst.AntigravitySessionID = "c5705fc4-7020-4a0e-9fd4-f9910b54fe43"
	inst.tmuxSession = &tmux.Session{Name: "bench-agy"}
	inst.lastAntigravityLiveProbeAt = time.Now()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		inst.UpdateAntigravitySession()
	}
}

func BenchmarkExtractAntigravityPresenceLockID(b *testing.B) {
	allowed := []string{"/home/user/.gemini/antigravity-cli/presence"}
	path := "/home/user/.gemini/antigravity-cli/presence/c5705fc4-7020-4a0e-9fd4-f9910b54fe43.lock"
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = extractAntigravityPresenceLockID(path, allowed)
	}
}

// A cached process list may still identify a PID as agy after it was reused.
func TestAntigravityRechecksLockOwner(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses /proc file descriptors")
	}
	requireTmux(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ANTIGRAVITY_DATA_DIR", "")
	dir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	inst := NewInstanceWithTool("agy-reused-pid", home, "shell")
	inst.Command = "exec 3>'" + filepath.Join(dir, "other.lock") + "'; echo lock-open; exec sleep 30"
	if err := inst.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inst.Kill() })
	waitForPaneFull(t, inst, "lock-open", 5*time.Second)
	inst.Tool = "antigravity"
	pass := &StatusUpdatePass{}
	pids, err := inst.collectTmuxPaneProcessTreePIDs(pass)
	if err != nil {
		t.Fatal(err)
	}
	for _, pid := range pids {
		pass.processes().args[pid] = "agy"
	}
	if _, err := inst.openAntigravityProcessPaths(pass); err == nil {
		t.Fatal("accepted a lock from a PID that is no longer agy")
	}
}
