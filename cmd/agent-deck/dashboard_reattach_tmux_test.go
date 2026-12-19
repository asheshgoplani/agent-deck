package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The host lifecycle against a real tmux, on a private TMUX_TMPDIR so the
// agent-deck-ui socket lives in the test's temp dir (#3253): create the
// host, see it, lose a creation race without losing the dashboard, and get
// the neutral options (no prefix, no status line) on the host server.
func TestDashboardHostLifecycle_RealTmux(t *testing.T) {
	tmuxBin, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not installed")
	}
	tmpdir, err := os.MkdirTemp("", "adui")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpdir) })
	t.Setenv("TMUX_TMPDIR", tmpdir)
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")
	socket := filepath.Join(tmpdir, fmt.Sprintf("tmux-%d", os.Getuid()), dashboardHostSocket)
	tmuxAt := func(args ...string) (string, error) {
		cmd := exec.Command(tmuxBin, append([]string{"-S", socket}, args...)...)
		cmd.Env = append(os.Environ(), "TMUX=", "TMUX_PANE=")
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	t.Cleanup(func() { _, _ = tmuxAt("kill-session", "-t", "=deck-lifecycle") })

	name := "deck-lifecycle"
	if dashboardHostExists(tmuxBin, name) {
		t.Fatal("host exists before it was created")
	}
	if err := createDashboardHost(tmuxBin, name, "lifecycle", "/bin/sh", []string{"-c", "sleep 60"}); err != nil {
		t.Fatalf("createDashboardHost: %v", err)
	}
	if !dashboardHostExists(tmuxBin, name) {
		t.Fatal("host not found after create")
	}
	if _, err := os.Stat(socket); err != nil {
		t.Fatalf("host server is not on the private %s socket: %v", dashboardHostSocket, err)
	}
	// A second terminal racing the first: its create fails as a duplicate,
	// the dashboard is still there to attach to, and only one exists.
	if err := createDashboardHost(tmuxBin, name, "lifecycle", "/bin/sh", []string{"-c", "sleep 60"}); err == nil {
		t.Fatal("second create succeeded; want a duplicate-session failure")
	}
	if !dashboardHostExists(tmuxBin, name) {
		t.Fatal("host gone after a lost creation race")
	}
	if out, _ := tmuxAt("list-sessions", "-F", "#{session_name}"); out != name {
		t.Fatalf("sessions on host server = %q, want exactly %q", out, name)
	}
	for opt, want := range map[string]string{"prefix": "None", "prefix2": "None", "status": "off"} {
		out, err := tmuxAt("show-options", "-gv", opt)
		if err != nil || out != want {
			t.Errorf("host option %s = %q (err %v), want %q", opt, out, err, want)
		}
	}
	if out, _ := tmuxAt("list-panes", "-t", "="+name, "-F", "#{pane_current_command}"); !strings.Contains(out, "sh") && !strings.Contains(out, "sleep") {
		t.Errorf("host pane runs %q, want the given command", out)
	}
}
