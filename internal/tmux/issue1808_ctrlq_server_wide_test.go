package tmux

import (
	"os/exec"
	"strings"
	"testing"
)

// Regression for #1808: tmux key bindings live on the SERVER (one per socket).
// The Ctrl+Q detach guard used to name the one session that last ran Start(),
// so every other session on the socket swallowed Ctrl+Q instead of detaching.
// The guard must evaluate true for every agentdeck session sharing the socket
// and false for foreign sessions, and the binding Start installs must not be
// tied to any one of them.
func TestRegression_Issue1808_CtrlQGuardCoversEverySessionOnSocket(t *testing.T) {
	requireTmux(t)
	socket, _ := makeIsolatedServer(t)
	ctl := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("tmux", append([]string{"-L", socket}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("tmux %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	started := []string{SessionPrefix + "alpha_1111", SessionPrefix + "beta_2222", SessionPrefix + "gamma_3333"}
	for _, name := range started {
		s := &Session{Name: name, SocketName: socket, WorkDir: t.TempDir(), RunCommandAsInitialProcess: true}
		if err := s.Start("sleep 300"); err != nil {
			t.Fatalf("Start %s: %v", name, err)
		}
		t.Cleanup(func() { _ = s.Kill() })
	}
	ctl("new-session", "-d", "-s", "user-own-session", "-x", "80", "-y", "24", "sleep", "300")

	want := map[string]bool{"user-own-session": false}
	for _, name := range started {
		want[name] = true
	}
	format := ctrlQDetachIfShellFormat()
	for name, wantTrue := range want {
		got := ctl("display-message", "-p", "-t", name+":", format)
		truthy := got != "" && got != "0"
		if truthy != wantTrue {
			t.Errorf("Ctrl+Q guard for session %q evaluates to %q, want true=%v", name, got, wantTrue)
		}
	}

	keys := ctl("list-keys", "-T", "root", "C-q")
	for name := range want {
		if strings.Contains(keys, name) {
			t.Errorf("Ctrl+Q binding names session %q; it must be socket-wide:\n%s", name, keys)
		}
	}
	if !strings.Contains(keys, "detach-client") {
		t.Errorf("Ctrl+Q binding does not detach:\n%s", keys)
	}
}
