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

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// TestSessionSendGuardedDraft_RefusesNonComposerTool verifies that
// `session send --draft --require-input-prompt` refuses a plain shell session
// immediately with exit 2 and types nothing into its pane.
func TestSessionSendGuardedDraft_RefusesNonComposerTool(t *testing.T) {
	home := t.TempDir()
	binDir := t.TempDir()
	tmuxLog := filepath.Join(t.TempDir(), "tmux.log")
	tmuxScript := "#!/bin/sh\n" +
		"printf '%s\\n' \"$*\" >> \"$TEST_TMUX_LOG\"\n" +
		"case \"$*\" in\n" +
		"  *has-session*) exit 0 ;;\n" +
		"  *display-message*) printf '%%1\\n'; exit 0 ;;\n" +
		"  *capture-pane*) printf '$ \\n'; exit 0 ;;\n" +
		"esac\n" +
		"exit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "tmux"), []byte(tmuxScript), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_TMUX_LOG", tmuxLog)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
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
	inst := session.NewInstanceWithTool("plain-shell", home, "shell")
	if err := st.SaveWithGroups([]*session.Instance{inst}, nil); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, code := runAgentDeck(t, home, "session", "send", "--draft", "--require-input-prompt", "--require-draft-composer", "--json", "--", inst.ID, "echo pwned\n")
	if code != 2 {
		t.Fatalf("exit code = %d, want 2; stdout=%q stderr=%q", code, stdout, stderr)
	}
	combined := stdout + stderr
	if !strings.Contains(combined, "no verified draft composer") {
		t.Fatalf("expected refusal explaining no verified draft composer, got: %q", combined)
	}
	if data, err := os.ReadFile(tmuxLog); err == nil {
		for _, bad := range []string{"send-keys", "load-buffer", "paste-buffer"} {
			if strings.Contains(string(data), bad) {
				t.Fatalf("guarded --draft wrote %q to a shell pane:\n%s", bad, data)
			}
		}
	}
}

