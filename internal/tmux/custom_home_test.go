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
		if out, err := newSessionSpawnCommand(socket, bin, args...).CombinedOutput(); err != nil {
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

func TestSeparateDeckServerEnvironment(t *testing.T) {
	requireTmux(t)
	for _, first := range []string{"ordinary", "separate", "external"} {
		t.Run(first, func(t *testing.T) {
			dir, err := os.MkdirTemp("/tmp", "adh")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			t.Setenv("TMUX_TMPDIR", dir)
			t.Setenv("TMUX", "")
			t.Setenv("HOME", dir)
			home := filepath.Join(dir, "other")
			if first == "external" {
				t.Setenv(agentpaths.HomeEnv, home)
				if err := exec.Command("tmux", "-L", "probe", "new-session", "-d", "-s", "outside", "sleep 30").Run(); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = exec.Command("tmux", "-L", "probe", "kill-session", "-t", "outside").Run() })
			}
			order := []string{"ordinary", "separate"}
			if first == "separate" {
				order[0], order[1] = order[1], order[0]
			}
			// Force both clients onto one isolated server to test inheritance independently of socket routing.
			for _, name := range order {
				value := ""
				if name == "separate" {
					value = home
				}
				t.Setenv(agentpaths.HomeEnv, value)
				s := &Session{Name: name, SocketName: "probe", LaunchAs: "direct"}
				bin, args := s.startCommandSpec(dir, "exec sleep 30")
				if out, err := newSessionSpawnCommand("probe", bin, args...).CombinedOutput(); err != nil {
					t.Fatalf("start %v %s", err, out)
				}
				t.Cleanup(func() { _ = exec.Command("tmux", "-L", "probe", "kill-session", "-t", s.Name).Run() })
			}
			if first == "external" {
				ordinary := &Session{Name: "ordinary", SocketName: "probe"}
				if err := ordinary.RespawnPane("exec sleep 30"); err != nil {
					t.Fatal(err)
				}
			}
			if err := exec.Command("tmux", "-L", "probe", "show-environment", "-g", agentpaths.HomeEnv).Run(); err == nil && first != "external" {
				t.Error("server inherited separate home")
			}
			for _, name := range order {
				out, err := exec.Command("tmux", "-L", "probe", "display-message", "-p", "-t", name, "#{AGENT_DECK_HOME}").Output()
				want := ""
				if name == "separate" {
					want = home
				}
				if err != nil || strings.TrimSpace(string(out)) != want {
					t.Errorf("%s sees wrong home %q (%v)", name, out, err)
				}
			}
		})
	}
}

func TestSeparateDeckUnsetInPane(t *testing.T) {
	t.Setenv(agentpaths.HomeEnv, t.TempDir())
	socket := agentpaths.HomeSocket()
	t.Setenv("TMUX", "/tmp/tmux-1000/"+socket+",123,0")
	t.Setenv(agentpaths.HomeEnv, "")
	args := tmuxArgs("", "list-sessions")
	if strings.Join(args, " ") != "-u -L default list-sessions" {
		t.Fatalf("ordinary command still targets separate server: %v", args)
	}
}
