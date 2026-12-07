package session

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// A launch env file that holds secret values must be gone once the pane
// command has run, whatever a lower env layer in front of it does: be
// missing (with or without ignore_missing_env_files), fail while sourced, or
// end the shell. Before the fix the delete sat at the secret layer's own
// position in the && chain and never ran when the chain stopped earlier.
func TestSecretEnv_LaunchFileRemovedWhateverLowerLayersDo(t *testing.T) {
	const value = "rm-SECRET-value-77"
	ignoreFalse := false
	cases := []struct {
		name          string
		envFileBody   string // "" = the env file does not exist
		ignoreMissing *bool
	}{
		{name: "missing env file, ignore_missing_env_files default"},
		{name: "missing env file, ignore_missing_env_files=false", ignoreMissing: &ignoreFalse},
		{name: "env file fails when sourced", envFileBody: "export LOWER=1\nfalse\n"},
		{name: "env file returns an error", envFileBody: "export LOWER=1\nreturn 7\n"},
		{name: "env file exits the shell", envFileBody: "exit 3\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			envFile := filepath.Join(t.TempDir(), "lower.env")
			if tc.envFileBody != "" {
				if err := os.WriteFile(envFile, []byte(tc.envFileBody), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			store := secretsUseConfig(t, &UserConfig{
				Shell: ShellSettings{EnvFiles: []string{envFile}, IgnoreMissingEnvFiles: tc.ignoreMissing},
				Groups: map[string]GroupSettings{
					"work": {Claude: GroupClaudeSettings{Env: map[string]string{"GROUP_KEY": "secret:grp"}}},
				},
			})
			secretsSet(t, store, "grp", value)

			inst := &Instance{ID: "sec-rm-inst", Title: "rm", Tool: "claude", GroupPath: "work", ProjectPath: t.TempDir()}
			prefix := inst.buildEnvSourceCommand()
			if strings.Contains(prefix, value) {
				t.Fatalf("secret value in the command line:\n%s", prefix)
			}
			if n := secretLaunchFileCount(t); n != 1 {
				t.Fatalf("want 1 secret launch env file after the build, got %d", n)
			}
			// The exit status does not matter here: some cases stop the
			// chain or end the shell on purpose.
			_ = exec.Command("bash", "-c", prefix+`true`).Run()
			if n := secretLaunchFileCount(t); n != 0 {
				t.Fatalf("secret launch env file left on disk after the command ran (%d)", n)
			}
			secretsRequireNoCopyOnDisk(t, store, value)
		})
	}
}

// The secret layer still applies at its own position after being loaded
// first: it overrides a lower layer that sets the same key, and a higher
// layer (restart env) still overrides it.
func TestSecretEnv_LoadedFirstKeepsLayerPrecedence(t *testing.T) {
	envFile := filepath.Join(t.TempDir(), "shell.env")
	if err := os.WriteFile(envFile, []byte("export K1=lower\nexport K2=lower\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := secretsUseConfig(t, &UserConfig{
		Shell: ShellSettings{EnvFiles: []string{envFile}},
		Groups: map[string]GroupSettings{
			"work": {Claude: GroupClaudeSettings{Env: map[string]string{"K1": "secret:k1", "K2": "secret:k2"}}},
		},
	})
	secretsSet(t, store, "k1", "group-secret-1")
	secretsSet(t, store, "k2", "group-secret-2")
	inst := &Instance{ID: "sec-order-inst", Title: "o", Tool: "claude", GroupPath: "work", ProjectPath: t.TempDir(),
		restartEnv: map[string]string{"K2": "restart-plain"}}
	prefix := inst.buildEnvSourceCommand()
	out, err := exec.Command("bash", "-c", prefix+`printf '%s|%s' "$K1" "$K2"`).CombinedOutput()
	if err != nil {
		t.Fatalf("run: %v\n%s", err, out)
	}
	if string(out) != "group-secret-1|restart-plain" {
		t.Fatalf("got %q, want the group secret over the env file and the restart value over the group secret", out)
	}
	if n := secretLaunchFileCount(t); n != 0 {
		t.Fatalf("secret launch env file left on disk (%d)", n)
	}
}

// A secret launch env file that no pane ever reads (the spawn failed, or the
// shell ended before its prelude) is removed by agent-deck itself: at once
// for a failed spawn, and by the sweep once older than the grace.
func TestSecretEnv_UnreadLaunchFileRemovedByAgentDeck(t *testing.T) {
	store := secretsUseConfig(t, &UserConfig{
		Groups: map[string]GroupSettings{
			"work": {Claude: GroupClaudeSettings{Env: map[string]string{"GROUP_KEY": "secret:grp"}}},
		},
		Tools: map[string]ToolDef{"plaintool": {Command: "true", Env: map[string]string{"PLAIN": "x"}}},
	})
	secretsSet(t, store, "grp", "unread-SECRET")

	// Failed spawn: removed with no grace, and only the secret file.
	failed := &Instance{ID: "sec-failed-inst", Title: "f", Tool: "claude", GroupPath: "work", ProjectPath: t.TempDir()}
	_ = failed.buildEnvSourceCommand()
	plain := &Instance{ID: "sec-failed-inst", Title: "f", Tool: "plaintool", ProjectPath: t.TempDir()}
	_ = plain.buildEnvSourceCommand()
	if n := secretLaunchFileCount(t); n != 1 {
		t.Fatalf("want 1 secret launch env file, got %d", n)
	}
	removeSecretLaunchEnvFiles(failed.ID)
	if n := secretLaunchFileCount(t); n != 0 {
		t.Fatalf("failed spawn: secret launch env file not removed (%d)", n)
	}
	if n := launchFileCount(t); n != 1 {
		t.Fatalf("failed spawn: want the non-secret launch env file kept, got %d files", n)
	}
	secretsRequireNoCopyOnDisk(t, store, "unread-SECRET")

	// Never read: a fresh file survives the sweep, an old one does not.
	other := &Instance{ID: "sec-unread-inst", Title: "u", Tool: "claude", GroupPath: "work", ProjectPath: t.TempDir()}
	_ = other.buildEnvSourceCommand()
	sweepStaleSecretLaunchEnvFiles()
	if n := secretLaunchFileCount(t); n != 1 {
		t.Fatalf("a fresh secret launch env file must survive the sweep, got %d", n)
	}
	old := time.Now().Add(-launchEnvSecretGrace - time.Minute)
	for _, p := range secretLaunchFiles(t) {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	// The hook-artifact sweep runs it, even with no hooks dir or registry.
	_ = PruneHookArtifacts()
	if n := secretLaunchFileCount(t); n != 0 {
		t.Fatalf("stale secret launch env file not swept (%d)", n)
	}
	secretsRequireNoCopyOnDisk(t, store, "unread-SECRET")

	// A build for any session also sweeps stale ones.
	_ = other.buildEnvSourceCommand()
	for _, p := range secretLaunchFiles(t) {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	third := &Instance{ID: "sec-third-inst", Title: "t", Tool: "claude", GroupPath: "work", ProjectPath: t.TempDir()}
	_ = third.buildEnvSourceCommand()
	files := secretLaunchFiles(t)
	if len(files) != 1 || !strings.HasPrefix(filepath.Base(files[0]), launchEnvFileStem(third.ID)+"-") {
		t.Fatalf("want only the new build's secret file, got %v", files)
	}
}

func secretLaunchFiles(t *testing.T) []string {
	t.Helper()
	dir, err := runtimeDataPath(launchEnvDirName)
	if err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	var out []string
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if b, err := os.ReadFile(p); err == nil && strings.HasPrefix(string(b), secretEnvFilePrefix) {
			out = append(out, p)
		}
	}
	return out
}

func secretLaunchFileCount(t *testing.T) int { return len(secretLaunchFiles(t)) }

func launchFileCount(t *testing.T) int {
	t.Helper()
	dir, err := runtimeDataPath(launchEnvDirName)
	if err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	return len(entries)
}

// After a successful spawn whose pane never reached its prelude (a launch
// shell or wrapper that did not run the command), the tmux server deletes
// the instance's secret launch env file on its own; after a failed spawn it
// is removed at once.
func TestSecretEnv_FinishSpawnRemovesUnreadLaunchFile(t *testing.T) {
	skipIfNoTmuxBinary(t)
	store := secretsUseConfig(t, &UserConfig{
		Groups: map[string]GroupSettings{
			"work": {Claude: GroupClaudeSettings{Env: map[string]string{"GROUP_KEY": "secret:grp"}}},
		},
	})
	secretsSet(t, store, "grp", "spawn-SECRET")
	orig := secretLaunchEnvReapDelay
	secretLaunchEnvReapDelay = time.Second
	t.Cleanup(func() { secretLaunchEnvReapDelay = orig })

	tmuxName := fmt.Sprintf("agentdeck-secret-reap-%d", time.Now().UnixNano())
	if out, err := exec.Command("tmux", "new-session", "-d", "-s", tmuxName, "sleep 60").CombinedOutput(); err != nil {
		t.Fatalf("start isolated tmux session: %v (%s)", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("tmux", "kill-session", "-t", tmuxName).Run() })

	inst := &Instance{ID: "sec-reap-inst", Title: "r", Tool: "claude", GroupPath: "work", ProjectPath: t.TempDir()}
	inst.tmuxSession = tmux.ReconnectSessionLazy(tmuxName, tmuxName, inst.ProjectPath, "claude", "waiting")
	// An instance whose id extends this one's: its file must be left alone.
	sibling := &Instance{ID: "sec-reap-inst-2", Title: "s", Tool: "claude", GroupPath: "work", ProjectPath: t.TempDir()}
	_ = sibling.buildEnvSourceCommand()

	_ = inst.buildEnvSourceCommand()
	if n := len(secretLaunchEnvFiles(inst.ID)); n != 1 {
		t.Fatalf("want 1 secret launch env file for the instance, got %d", n)
	}
	inst.finishSecretLaunchEnvFiles(nil)
	if n := len(secretLaunchEnvFiles(inst.ID)); n != 1 {
		t.Fatalf("success: the file must stay for the pane until the delay, got %d", n)
	}
	deadline := time.Now().Add(15 * time.Second)
	for len(secretLaunchEnvFiles(inst.ID)) != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("tmux server did not remove the unread secret launch env file")
		}
		time.Sleep(100 * time.Millisecond)
	}

	// Failed spawn: removed at once.
	_ = inst.buildEnvSourceCommand()
	inst.finishSecretLaunchEnvFiles(errors.New("spawn failed"))
	if n := len(secretLaunchEnvFiles(inst.ID)); n != 0 {
		t.Fatalf("failed spawn: file not removed (%d)", n)
	}
	if n := len(secretLaunchEnvFiles(sibling.ID)); n != 1 {
		t.Fatalf("the sibling instance's file was removed (%d left)", n)
	}
	removeSecretLaunchEnvFiles(sibling.ID)
	secretsRequireNoCopyOnDisk(t, store, "spawn-SECRET")
}

