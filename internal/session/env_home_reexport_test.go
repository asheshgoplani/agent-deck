package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
)

// deckHomeWithConfig makes an AGENT_DECK_HOME at dir holding config.toml =
// cfg, selects it, and returns it.
func deckHomeWithConfig(t *testing.T, dir, cfg string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(agentpaths.HomeEnv, dir)
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	return dir
}

// paneHomeAfterEnvSources runs the env prefix in bash and returns the
// AGENT_DECK_HOME the command after it would see.
func paneHomeAfterEnvSources(t *testing.T, inst *Instance) string {
	t.Helper()
	cmd := exec.Command("bash", "-c", inst.buildEnvSourceCommand()+`printf '%s' "$AGENT_DECK_HOME"`)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("env prefix shell returned %v: %s", err, out)
	}
	return string(out)
}

func writeRetargetingEnvFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "retarget.env")
	if err := os.WriteFile(path, []byte("export AGENT_DECK_HOME=/fixture/secondary\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The file layers sourced after tmux -e (here [shell].env_files) must not
// retarget the pane's hooks to another deck under an active override.
func TestDeckHome_EnvFilesCannotRetargetPaneHome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("bash fixture")
	}
	fixture := writeRetargetingEnvFile(t)
	home := deckHomeWithConfig(t, filepath.Join(t.TempDir(), "deck"),
		"[launch]\ninject_identity = false\n\n[shell]\nenv_files = ["+strconv.Quote(fixture)+"]\n")
	inst := &Instance{ID: "home-env-files", Tool: "shell", ProjectPath: t.TempDir()}
	if got := paneHomeAfterEnvSources(t, inst); got != home {
		t.Errorf("pane saw AGENT_DECK_HOME %q after [shell].env_files, want the selected home %q", got, home)
	}
}

func TestDeckHome_InitScriptCannotRetargetPaneHome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("bash fixture")
	}
	for name, script := range map[string]string{
		"inline": "export AGENT_DECK_HOME=/fixture/secondary",
		"file":   writeRetargetingEnvFile(t),
	} {
		t.Run(name, func(t *testing.T) {
			home := deckHomeWithConfig(t, filepath.Join(t.TempDir(), "deck"),
				"[launch]\ninject_identity = false\n\n[shell]\ninit_script = "+strconv.Quote(script)+"\n")
			inst := &Instance{ID: "home-init-script", Tool: "shell", ProjectPath: t.TempDir()}
			if got := paneHomeAfterEnvSources(t, inst); got != home {
				t.Errorf("pane saw AGENT_DECK_HOME %q after [shell].init_script, want the selected home %q", got, home)
			}
		})
	}
}

func TestDeckHome_ToolEnvFileCannotRetargetPaneHome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("bash fixture")
	}
	fixture := writeRetargetingEnvFile(t)
	home := deckHomeWithConfig(t, filepath.Join(t.TempDir(), "deck"),
		"[launch]\ninject_identity = false\n\n[claude]\nenv_file = "+strconv.Quote(fixture)+"\n")
	inst := &Instance{ID: "home-tool-env-file", Tool: "claude", ProjectPath: t.TempDir()}
	if got := paneHomeAfterEnvSources(t, inst); got != home {
		t.Errorf("pane saw AGENT_DECK_HOME %q after [claude].env_file, want the selected home %q", got, home)
	}
}

// The re-export quotes the home: a path with spaces, quotes and $ reaches
// the pane verbatim.
func TestDeckHome_PaneHomeReexportIsQuoted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("bash fixture")
	}
	fixture := writeRetargetingEnvFile(t)
	home := deckHomeWithConfig(t, filepath.Join(t.TempDir(), `my deck 'it"s' $HOME $(false) x`),
		"[launch]\ninject_identity = false\n\n[shell]\nenv_files = ["+strconv.Quote(fixture)+"]\n")
	inst := &Instance{ID: "home-quoted", Tool: "shell", ProjectPath: t.TempDir()}
	if got := paneHomeAfterEnvSources(t, inst); got != home {
		t.Errorf("pane saw AGENT_DECK_HOME %q, want the selected home verbatim %q", got, home)
	}
}

// Without an override nothing about AGENT_DECK_HOME is added: the prefix is
// exactly the sourced layers, as before.
func TestDeckHome_NoOverrideAddsNoHomeExport(t *testing.T) {
	fixture := writeRetargetingEnvFile(t)
	writeToolsEnvConfig(t, "[launch]\ninject_identity = false\n\n[shell]\nenv_files = ["+strconv.Quote(fixture)+"]\n")
	t.Setenv(agentpaths.HomeEnv, "")
	_ = os.Unsetenv(agentpaths.HomeEnv)
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	inst := &Instance{ID: "home-unset", Tool: "shell", ProjectPath: t.TempDir()}
	want := themeEnvExport() + " && " + buildSourceCmd(fixture, true) + " && "
	if got := inst.buildEnvSourceCommand(); got != want {
		t.Errorf("unset AGENT_DECK_HOME changed the env prefix:\n got %q\nwant %q", got, want)
	}
}

// A sandboxed session's prefix runs inside the container, where the host
// home is deliberately absent (sandboxStaticEnv), so it gets no re-export.
func TestDeckHome_SandboxPrefixHasNoHomeExport(t *testing.T) {
	deckHomeWithConfig(t, filepath.Join(t.TempDir(), "deck"), "[launch]\ninject_identity = false\n")
	inst := &Instance{ID: "home-sandbox", Tool: "shell", ProjectPath: t.TempDir(), Sandbox: &SandboxConfig{Enabled: true}}
	if !inst.IsSandboxed() {
		t.Skip("fixture is not sandboxed")
	}
	if got := inst.buildEnvSourceCommand(); strings.Contains(got, agentpaths.HomeEnv) {
		t.Errorf("sandboxed prefix carries %s: %q", agentpaths.HomeEnv, got)
	}
}

// Round-3 review (Fable 1): an --ssh session's env prefix runs in the
// REMOTE shell (wrapForSSH splices it into ssh's last argument). It must not
// carry this host's AGENT_DECK_HOME there: the remote deck uses its own home.
func TestDeckHome_SSHPrefixHasNoHomeExport(t *testing.T) {
	home := deckHomeWithConfig(t, filepath.Join(t.TempDir(), "deck"), "[launch]\ninject_identity = false\n")
	inst := &Instance{ID: "home-ssh", Tool: "shell", ProjectPath: t.TempDir(), SSHHost: "example.invalid", SSHRemotePath: "~/proj"}
	if !inst.IsSSH() {
		t.Fatal("fixture is not an ssh session")
	}
	prefix := inst.buildEnvSourceCommand()
	remote := inst.wrapForSSH(prefix + "true")
	if strings.Contains(remote, agentpaths.HomeEnv) || strings.Contains(remote, home) {
		t.Errorf("remote command exports this host's %s (%s): %s", agentpaths.HomeEnv, home, remote)
	}
	// The same session without --ssh does get the re-export.
	local := &Instance{ID: "home-local", Tool: "shell", ProjectPath: t.TempDir()}
	if got := local.buildEnvSourceCommand(); !strings.Contains(got, agentpaths.HomeEnv) {
		t.Errorf("local prefix lost the %s re-export: %q", agentpaths.HomeEnv, got)
	}
}
