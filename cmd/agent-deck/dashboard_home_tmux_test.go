package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
)

// A custom deck's hosted dashboard is attached to only when the running
// host session was started for this home and this profile. Against a real
// tmux on a private TMUX_TMPDIR: a session it created itself passes; a
// session of the same name that carries another home, another profile or no
// identity at all is refused, so the caller opens a plain dashboard instead.
func TestDashboardHostIdentity_RealTmux(t *testing.T) {
	tmuxBin, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not installed")
	}
	tmpdir, err := os.MkdirTemp("", "aduih")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpdir) })
	t.Setenv("TMUX_TMPDIR", tmpdir)
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")
	home := filepath.Join(t.TempDir(), "deck home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(agentpaths.HomeEnv, home)

	socket := filepath.Join(tmpdir, fmt.Sprintf("tmux-%d", os.Getuid()), dashboardHostSocketName())
	tmuxAt := func(args ...string) (string, error) {
		cmd := exec.Command(tmuxBin, append([]string{"-S", socket}, args...)...)
		cmd.Env = append(os.Environ(), "TMUX=", "TMUX_PANE=")
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	name, bare := dashboardHostName("work"), dashboardHostName("bare")
	t.Cleanup(func() {
		for _, n := range []string{name, bare} {
			_, _ = tmuxAt("kill-session", "-t", "="+n)
		}
	})

	if err := createDashboardHost(tmuxBin, name, "work", "/bin/sh", []string{"-c", "sleep 60"}); err != nil {
		t.Fatalf("createDashboardHost: %v", err)
	}
	if _, err := os.Stat(socket); err != nil {
		t.Fatalf("host server is not on the custom home's socket %s: %v", dashboardHostSocketName(), err)
	}
	if !dashboardHostIdentityOK(tmuxBin, name, "work") {
		t.Fatal("own host session refused")
	}
	if dashboardHostIdentityOK(tmuxBin, name, "other") {
		t.Error("host session of profile work accepted for profile other")
	}
	if !dashboardHostReady(tmuxBin, name, "work", "work", nil) {
		t.Error("existing own host session not reattached")
	}

	// Same name, another home recorded on it.
	if out, err := tmuxAt("set-option", "-t", "="+name+":", dashboardHostHomeOption, "/tmp/other-home"); err != nil {
		t.Fatalf("set-option: %v %s", err, out)
	}
	if dashboardHostIdentityOK(tmuxBin, name, "work") {
		t.Error("host session of another home accepted")
	}
	if dashboardHostReady(tmuxBin, name, "work", "work", nil) {
		t.Error("reattach to another home's host session; want a refusal")
	}

	// Same name, no identity at all (started by something else).
	if out, err := tmuxAt("new-session", "-d", "-s", bare, "sleep", "60"); err != nil {
		t.Fatalf("new-session: %v %s", err, out)
	}
	if dashboardHostIdentityOK(tmuxBin, bare, "bare") {
		t.Error("host session without a recorded identity accepted")
	}
	if dashboardHostReady(tmuxBin, bare, "bare", "bare", nil) {
		t.Error("reattach to a host session without identity; want a refusal")
	}
}