// A real Start() whose pane never runs the launch command (a wrapper without
// {command} that exits at once, which can take the tmux server down with it):
// the secret launch env file is still removed, with no agent-deck activity
// after the start.
func TestSecretEnv_StartWithWrapperThatSkipsPreludeRemovesFile(t *testing.T) {
	skipIfNoTmuxBinary(t)
	store := secretsUseConfig(t, &UserConfig{Tools: map[string]ToolDef{"secwrap": {
		Command: "true",
		Wrapper: "false",
		Env:     map[string]string{"SEC_KEY": "secret:wrap"},
	}}})
	secretsSet(t, store, "wrap", "wrap-SECRET")
	orig := secretLaunchEnvReapDelay
	secretLaunchEnvReapDelay = time.Second
	t.Cleanup(func() { secretLaunchEnvReapDelay = orig })

	inst := NewInstanceWithTool("sec-wrap", t.TempDir(), "secwrap")
	t.Cleanup(func() { loc4RetireSpawnWatchers(inst); _ = inst.Kill() })
	if err := inst.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for len(secretLaunchEnvFiles(inst.ID)) != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("secret launch env file of a pane that never ran its prelude is still on disk")
		}
		time.Sleep(100 * time.Millisecond)
	}
	secretsRequireNoCopyOnDisk(t, store, "wrap-SECRET")
}

