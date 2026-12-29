package tmux

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
)

func TestSeparateDeckPanes(t *testing.T) {
	requireTmux(t)
	dir, err := os.MkdirTemp("/tmp", "adh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("TMUX_TMPDIR", dir)
	t.Setenv("TMUX", "")
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "xdg"))
	var first string
	for _, suffix := range []string{"my deck 'one';", "second"} {
		home := filepath.Join(dir, suffix)
		t.Setenv(agentpaths.HomeEnv, home)
		if err := agentpaths.PrepareHome(true); err != nil {
			t.Fatal(err)
		}
		socket := agentpaths.HomeSocket()
		if socket == first || len(fmt.Sprintf("%s/tmux-%d/%s", dir, os.Getuid(), socket)) >= 104 {
			t.Fatal("socket collision or too long")
		}
		first = socket
		s := &Session{Name: "separate", SocketName: socket, LaunchAs: "direct"}
		bin, args := s.startCommandSpec(dir, "exec sleep 30")
		if out, err := exec.Command(bin, args...).CombinedOutput(); err != nil {
			t.Fatalf("new-session %v %s", err, out)
		}
		t.Cleanup(func() { _ = exec.Command("tmux", "-L", socket, "kill-session", "-t", "separate").Run() })
		if err := s.RespawnPane("exec sleep 30"); err != nil {
			t.Fatal(err)
		}
		if err := s.NewShellWindow(dir); err != nil {
			t.Fatal(err)
		}
		if err := s.SplitShellPane(""); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat("/proc/self/environ"); err != nil {
			continue
		}
		out, err := exec.Command("tmux", "-L", socket, "list-panes", "-s", "-t", s.Name, "-F", "#{pane_pid}").Output()
		if err != nil || len(strings.Fields(string(out))) != 3 {
			t.Fatalf("panes %v %s", err, out)
		}
		for _, pid := range strings.Fields(string(out)) {
			deadline := time.Now().Add(3 * time.Second)
			for {
				data, _ := os.ReadFile("/proc/" + pid + "/environ")
				if strings.Contains(string(data), "AGENT_DECK_HOME="+os.Getenv(agentpaths.HomeEnv)+"\x00") && strings.Contains(string(data), "XDG_CONFIG_HOME="+filepath.Join(dir, "xdg")+"\x00") {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("pane lost its deck or XDG directory")
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
	}
}
