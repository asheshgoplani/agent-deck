package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// leftoverAgent is a fake agent: it shows a composer, records what it reads
// and ends when $LAB/die appears.
const leftoverAgent = `#!/bin/bash
rule='────────────────────────────────────────'
printf '%s\n❯ \n%s\n' "$rule" "$rule"
: > "$LAB/up"
while [ ! -e "$LAB/die" ]; do
  if IFS= read -r -t 1 line; then
    printf '%s\n' "$line" >> "$LAB/got"
    printf '\033[2J\033[H%s\n❯ \n%s\n' "$rule" "$rule"
  fi
done
`

// leftoverCrush is leftoverAgent with the input box of Crush 1.2.1: agent-deck
// types into Crush only when it sees that box.
const leftoverCrush = `#!/bin/bash
text=''
draw() {
  local rest=${text:60} row=2 width=${#text}
  local shown=${text:0:60}
  printf '\033[2J\033[H\n   > %s\n' "${shown:-Ready!}"
  while [ -n "$rest" ]; do
    printf ' ::: %s\n' "${rest:0:60}"
    width=${#rest} row=$((row + 1)) rest=${rest:60}
  done
  printf ' ::: \n ::: \n\n  ▼ NORMAL   tab focus chat • shift+tab mode\033[%d;%dH' "$row" "$((width + 6))"
}
stty -echo -icanon
draw
: > "$LAB/up"
while [ ! -e "$LAB/die" ]; do
  if IFS= read -rsN1 -t 1 key; then
    if [ "$key" = $'\n' ] || [ "$key" = $'\r' ]; then
      printf '%s\n' "$text" >> "$LAB/got"
      text=''
    else
      text+=$key
    fi
    draw
  fi
done
stty sane
printf '\033[2J\033[H'
`

