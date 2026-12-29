package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// TestSendPaths_ExitedAgentShellGetsNothing_RealTmux drives the real binary
// against a pane whose Claude has exited: its last screen is still up and
// an interactive shell runs below it. No command may type into that shell,
// and each must tell its caller.
func TestSendPaths_ExitedAgentShellGetsNothing_RealTmux(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	home := t.TempDir()
	t.Setenv("TMUX_TMPDIR", shortTempDir(t, "sx"))
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("AGENTDECK_PROFILE", "default")
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	st, err := session.NewStorageWithProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	inst := session.NewInstanceWithTool("gone", home, "claude")
	if err := st.SaveWithGroups([]*session.Instance{inst}, nil); err != nil {
		t.Fatal(err)
	}
	pane := inst.GetTmuxSession().Name
	frame := filepath.Join(home, "frame.txt")
	rule := strings.Repeat("─", 40)
	if err := os.WriteFile(frame, []byte(rule+"\n❯ \n"+rule+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	start := exec.Command("tmux", "-f", "/dev/null", "new-session", "-d", "-s", pane, "-x", "120", "-y", "30",
		"sh", "-c", fmt.Sprintf("cat %q; exec sh -i", frame))
	// macOS's sh resets an inherited PS1; its startup file sets it.
	rc := filepath.Join(home, "rc")
	if err := os.WriteFile(rc, []byte("PS1='$ '\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	start.Env = append(os.Environ(), "ENV="+rc)
	if out, err := start.CombinedOutput(); err != nil {
		t.Fatalf("start tmux: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("tmux", "kill-server").Run() })
	screen := func() string {
		out, _ := exec.Command("tmux", "capture-pane", "-p", "-t", pane).Output()
		return string(out)
	}
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(screen(), "\n$"); time.Sleep(25 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("shell never came up:\n%s", screen())
		}
	}
	before := screen()

	marker := filepath.Join(home, "executed")
	msg := fmt.Sprintf("touch %q", marker)
	for _, tc := range []struct {
		name  string
		args  []string
		wants []string
	}{
		{"send --no-wait", []string{"session", "send", "--no-wait", "--no-tag", "--json", "--", inst.ID, msg}, []string{`"delivery": "composer_blocked"`, "is not running", `"composer_residue": "none"`}},
		{"send, chat bridge flags", []string{"session", "send", "--no-wait", "--require-input-prompt", "--source", "channel:x", "--no-tag", "--json", "--", inst.ID, msg}, []string{"is not running"}},
		{"send --draft", []string{"session", "send", "--draft", "--json", "--", inst.ID, msg + "\n"}, []string{"is not running", `"untyped": true`}},
		{"slash command", []string{"session", "command", inst.ID, "--json", "/compact"}, nil},
	} {
		stdout, stderr, code := runAgentDeck(t, home, tc.args...)
		if code == 0 {
			t.Errorf("%s: exit 0, want a refusal: %s%s", tc.name, stdout, stderr)
		}
		for _, want := range tc.wants {
			if !strings.Contains(stdout+stderr, want) {
				t.Errorf("%s: output lacks %q:\n%s%s", tc.name, want, stdout, stderr)
			}
		}
		// A queued message of the same kind is kept for another try.
		if strings.HasPrefix(tc.name, "send --no-wait") {
			var result map[string]interface{}
			if err := json.Unmarshal([]byte(stdout), &result); err != nil {
				t.Errorf("%s: %v in %q", tc.name, err, stdout)
			} else if got, _ := classifyChild(result, code); got != childNotSent {
				t.Errorf("%s: the queue reads %v, want childNotSent (retry)", tc.name, got)
			}
		}
		time.Sleep(300 * time.Millisecond)
		if _, err := os.Stat(marker); err == nil {
			t.Fatalf("%s: the message ran as a command in the shell", tc.name)
		}
		if after := screen(); after != before {
			t.Fatalf("%s: something was typed:\n%s", tc.name, after)
		}
	}
}