// The timed delete must not depend on the tmux server: with no server to
// run the job (a sole pane that ended takes the server down), the detached
// reaper still removes the file; when neither can be scheduled, the file is
// removed at once.
func TestSecretEnv_ReapWithoutTmuxServer(t *testing.T) {
	store := secretsUseConfig(t, &UserConfig{
		Groups: map[string]GroupSettings{
			"work": {Claude: GroupClaudeSettings{Env: map[string]string{"GROUP_KEY": "secret:grp"}}},
		},
	})
	secretsSet(t, store, "grp", "noserver-SECRET")
	orig := secretLaunchEnvReapDelay
	secretLaunchEnvReapDelay = time.Second
	t.Cleanup(func() { secretLaunchEnvReapDelay = orig })

	newInst := func() *Instance {
		inst := &Instance{ID: "sec-noserver-inst", Title: "n", Tool: "claude", GroupPath: "work", ProjectPath: t.TempDir()}
		sess := tmux.ReconnectSessionLazy("agentdeck-gone", "agentdeck-gone", inst.ProjectPath, "claude", "waiting")
		sess.SocketName = fmt.Sprintf("agentdeck-no-server-%d", time.Now().UnixNano())
		inst.tmuxSession = sess
		return inst
	}

	// The tmux job cannot be scheduled; the detached reaper removes it.
	inst := newInst()
	_ = inst.buildEnvSourceCommand()
	inst.finishSecretLaunchEnvFiles(nil)
	if n := len(secretLaunchEnvFiles(inst.ID)); n != 1 {
		t.Fatalf("the file must stay for the pane until the delay, got %d", n)
	}
	deadline := time.Now().Add(15 * time.Second)
	for len(secretLaunchEnvFiles(inst.ID)) != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("detached reaper did not remove the secret launch env file with no tmux server")
		}
		time.Sleep(100 * time.Millisecond)
	}
	secretsRequireNoCopyOnDisk(t, store, "noserver-SECRET")

	// Neither path can be scheduled: removed at once.
	origReaper := startDetachedSecretReaper
	startDetachedSecretReaper = func(time.Duration, []string) error { return errors.New("no reaper") }
	t.Cleanup(func() { startDetachedSecretReaper = origReaper })
	inst = newInst()
	_ = inst.buildEnvSourceCommand()
	inst.finishSecretLaunchEnvFiles(nil)
	if n := len(secretLaunchEnvFiles(inst.ID)); n != 0 {
		t.Fatalf("nothing scheduled: the file must be removed at once, got %d", n)
	}
}
