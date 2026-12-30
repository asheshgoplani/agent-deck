package harness

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Exercise the installed command surface independently of private session
// and CLI seams. The pane stand-in can only report a running process.
func TestSwitchAccountMovedConfig(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses Linux process environment inspection")
	}
	bin, err := buildAgentDeck()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	old, next := filepath.Join(home, "old"), filepath.Join(home, "next")
	for _, dir := range []string{old, next, filepath.Join(home, ".agent-deck")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(home, name), []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	configure := func(dir string) {
		write(".agent-deck/config.toml", fmt.Sprintf("[profiles.work.claude]\nconfig_dir = %q\n", dir))
	}
	configure(old)
	write("tmux", "#!/bin/sh\nexit 1\n")
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Dir = home
		cmd.Env = []string{"HOME=" + home, "PATH=" + home + ":" + os.Getenv("PATH"), "AGENTDECK_SKIP_UPDATE_CHECK=1", "NO_COLOR=1"}
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v: %v, %s", args, err, out)
		}
		return string(out)
	}
	var row struct{ ID string }
	if err := json.Unmarshal([]byte(run("add", "-t", "worker", "-c", "claude", "--no-parent", "--json", home)), &row); err != nil || row.ID == "" {
		t.Fatalf("add: %v", err)
	}
	run("session", "set", row.ID, "account", "work")
	pane := exec.Command("sleep", "60")
	pane.Args[0] = "claude"
	pane.Env = []string{"AGENTDECK_INSTANCE_ID=" + row.ID, "CLAUDE_CONFIG_DIR=" + old}
	if err := pane.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pane.Process.Kill(); _ = pane.Wait() }()
	write("tmux", fmt.Sprintf("#!/bin/sh\ncase \"$*\" in *has-session*) exit 0;; *list-panes*) echo %d;; *) exit 1;; esac\n", pane.Process.Pid))
	configure(next)
	got := run("session", "switch-account", row.ID, "work", "--no-restart")
	if strings.Contains(got, "no-op") || !strings.Contains(got, next) {
		t.Fatalf("expected moved config warning naming %s, got %s", next, got)
	}
}
