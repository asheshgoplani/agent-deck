package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Codex review finding 3: a custom home gets its own tmux socket unless
// [tmux] socket_name says otherwise, so a default and a custom deck never
// share a server (and its global environment).
func TestDeckHome_GetSocketNameDerivesDedicatedSocket(t *testing.T) {
	home := t.TempDir()
	want := agentpaths.HomeSocketPrefix + agentpaths.HomeDigest(home)
	for _, tc := range []struct {
		name, env, socketName, want string
	}{
		{"unset keeps empty", "", "", ""},
		{"relative keeps empty", "rel/deck", "", ""},
		{"unset keeps explicit", "", "mine", "mine"},
		{"override derives", home, "", want},
		{"override whitespace derives", home, "   ", want},
		{"override explicit wins", home, " mine ", "mine"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AGENT_DECK_HOME", tc.env)
			if got := (TmuxSettings{SocketName: tc.socketName}).GetSocketName(); got != tc.want {
				t.Errorf("GetSocketName() = %q, want %q", got, tc.want)
			}
		})
	}
}

// A new Instance in a custom deck lands on that socket.
func TestDeckHome_NewInstanceUsesDedicatedSocket(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AGENT_DECK_HOME", home)
	want := agentpaths.HomeSocketPrefix + agentpaths.HomeDigest(home)
	inst := NewInstanceWithTool("adh-socket", t.TempDir(), "shell")
	if inst.TmuxSocketName != want || inst.GetTmuxSession().SocketName != want {
		t.Errorf("instance socket = %q / %q, want %q", inst.TmuxSocketName, inst.GetTmuxSession().SocketName, want)
	}
}

// Codex review finding 3: the managed env layers run after tmux has given
// the pane its home; none of them may set or unset AGENT_DECK_HOME while an
// override is active.
func TestDeckHome_EnvLayersCannotSetHome(t *testing.T) {
	userConfigCacheMu.Lock()
	origCache := userConfigCache
	userConfigCache = &UserConfig{
		Tools: map[string]ToolDef{"testtool": {Env: map[string]string{
			"AGENT_DECK_HOME": "/elsewhere",
			"KEEP":            "1",
		}}},
		MCPs: make(map[string]MCPDef),
	}
	userConfigCacheMu.Unlock()
	t.Cleanup(func() {
		userConfigCacheMu.Lock()
		userConfigCache = origCache
		userConfigCacheMu.Unlock()
	})

	t.Run("override active", func(t *testing.T) {
		t.Setenv("AGENT_DECK_HOME", t.TempDir())
		inst := &Instance{ID: "adh-env-on", Tool: "testtool"}
		if got := inst.getToolInlineEnv(); strings.Contains(got, "AGENT_DECK_HOME") || !strings.Contains(got, "KEEP") {
			t.Errorf("tool env = %q, want KEEP without AGENT_DECK_HOME", got)
		}
		for _, v := range []string{"/elsewhere", SecretRefPrefix + "missing"} {
			inst.restartEnv = map[string]string{"AGENT_DECK_HOME": v, "KEEP": "1"}
			got := expandLaunchEnvSources(inst.buildRestartEnvPrefix())
			if strings.Contains(got, "AGENT_DECK_HOME") || !strings.Contains(got, "KEEP") {
				t.Errorf("restart env (%q) = %q, want KEEP without AGENT_DECK_HOME", v, got)
			}
		}
	})
	t.Run("unset unchanged", func(t *testing.T) {
		t.Setenv("AGENT_DECK_HOME", "")
		inst := &Instance{ID: "adh-env-off", Tool: "testtool"}
		if got, want := inst.getToolInlineEnv(), "export AGENT_DECK_HOME='/elsewhere' && export KEEP='1'"; got != want {
			t.Errorf("tool env = %q, want %q", got, want)
		}
		inst.restartEnv = map[string]string{"AGENT_DECK_HOME": "/elsewhere"}
		if got, want := expandLaunchEnvSources(inst.buildRestartEnvPrefix()), "export AGENT_DECK_HOME='/elsewhere' && "; got != want {
			t.Errorf("restart env = %q, want %q", got, want)
		}
	})
}

// The interactive-shell env goes through new-session -e only when the tmux
// that serves the session's socket has it; a custom deck must ask about that
// binary, not the host tmux, or the fallback never runs.
func TestDeckHome_ShellEnvAtLaunchUsesSocketBinary(t *testing.T) {
	t.Setenv("AGENT_DECK_HOME", t.TempDir())
	dir := t.TempDir()
	bin := filepath.Join(dir, "tmux")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'tmux 3.1'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	const socket = "adh-shellenv-31"
	tmux.SetSocketBinaries(map[string]string{socket: bin})
	t.Cleanup(func() { tmux.SetSocketBinaries(nil) })
	inst := NewInstanceWithTool("adh-shellenv", t.TempDir(), "shell")
	inst.TmuxSocketName = socket
	inst.GetTmuxSession().SocketName = socket
	if inst.shellEnvAtLaunch() {
		t.Error("shellEnvAtLaunch() = true on a tmux 3.1 socket binary, want the typed fallback")
	}
}
