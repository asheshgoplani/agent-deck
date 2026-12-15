package tmux

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
)

// envHas reports whether env sets name.
func envHas(env []string, name string) bool {
	return slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, name+"=") })
}

// A client that may start a SHARED server ([tmux] socket_name or
// --tmux-socket naming a socket other than the home's own) must not carry
// AGENT_DECK_HOME: the server would keep it in its global environment and
// hand it to the default deck's panes, which pass no -e. The custom deck's
// own pane still gets the home through new-session -e.
func TestDeckHome_SharedSocketSpawnEnvDropsHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AGENT_DECK_HOME", home)

	for _, socket := range []string{"adh-shared-env", ""} {
		cmd := newSessionSpawnCommand(socket, "tmux", "new-session", "-d")
		env := cmd.Env
		if env == nil {
			env = os.Environ()
		}
		if envHas(env, agentpaths.HomeEnv) {
			t.Errorf("spawn env on shared socket %q carries %s; a server it starts would hand it to other decks' panes", socket, agentpaths.HomeEnv)
		}
	}

	// The home's own socket keeps it: its server serves only this deck and
	// hands the home to panes also on a tmux without -e.
	cmd := newSessionSpawnCommand(dedicatedSocket(t), "tmux", "new-session", "-d")
	env := cmd.Env
	if env == nil {
		env = os.Environ()
	}
	if !envHas(env, agentpaths.HomeEnv) {
		t.Errorf("spawn env on the dedicated socket lost %s", agentpaths.HomeEnv)
	}
}

// Without an override the spawn env is exactly what it was (nil: inherit).
func TestDeckHome_UnsetSpawnEnvUnchanged(t *testing.T) {
	t.Setenv("AGENT_DECK_HOME", "")
	t.Setenv("CLAUDE_JOB_DIR", "")
	os.Unsetenv("CLAUDE_JOB_DIR")
	if env := newSessionSpawnCommand("adh-unset-env", "tmux", "new-session").Env; env != nil {
		t.Errorf("spawn env without override = %d entries, want nil (inherit)", len(env))
	}
}

// A transient service on a shared socket must not get
// --setenv=AGENT_DECK_HOME either: the server the unit starts would keep it.
func TestDeckHome_SystemdRunServiceSharedSocketNoSetenv(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AGENT_DECK_HOME", home)
	fakeSystemdRun(t, "255")
	const socket = "adh-svc-shared"
	fakeSocketTmux(t, socket, "3.4")
	s := &Session{Name: "agentdeck_svcshared", SocketName: socket, LaunchAs: "service"}
	_, args := s.startCommandSpec("/tmp", "")
	for _, a := range args {
		if strings.HasPrefix(a, "--setenv="+agentpaths.HomeEnv+"=") {
			t.Errorf("service argv on shared socket = %q, want no --setenv=%s", args, agentpaths.HomeEnv)
		}
	}
	if v, ok := envValueAfterE(args, agentpaths.HomeEnv); !ok || v != home {
		t.Errorf("service argv %s -e token = %q (found %v), want %q", agentpaths.HomeEnv, v, ok, home)
	}
}

// Real tmux on a private -L socket: a custom deck that starts a shared
// server leaves no AGENT_DECK_HOME in its global environment, while its own
// pane has the home.
func TestDeckHome_RealTmuxSharedServerGlobalEnvHasNoHome(t *testing.T) {
	skipIfNoTmuxBinary(t)
	if !SupportsLaunchEnv() {
		t.Skip("tmux without new-session -e")
	}
	socket := fmt.Sprintf("adhs%x", sha256.Sum256([]byte(t.Name()+time.Now().String())))[:14]
	home := filepath.Join(t.TempDir(), "deck")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_DECK_HOME", home)

	marker := filepath.Join(t.TempDir(), "env.out")
	s := &Session{
		Name:                       "agentdeck_adh_shared",
		DisplayName:                "shared",
		SocketName:                 socket,
		WorkDir:                    t.TempDir(),
		LaunchAs:                   "direct",
		RunCommandAsInitialProcess: true,
	}
	if err := s.Start("/bin/sh -c 'echo \"home=${AGENT_DECK_HOME-unset}\" > " + marker + "; sleep 30'"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = s.Kill() })

	deadline := time.Now().Add(5 * time.Second)
	var got string
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(marker); err == nil && strings.TrimSpace(string(data)) != "" {
			got = strings.TrimSpace(string(data))
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got != "home="+home {
		t.Errorf("pane env = %q, want home=%s", got, home)
	}
	out, _ := exec.Command("tmux", "-L", socket, "show-environment", "-g", agentpaths.HomeEnv).CombinedOutput()
	if strings.HasPrefix(strings.TrimSpace(string(out)), agentpaths.HomeEnv+"=") {
		t.Errorf("shared server's global env carries the custom home: %s", out)
	}
}
