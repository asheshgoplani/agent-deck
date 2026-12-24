package tmux

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestPromptShell(t *testing.T) {
	for _, tc := range []struct{ argv, want string }{
		{"sh", "sh"}, {"-zsh", "zsh"}, {"/bin/bash -i", "bash"}, {"bash -il", "bash"},
		{"bash --norc -i", "bash"}, {"bash --rcfile /tmp/rc -i", "bash"}, {"bash -o vi -i", "bash"},
		{"bash -eo pipefail", "bash"}, {"sh -s one two", "sh"}, {"bash -is one", "bash"},
		{"fish -C start", "fish"}, {"pwsh -NoLogo", "pwsh"}, {"bash -", "bash"},
		{"bash -c claude", ""}, {"/bin/zsh -il -c claude", ""}, {"bash -lic claude", ""},
		{"fish --command=claude", ""}, {"nu --commands claude", ""}, {"bash run.sh", ""},
		{"bash -i run.sh", ""}, {"bash -- run.sh", ""}, {"bash -e run.sh", ""},
		{"pwsh -File run.ps1", ""}, {"pwsh -Command claude", ""}, {"claude", ""}, {"docker exec -it x bash", ""}, {"", ""},
		{"busybox sh", "sh"}, {"busybox sh run.sh", ""}, {"busybox", ""},
		{"sudo -i", "sudo"}, {"sudo -u bob -s", "sudo"}, {"sudo -iu bob", "sudo"}, {"sudo bash", "bash"},
		{"sudo -E FOO=1 zsh -i", "zsh"}, {"doas -s", "doas"}, {"su", "su"}, {"su - bob", "su"},
		{"sudo claude", ""}, {"sudo -u bob claude", ""}, {"sudo -iu bob claude", ""}, {"sudo -H -- claude", ""},
		{"sudo -u bash claude", ""}, {"sudo bash -c claude", ""}, {"sudo -l", ""}, {"su - bob -c claude", ""},
		{"ssh -t box claude", ""}, {"env claude", ""}, {"node /x/claude/cli.js", ""},
	} {
		if got := promptShell(strings.Fields(tc.argv)); got != tc.want {
			t.Errorf("promptShell(%q) = %q, want %q", tc.argv, got, tc.want)
		}
	}
}