// TestSessionSendDraftRequireInputPrompt_KeepsMainAgentToolsWorking ensures
// existing scripts using --draft --require-input-prompt (without
// --require-draft-composer) still work for agent tools that worked on main
// (kimi, copilot, muse, codewhale, openclaw, hermes), while
// --require-draft-composer enforces the strict verified-composer allowlist.
func TestSessionSendDraftRequireInputPrompt_KeepsMainAgentToolsWorking(t *testing.T) {
	home := t.TempDir()
	binDir := t.TempDir()
	tmuxScript := "#!/bin/sh\n" +
		"case \"$*\" in\n" +
		"  *has-session*) exit 0 ;;\n" +
		"  *display-message*) printf '%%1\\n'; exit 0 ;;\n" +
		"  *capture-pane*) printf '✨ > \\n'; exit 0 ;;\n" +
		"esac\n" +
		"exit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "tmux"), []byte(tmuxScript), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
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
	inst := session.NewInstanceWithTool("kimi-agent", home, "kimi")
	if err := st.SaveWithGroups([]*session.Instance{inst}, nil); err != nil {
		t.Fatal(err)
	}

	// Without --require-draft-composer: must not be refused by the strict composer allowlist.
	stdout, stderr, code := runAgentDeck(t, home, "session", "send", "--draft", "--require-input-prompt", "--json", "--timeout", "1s", "--", inst.ID, "hello")
	if code == 2 && strings.Contains(stdout+stderr, "no verified draft composer") {
		t.Fatalf("existing --draft --require-input-prompt refused kimi: stdout=%q stderr=%q", stdout, stderr)
	}

	// With --require-draft-composer: must refuse kimi untyped with exit 2.
	stdout, stderr, code = runAgentDeck(t, home, "session", "send", "--draft", "--require-input-prompt", "--require-draft-composer", "--json", "--", inst.ID, "hello")
	if code != 2 || !strings.Contains(stdout+stderr, "no verified draft composer") || !strings.Contains(stdout+stderr, `"untyped": true`) {
		t.Fatalf("expected exit 2 untyped refusal for kimi with --require-draft-composer; code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

// TestR2Add_Point1_RemoteDraftReceiverRefusesExitedAgentShell_RealTmux
// reproduces Claude review Must-Fix #1 on the remote receiver CLI path
// (`session send --draft --require-input-prompt --require-draft-composer`)
// with real tmux for claude, pi, and gemini.
func TestR2Add_Point1_RemoteDraftReceiverRefusesExitedAgentShell_RealTmux(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix tmux test")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}

	frames := map[string]string{
		"claude": "────────────────────────────────────────\n❯ \n────────────────────────────────────────\n",
		"pi":     "────────────────────────────────────────\n\n────────────────────────────────────────\n0.0%/200k (auto) (anthropic) claude-sonnet-4\n",
		"gemini": "╭──────────────────────────────────────╮\n│ > Type your message                  │\n╰──────────────────────────────────────╯\n",
	}

	for tool, frame := range frames {
		t.Run(tool, func(t *testing.T) {
			home := t.TempDir()
			tmuxDir := t.TempDir()
			t.Setenv("TMUX_TMPDIR", tmuxDir)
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
			inst := session.NewInstanceWithTool("remote-"+tool, home, tool)
			if err := st.SaveWithGroups([]*session.Instance{inst}, nil); err != nil {
				t.Fatal(err)
			}
			tmuxSess := inst.GetTmuxSession()
			if tmuxSess == nil {
				t.Fatal("missing tmux session")
			}

			marker := filepath.Join(home, "pwned-"+tool)
			frameFile := filepath.Join(home, "frame.txt")
			if err := os.WriteFile(frameFile, []byte(frame), 0o600); err != nil {
				t.Fatal(err)
			}
			startCmd := fmt.Sprintf("cat %q; exec sh -i", frameFile)
			cmd := exec.Command("tmux", "-f", "/dev/null", "new-session", "-d", "-s", tmuxSess.Name, "-x", "120", "-y", "30", "sh", "-c", startCmd)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("start tmux: %v: %s", err, out)
			}
			t.Cleanup(func() { _ = exec.Command("tmux", "kill-server").Run() })

			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				capOut, err := exec.Command("tmux", "capture-pane", "-p", "-t", tmuxSess.Name).Output()
				if err == nil && strings.Contains(string(capOut), "─") {
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
			time.Sleep(150 * time.Millisecond)

			draft := fmt.Sprintf("--- Output from [remote] ---\ntouch %q\n--- End output from [remote] ---", marker)
			stdout, stderr, code := runAgentDeck(t, home, "session", "send", "--draft", "--require-input-prompt", "--require-draft-composer", "--json", "--timeout", "15s", "--", inst.ID, draft)
			time.Sleep(300 * time.Millisecond)

			if _, statErr := os.Stat(marker); statErr == nil {
				t.Fatalf("%s: remote receiver draft executed in exited agent's shell and created marker %s (code=%d stdout=%q stderr=%q)", tool, marker, code, stdout, stderr)
			}
			if code == 0 {
				t.Fatalf("%s: expected non-zero refusal when pane foreground process is sh, got code=0 stdout=%q stderr=%q", tool, stdout, stderr)
			}
			combined := stdout + stderr
			// Either foreground check may refuse first; both must leave it untyped.
			refused := strings.Contains(combined, "foreground") || strings.Contains(combined, "fell back to an interactive shell")
			if !refused || !strings.Contains(combined, `"untyped": true`) {
				t.Fatalf("%s: expected untyped foreground-process refusal, got code=%d stdout=%q stderr=%q", tool, code, stdout, stderr)
			}
		})
	}
}

// TestR2Add_Point1_RemoteDraftReceiverAllowsLiveAgentUnderWrapper_RealTmux
// verifies that `session send --draft --require-input-prompt --require-draft-composer`
// succeeds when a live agent runs under a `bash -c` wrapper and receives the
// draft framed without Enter.
func TestR2Add_Point1_RemoteDraftReceiverAllowsLiveAgentUnderWrapper_RealTmux(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix tmux test")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}

	home := t.TempDir()
	tmuxDir := t.TempDir()
	t.Setenv("TMUX_TMPDIR", tmuxDir)
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("AGENTDECK_PROFILE", "default")
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)

	src := filepath.Join(home, "fake_claude.go")
	helperCode := `package main
import (
	"fmt"
	"os"
	"os/exec"
	"time"
)
func main() {
	fmt.Print("\x1b[?2004h")
	fmt.Print("────────────────────────────────────────\n❯ \n────────────────────────────────────────\n")
	stty := exec.Command("stty", "-echo", "-icanon", "min", "1", "time", "0")
	stty.Stdin = os.Stdin
	_ = stty.Run()
	capPath := os.Getenv("FAKE_AGENT_CAPTURE")
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := os.Stdin.Read(buf)
			if n > 0 && capPath != "" {
				f, ferr := os.OpenFile(capPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
				if ferr == nil {
					_, _ = f.Write(buf[:n])
					_ = f.Close()
				}
			}
			if err != nil {
				return
			}
		}
	}()
	time.Sleep(30 * time.Second)
}
`
	if err := os.WriteFile(src, []byte(helperCode), 0o600); err != nil {
		t.Fatal(err)
	}
	claudeBin := filepath.Join(home, "claude")
	if out, err := exec.Command("go", "build", "-o", claudeBin, src).CombinedOutput(); err != nil {
		t.Fatalf("build fake claude: %v: %s", err, out)
	}

	st, err := session.NewStorageWithProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	inst := session.NewInstanceWithTool("live-claude", home, "claude")
	if err := st.SaveWithGroups([]*session.Instance{inst}, nil); err != nil {
		t.Fatal(err)
	}
	tmuxSess := inst.GetTmuxSession()
	if tmuxSess == nil {
		t.Fatal("missing tmux session")
	}

	capFile := filepath.Join(home, "capture.bin")
	wrapped := fmt.Sprintf("export FAKE_AGENT_CAPTURE=%q; %q; exec sh -i", capFile, claudeBin)
	if out, err := exec.Command("tmux", "-f", "/dev/null", "new-session", "-d", "-s", tmuxSess.Name, "-x", "120", "-y", "30", "bash", "-c", wrapped).CombinedOutput(); err != nil {
		t.Fatalf("start tmux: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("tmux", "kill-server").Run() })

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		capOut, err := exec.Command("tmux", "capture-pane", "-p", "-t", tmuxSess.Name).Output()
		if err == nil && strings.Contains(string(capOut), "❯") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	draft := "--- Output from [remote] ---\nhello wrapped agent\n--- End output from [remote] ---"
	stdout, stderr, code := runAgentDeck(t, home, "session", "send", "--draft", "--require-input-prompt", "--require-draft-composer", "--json", "--timeout", "15s", "--", inst.ID, draft)
	if code != 0 {
		t.Fatalf("expected exit 0 for live wrapped claude, got code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	var got []byte
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		got, _ = os.ReadFile(capFile)
		if strings.Contains(string(got), "hello wrapped agent") {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !strings.Contains(string(got), "\x1b[200~") || !strings.Contains(string(got), draft) {
		t.Fatalf("wrapped claude did not receive framed draft: %q", string(got))
	}
	if strings.HasSuffix(string(got), "\r") || strings.HasSuffix(string(got), "\n") {
		t.Fatalf("draft unexpectedly ended with Enter: %q", string(got))
	}
}

// TestR3_MustFix2_ReadyFailureMenuCarriesUntypedTrue verifies that the
// pre-typing menu refusal returned by readyFailure explicitly marks
// untyped=true so remote callers can distinguish it from post-typing menu_open.
func TestR3_MustFix2_ReadyFailureMenuCarriesUntypedTrue(t *testing.T) {
	_, code, delivery := readyFailure("worker", send.ErrMenuOpen)
	_, data := untypedSendFailure(delivery)
	if code != ErrCodeDeliveryFailed {
		t.Fatalf("code = %q, want %q", code, ErrCodeDeliveryFailed)
	}
	if data["delivery"] != deliveryMenuOpen {
		t.Fatalf("delivery = %v, want %q", data["delivery"], deliveryMenuOpen)
	}
	if untyped, ok := data["untyped"].(bool); !ok || !untyped {
		t.Fatalf("readyFailure menu_open data missing untyped=true: %+v", data)
	}
}