// TestSendPaths_LeftoverShell_RealTmux starts sessions with the real binary,
// ends their agent and sends: whatever shell is left, locally with a program
// in front of it, on the far side of ssh or behind a custom tool, must not
// run the message, and the sender must hear about it. A custom agent that
// still runs, and a tool that is a shell, receive theirs.
func TestSendPaths_LeftoverShell_RealTmux(t *testing.T) {
	for _, bin := range []string{"tmux", "script"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " not available")
		}
	}
	for _, tc := range []struct {
		name  string
		add   []string
		typed string // by hand into the leftover shell
		live  bool   // the agent keeps running
		wants string
	}{
		{name: "sleep in the leftover shell", add: []string{"-c", "claude"}, typed: "sleep 4", wants: "is not running"},
		{name: "ssh", add: []string{"-c", "claude", "--ssh", "box"}},
		{name: "custom tool", add: []string{"-c", "myagent"}, wants: "is not running"},
		{name: "custom tool, sleep in the leftover shell", add: []string{"-c", "myagent"}, typed: "sleep 4", wants: "is not running"},
		{name: "crush", add: []string{"-c", "crush"}, wants: "is not running"},
		{name: "crush, live", add: []string{"-c", "crush"}, live: true},
		{name: "custom tool, live", add: []string{"-c", "myagent"}, live: true},
		{name: "claude, live", add: []string{"-c", "claude"}, live: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Not t.TempDir: a closing shell may still write its history there.
			home, lab, bin := shortTempDir(t, "sh"), t.TempDir(), t.TempDir()
			t.Setenv("TMUX_TMPDIR", shortTempDir(t, "sl"))
			for _, name := range []string{"TMUX", "TMUX_PANE", "AGENTDECK_INSTANCE_ID"} {
				t.Setenv(name, "")
			}
			t.Setenv("HOME", home)
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
			t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
			t.Setenv("AGENTDECK_PROFILE", "default")
			t.Setenv("LAB", lab)
			t.Setenv("SHELL", "/bin/bash")
			t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			session.ClearUserConfigCache()
			t.Cleanup(session.ClearUserConfigCache)
			writeFile(t, filepath.Join(home, ".bashrc"), "PS1='$ '\n", 0o600)
			writeFile(t, filepath.Join(bin, "claude"), leftoverAgent, 0o700)
			writeFile(t, filepath.Join(bin, "crush"), leftoverCrush, 0o700)
			writeFile(t, filepath.Join(bin, "myagent-bin"), leftoverAgent, 0o700)
			remoteTerminal := "#!/bin/bash\nscript -qec \"${@: -1}\" /dev/null\n"
			if runtime.GOOS == "darwin" {
				remoteTerminal = "#!/bin/bash\nscript -q /dev/null /bin/bash -c \"${@: -1}\"\n"
			}
			// Like ssh: the remote command gets a terminal of its own.
			writeFile(t, filepath.Join(bin, "ssh"), remoteTerminal, 0o700)
			if err := os.MkdirAll(filepath.Join(home, ".agent-deck"), 0o700); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(home, ".agent-deck", "config.toml"), fmt.Sprintf(`
[shell]
exit_to_shell = true
[claude]
command = %q
[tools.myagent]
command = "bash -c 'myagent-bin; exec $SHELL -i'"
`, filepath.Join(bin, "claude")), 0o600)
			t.Cleanup(func() { _ = exec.Command("tmux", "kill-server").Run() })

			proj := t.TempDir()
			deck := func(args ...string) (string, int) {
				stdout, stderr, code := runAgentDeck(t, home, args...)
				return stdout + stderr, code
			}
			if out, code := deck(append(append([]string{"add", "-t", "s1"}, tc.add...), proj)...); code != 0 {
				t.Fatalf("add: %s", out)
			}
			out, code := deck("session", "start", "s1")
			if code != 0 {
				t.Fatalf("start: %s", out)
			}
			if tc.name == "ssh" && !strings.Contains(out, "exit_to_shell does not apply over ssh") {
				t.Errorf("start does not warn: %s", out)
			}
			wait := func(what string, done func() bool) {
				t.Helper()
				for deadline := time.Now().Add(20 * time.Second); !done(); time.Sleep(50 * time.Millisecond) {
					if time.Now().After(deadline) {
						screen, _ := exec.Command("tmux", "list-panes", "-a", "-F", "#{session_name} #{pane_current_command} #{pane_start_command}").CombinedOutput()
						t.Fatalf("no %s:\n%s", what, screen)
					}
				}
			}
			exists := func(name string) bool { _, err := os.Stat(filepath.Join(lab, name)); return err == nil }
			wait("agent", func() bool { return exists("up") })
			pane := func() string {
				names, _ := exec.Command("tmux", "list-sessions", "-F", "#{session_name}").Output()
				return strings.TrimSpace(strings.SplitN(string(names), "\n", 2)[0])
			}
			if !tc.live {
				if err := os.WriteFile(filepath.Join(lab, "die"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
				time.Sleep(2500 * time.Millisecond) // the agent polls once a second
				if tc.typed != "" {
					if err := exec.Command("tmux", "send-keys", "-t", pane(), tc.typed, "Enter").Run(); err != nil {
						t.Fatal(err)
					}
					time.Sleep(500 * time.Millisecond)
				}
			}
			// doctor names the session before anyone loses a message.
			report, _ := deck("doctor", "--json")
			// Over ssh the session has ended with its agent.
			want := !tc.live && tc.name != "ssh"
			if listed := strings.Contains(report, `"refused_sends"`); listed != want {
				t.Errorf("doctor lists the session: %v, want %v: %s", listed, want, report)
			}
			marker := filepath.Join(lab, "executed")
			out, code = deck("session", "send", "--no-wait", "--no-tag", "s1", "touch "+marker)
			if tc.live {
				// The fake shows no working state, so the send may end
				// unconfirmed. What counts is that the agent got it.
				if strings.Contains(out, "is not running") || strings.Contains(out, "no keys typed") {
					t.Fatalf("a live agent was refused: exit %d, %s", code, out)
				}
				wait("message in the agent", func() bool {
					got, _ := os.ReadFile(filepath.Join(lab, "got"))
					return strings.Contains(string(got), "touch "+marker)
				})
				return
			}
			// Past the end of the sleep, when the shell reads what was typed.
			time.Sleep(4500 * time.Millisecond)
			if exists("executed") {
				t.Fatalf("the message ran as a command: exit %d, %s", code, out)
			}
			if code == 0 || !strings.Contains(out, tc.wants) {
				t.Errorf("exit %d, want a refusal with %q: %s", code, tc.wants, out)
			}
		})
	}
}