// The test binary doubles as the fake program: started under any name, it
// says UP and stays in front.
func init() {
	if os.Getenv("FG_FAKE_AGENT") == "1" {
		if os.Getenv("FG_FAKE_TTY") != "" {
			// Its input is a pipe, so it opens the terminal for the keys.
			if _, err := os.Open("/dev/tty"); err != nil {
				fmt.Println(err)
			}
		}
		fmt.Println("UP")
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
}

// TestForegroundShell_RealTmux: only a shell at its prompt with no agent in
// the foreground is reported. Every way an agent can be running is not,
// also one this host cannot name.
func TestForegroundShell_RealTmux(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix tmux test")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	bin := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	claude := filepath.Join(bin, "claude")
	if err := os.Symlink(self, claude); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FG_FAKE_AGENT", "1")
	for _, name := range []string{"kimi", "my-launcher", "docker", "nerdctl", "ssh", "nano", "pip", "claude-usage", "agent.bin"} {
		if err := os.Symlink(claude, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	script := filepath.Join(bin, "start.sh")
	if err := os.WriteFile(script, []byte("#!/bin/bash\n"+filepath.Join(bin, "my-launcher")+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	rc := filepath.Join(bin, "rc")
	if err := os.WriteFile(rc, []byte("set +m\n"+claude+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rcOther, rcDone := filepath.Join(bin, "rc-other"), filepath.Join(bin, "rc-done")
	rcHelper, rcBoth := filepath.Join(bin, "rc-helper"), filepath.Join(bin, "rc-both")
	for path, body := range map[string]string{rcOther: filepath.Join(bin, "my-launcher") + "\n", rcDone: "PS1='bash$ '\necho UP\n",
		rcHelper: "sleep 30 &\nsleep 31 > >(cat) &\necho UP\n", rcBoth: "sleep 30 &\n" + filepath.Join(bin, "my-launcher") + "\n"} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rcTTY, rcStopped, rcNamed := filepath.Join(bin, "rc-tty"), filepath.Join(bin, "rc-stopped"), filepath.Join(bin, "rc-named")
	rcPipe, rcKnownPipe, rcNull := filepath.Join(bin, "rc-pipe"), filepath.Join(bin, "rc-known-pipe"), filepath.Join(bin, "rc-null")
	rcTrap, launcher := filepath.Join(bin, "rc-trap"), filepath.Join(bin, "work")
	if err := os.WriteFile(launcher, []byte("#!/bin/bash\n"+claude+"\ntrue\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{
		rcTrap:      "trap '' INT\n" + claude + "\n",
		rcTTY:       "sleep 30 </dev/tty &\necho UP\n",
		rcStopped:   "sleep 30 </dev/tty & kill -STOP $!\necho UP\n",
		rcNamed:     claude + " >/dev/null &\necho UP\n",
		rcPipe:      "true | FG_FAKE_TTY=1 " + filepath.Join(bin, "my-launcher") + "\n",
		rcKnownPipe: "true | FG_FAKE_TTY=1 " + claude + "\n",
		rcNull:      "FG_FAKE_TTY=1 " + claude + " </dev/null\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Like sudo or script: the agent is its child, in a session of its own
	// on another terminal.
	host := "#!/bin/bash\nscript -qec \"$1\" /dev/null\n"
	if runtime.GOOS == "darwin" {
		host = "#!/bin/bash\nscript -q /dev/null \"$1\"\n"
	}
	if err := os.WriteFile(filepath.Join(bin, "host"), []byte(host), 0o700); err != nil {
		t.Fatal(err)
	}
	leftover := []string{"bash", "-c", "exec bash --norc -i"}
	python, _ := exec.LookPath("python3")
	for i, tc := range []struct {
		name, family string
		argv         []string
		keys         string // typed into the pane after it started
		want         string
	}{
		{"agent alone", "claude", []string{claude}, "", ""},
		{"agent under a -c wrapper", "claude", []string{"bash", "-c", claude + "; exec bash -i"}, "", ""},
		{"agent under a launch shell", "claude", []string{"bash", "--norc", "-i", "-c", claude + "; true"}, "", ""},
		{"agent typed at a prompt", "claude", []string{"bash", "--norc", "-i"}, claude, ""},
		{"agent without job control", "claude", []string{"bash", "--norc", "-i"}, "set +m; " + claude, ""},
		{"agent without job control, by name", "kimi", []string{"bash", "--norc", "-i"}, "set +m; " + filepath.Join(bin, "kimi"), ""},
		{"agent from a startup file", "claude", []string{"bash", "--rcfile", rc, "-i"}, "", ""},
		{"unknown name from a startup file", "claude", []string{"bash", "--rcfile", rcOther, "-i"}, "", ""},
		{"exited, back at the prompt of a startup file", "claude", []string{"bash", "--rcfile", rcDone, "-i"}, "", "bash"},
		{"exited, startup file left a helper running", "claude", []string{"bash", "--rcfile", rcHelper, "-i"}, "", "bash"},
		{"exited, helper reads the terminal", "claude", []string{"bash", "--rcfile", rcTTY, "-i"}, "", "bash"},
		{"exited, helper is stopped", "claude", []string{"bash", "--rcfile", rcStopped, "-i"}, "", "bash"},
		{"exited, helper has the agent's name", "claude", []string{"bash", "--rcfile", rcNamed, "-i"}, "", "bash"},
		{"unknown name behind a pipe", "claude", []string{"bash", "--rcfile", rcPipe, "-i"}, "", ""},
		{"known name behind a pipe", "claude", []string{"bash", "--rcfile", rcKnownPipe, "-i"}, "", ""},
		{"known name without the terminal as input", "claude", []string{"bash", "--rcfile", rcNull, "-i"}, "", ""},
		{"exited, agent by hand in a container", "claude", leftover, filepath.Join(bin, "docker") + " exec -it box claude", ""},
		{"exited, other program by hand in a container", "claude", leftover, filepath.Join(bin, "docker") + " exec -it box top", "bash"},
		{"exited, shell by hand in a container named like it", "claude", leftover, filepath.Join(bin, "docker") + " exec -it claude bash", "bash"},
		{"exited, shell by hand on a host named like it", "claude", leftover, filepath.Join(bin, "ssh") + " claude", "bash"},
		{"custom:docker exited, shell by hand in a container", "custom", leftover, filepath.Join(bin, "docker") + " exec -it web bash", "bash"},
		{"custom:nerdctl exited, shell by hand in a container", "custom", leftover, filepath.Join(bin, "nerdctl") + " exec -it web bash", "bash"},
		{"custom:docker live", "custom", []string{"bash", "-c", filepath.Join(bin, "docker") + " exec -it web claude; exec bash --norc -i"}, "", ""},
		{"exited, agent by hand under a host program", "claude", leftover, filepath.Join(bin, "host") + " " + claude, ""},
		{"known name, interrupt ignored by its startup file", "claude", []string{"bash", "--rcfile", rcTrap, "-i"}, "", ""},
		{"exited, agent by hand through a launcher", "claude", leftover, launcher, ""},
		{"unreadable: agent by hand through a launcher", "claude", leftover, launcher, ""},
		{"unreadable: agent by hand under a host program", "claude", leftover, filepath.Join(bin, "host") + " " + claude, ""},
		{"unreadable: exited, helper of the startup file", "claude", []string{"bash", "--rcfile", rcTTY, "-i"}, "", "bash"},
		{"unreadable: exited, another program by hand", "claude", leftover, filepath.Join(bin, "my-launcher"), "bash"},
		{"live beside a helper of the startup file", "claude", []string{"bash", "--rcfile", rcBoth, "-i"}, "", ""},
		{"exited, sleep at the prompt of a startup file", "claude", []string{"bash", "--rcfile", rcDone, "-i"}, "sleep 30", "bash"},
		{"unknown launcher script", "claude", []string{script}, "", ""},
		{"container", "claude", []string{filepath.Join(bin, "docker"), "exec", "-it", "box", "claude"}, "", ""},
		{"ssh", "claude", []string{filepath.Join(bin, "ssh"), "-t", "box", "claude"}, "", ""},
		{"exited, wrapper fell back to a shell", "claude", []string{"bash", "-c", "echo UP; exec bash --norc -i"}, "", "bash"},
		{"exited, sh -s", "claude", []string{"sh", "-c", "echo UP; exec sh -s claude"}, "", "sh"},
		{"setup step before the agent in a pipe", "claude", []string{"bash", "--norc", "-i"}, "true | " + claude, ""},
		{"exited, sleep in the leftover shell", "claude", leftover, "echo UP; sleep 30", "bash"},
		{"exited, editor open in the leftover shell", "claude", leftover, filepath.Join(bin, "nano"), "bash"},
		{"exited, leftover shell is a child", "claude", []string{"sh", "-c", "bash --norc -i; true"}, "echo UP; sleep 30", "bash"},
		{"exited, agent started again by hand", "claude", leftover, claude, ""},
		{"exited, another program by hand", "claude", leftover, filepath.Join(bin, "my-launcher"), "bash"},
		{"exited, name only contains the word", "claude", leftover, filepath.Join(bin, "claude-usage"), "bash"},
		{"exited, name only contains the letters", "pi", leftover, filepath.Join(bin, "pip"), "bash"},
		{"custom, nothing known", "custom", leftover, "echo UP; sleep 30", ""},
		{"custom:agent.bin exited", "custom", []string{"bash", "-c", "echo UP; exec bash --norc -i"}, "", "bash"},
		{"custom:agent.bin exited, sleep", "custom", leftover, "echo UP; sleep 30", "bash"},
		{"custom:agent.bin live", "custom", []string{"bash", "-c", filepath.Join(bin, "agent.bin") + "; exec bash --norc -i"}, "", ""},
		{"custom:agent.bin live under job control", "custom", []string{"bash", "--norc", "-ic", filepath.Join(bin, "agent.bin") + "; exec bash --norc -i"}, "", ""},
		{"custom:agent.bin live, other name", "custom", []string{"bash", "-c", filepath.Join(bin, "my-launcher") + "; exec bash --norc -i"}, "", ""},
		{"custom:agent.bin started again", "custom", leftover, filepath.Join(bin, "agent.bin"), ""},
		{"custom:agent.bin live, opened a shell", "custom", []string{python, "-c", "import subprocess; print('UP', flush=True); subprocess.call(['bash','--norc','-i'])"}, "", ""},
		{"suspended at a prompt", "claude", []string{"bash", "--norc", "-i"}, claude + "\x1a", "bash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.argv[0] == "" {
				t.Skip("python3 not available")
			}
			socket := fmt.Sprintf("fg-shell-%d-%d", os.Getpid(), i)
			s := &Session{Name: "agentdeck_fg_shell", SocketName: socket}
			if strings.HasPrefix(tc.name, "unreadable:") {
				// Like a process of another user.
				processFiles = func(int) (map[int]string, error) { return nil, os.ErrPermission }
				t.Cleanup(func() { processFiles = openFiles })
			}
			if tool, _, ok := strings.Cut(tc.name, " "); ok && strings.HasPrefix(tool, "custom:") {
				s.SetShellFallbackAgent(strings.TrimPrefix(tool, "custom:"))
			}
			run := func(args ...string) string {
				t.Helper()
				out, err := exec.Command("tmux", append([]string{"-L", socket, "-f", "/dev/null"}, args...)...).CombinedOutput()
				if err != nil {
					t.Fatalf("tmux %v: %v: %s", args[0], err, out)
				}
				return string(out)
			}
			run(append([]string{"new-session", "-d", "-s", s.Name, "-x", "200", "-y", "30"}, tc.argv...)...)
			t.Cleanup(func() { _ = exec.Command("tmux", "-L", socket, "kill-server").Run() })
			waitFor := func(want string) {
				t.Helper()
				for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(25 * time.Millisecond) {
					screen := run("capture-pane", "-p", "-t", s.Name)
					for _, l := range strings.Split(screen, "\n") {
						if strings.HasPrefix(l, want) {
							return
						}
					}
					if time.Now().After(deadline) {
						t.Fatalf("pane never showed %q:\n%s", want, screen)
					}
				}
			}
			if tc.keys != "" {
				waitFor("bash")
				cmd, suspend := strings.CutSuffix(tc.keys, "\x1a")
				run("send-keys", "-t", s.Name, "-l", cmd)
				run("send-keys", "-t", s.Name, "Enter")
				waitFor("UP")
				if suspend {
					run("send-keys", "-t", s.Name, "C-z")
					waitFor("[1]+")
				}
			}
			waitFor("UP")
			time.Sleep(200 * time.Millisecond)
			pinned, err := s.PinPane()
			if err != nil {
				t.Fatal(err)
			}
			got, err := pinned.ForegroundShell(tc.family)
			if err != nil || got != tc.want {
				t.Fatalf("ForegroundShell = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

// TestForegroundShell_OldRemoteLeftover: a session started over ssh with the
// exit_to_shell suffix cannot be judged from here.
func TestForegroundShell_OldRemoteLeftover(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	ssh := filepath.Join(t.TempDir(), "ssh")
	if err := os.WriteFile(ssh, []byte("#!/bin/bash\necho UP\nsleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct {
		name, remote string
		want         error
	}{
		{"with the suffix", `bash -c 'claude; exec "$SHELL" -i'`, ErrRemoteLeftoverShell},
		{"without", `bash -c 'exec claude'`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket := fmt.Sprintf("fg-remote-%d-%d", os.Getpid(), i)
			s := &Session{Name: "agentdeck_fg_remote", SocketName: socket}
			if out, err := exec.Command("tmux", "-L", socket, "-f", "/dev/null", "new-session", "-d", "-s", s.Name,
				ssh, "-p", "22", "-t", "-o", "ControlMaster=auto", "-o", "ControlPath=/x", "--", "box", tc.remote).CombinedOutput(); err != nil {
				t.Fatalf("tmux: %v: %s", err, out)
			}
			t.Cleanup(func() { _ = exec.Command("tmux", "-L", socket, "kill-server").Run() })
			time.Sleep(500 * time.Millisecond)
			pinned, err := s.PinPrimaryPane()
			if err != nil {
				t.Fatal(err)
			}
			if shell, err := pinned.ForegroundShell("claude"); shell != "" || !errors.Is(err, tc.want) {
				t.Fatalf("ForegroundShell = %q, %v; want error %v", shell, err, tc.want)
			}
		})
	}
}

func TestNamesAgent(t *testing.T) {
	for _, tc := range []struct {
		family, argv string
		want         bool
	}{
		{"claude", "/usr/bin/claude --resume x", true}, {"claude", "/home/u/.local/share/claude/versions/2.1.3", true},
		{"claude", "node /usr/lib/node_modules/@anthropic-ai/claude-code/cli.js", true}, {"claude", "/nix/x/.claude-wrapped", true},
		{"codex", "/x/codex-x86_64-unknown-linux-musl", true}, {"gemini", "node --no-warnings /usr/bin/gemini", true},
		{"kimi", "Kimi Code", true}, {"hermes", "python3 -m hermes_cli.main", true}, {"antigravity", "agy", true}, {"cursor", "cursor-agent", true},
		{"pi", "pi", true}, {"opencode2", "opencode", true},
		{"pi", "pip install x", false}, {"omp", "docker-compose up", false}, {"cursor", "ssh-agent", false},
		{"claude", "claude-usage", false}, {"claude", "python3 train.py --model claude", false}, {"claude", "vim claude.md", false},
		{"claude", "python3 /home/claude/notes.py", false}, {"claude", "bash claude", false},
	} {
		if got := namesAgent(tc.family, strings.Fields(tc.argv)); got != tc.want {
			t.Errorf("namesAgent(%s, %q) = %v, want %v", tc.family, tc.argv, got, tc.want)
		}
	}
}
