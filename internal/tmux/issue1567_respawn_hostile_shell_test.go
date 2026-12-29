package tmux

import (
	"os/exec"
	"testing"
)

// Regression for #1567: tmux delivered a single trailing string command
// through the server default-shell ($SHELL -c), which killed fast-TTY-acquiring
// tools (Hermes died in <100ms). The initial spawn was fixed to pass argv
// tokens; RespawnPane (session restart) must do the same, or a restarted
// session dies under the very same default-shell. A hostile default-shell
// (false(1)) makes any default-shell-routed spawn die deterministically.
func TestRegression_Issue1567_RespawnPaneSurvivesHostileShell(t *testing.T) {
	socket := hostileShellServer(t)

	// The victim is created through argv tokens, so the hostile shell does not
	// touch it; only the respawn below is under test.
	if out, err := exec.Command("tmux", "-L", socket, "new-session",
		"-d", "-s", "victim", "bash", "-c", "sleep 100").CombinedOutput(); err != nil {
		t.Fatalf("create victim session: %v: %s", err, out)
	}

	s := &Session{Name: "victim", SocketName: socket}
	t.Cleanup(s.stopEscalation)
	if err := s.RespawnPane("sleep 30"); err != nil {
		t.Fatalf("RespawnPane: %v", err)
	}

	if !sessionAlive(t, socket, "victim") {
		t.Fatal("pane respawned via RespawnPane died under a hostile default-shell: " +
			"the restart command is routed through the server default-shell instead of " +
			"being delivered as argv tokens (#1567)")
	}
}
