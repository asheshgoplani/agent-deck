package send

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

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// exitedAgentFrames are last screens an agent can leave behind when it dies
// without clearing them. A shell prompt right below still passes each tool's
// composer reader, which tolerates footer rows under the composer.
var exitedAgentFrames = map[string]string{
	GateClaude: "────────────────────────────────────────\n❯ \n────────────────────────────────────────\n",
	GateGemini: "╭──────────────────────────────────────╮\n│ > Type your message                  │\n╰──────────────────────────────────────╯\n",
	// No frame at all: a shell theme whose prompt is the bare glyph.
	"claude, bare prompt": "\n",
	"pi":                  "────────────────────────────────────────\n\n────────────────────────────────────────\n0.0%/200k (auto) (anthropic) claude-sonnet-4\n",
}

// startGatePane runs args as the initial process of a pane on its own tmux
// socket and waits until the pane shows want.
func startGatePane(t *testing.T, want string, env []string, args ...string) *tmux.Session {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("unix tmux test")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	socket := fmt.Sprintf("gate-fg-%d-%d", os.Getpid(), time.Now().UnixNano())
	s := &tmux.Session{Name: "agentdeck_gate_fg", SocketName: socket}
	base := []string{"-L", socket, "-f", "/dev/null"}
	start := exec.Command("tmux", append(append(base, "new-session", "-d", "-s", s.Name, "-x", "120", "-y", "30"), args...)...)
	start.Env = append(os.Environ(), env...)
	if out, err := start.CombinedOutput(); err != nil {
		t.Fatalf("start tmux: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("tmux", append(base, "kill-server")...).Run() })
	deadline := time.Now().Add(5 * time.Second)
	for {
		out, _ := exec.Command("tmux", append(base, "capture-pane", "-p", "-t", s.Name)...).Output()
		if strings.Contains(string(out), want) {
			time.Sleep(150 * time.Millisecond)
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("pane never showed %q:\n%s", want, out)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// promptEnv sets sh's prompt through its startup file: macOS's sh resets an
// inherited PS1.
func promptEnv(t *testing.T, prompt string) []string {
	t.Helper()
	rc := filepath.Join(t.TempDir(), "rc")
	if err := os.WriteFile(rc, []byte("PS1='"+prompt+"'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{"ENV=" + rc}
}

func startExitedAgentPane(t *testing.T, frameName string) (*tmux.Session, string) {
	t.Helper()
	prompt := "shell$ "
	if strings.HasSuffix(frameName, "bare prompt") {
		prompt = "❯ "
	}
	dir := t.TempDir()
	frame := filepath.Join(dir, "frame.txt")
	if err := os.WriteFile(frame, []byte(exitedAgentFrames[frameName]), 0o600); err != nil {
		t.Fatal(err)
	}
	s := startGatePane(t, strings.TrimSpace(prompt), promptEnv(t, prompt),
		"sh", "-c", fmt.Sprintf("cat %q; exec sh -i", frame))
	return s, filepath.Join(dir, "executed")
}

// TestGate_SendRefusedAboveExitedAgentShell_RealTmux: the agent is gone, its
// last screen still shows an empty composer, and an interactive shell owns
// the pane. No automated write may reach that shell: it would run it.
func TestGate_SendRefusedAboveExitedAgentShell_RealTmux(t *testing.T) {
	for frame := range exitedAgentFrames {
		t.Run(frame, func(t *testing.T) {
			tool, bare, _ := strings.Cut(frame, ", ")
			s, marker := startExitedAgentPane(t, frame)
			content, err := s.CapturePaneFresh()
			if err != nil {
				t.Fatal(err)
			}
			if bare == "" && !ComposerAtInput(tool, tmux.StripANSI(content)) {
				t.Fatalf("precondition: the stale frame must still read as a composer:\n%s", content)
			}
			cmd := fmt.Sprintf("touch %q", marker)
			g := Gated(s, tool)
			for name, send := range map[string]func() error{
				"message": func() error { return g.SendKeysAndEnter(cmd) },
				"typed":   func() error { return g.SendKeysChunked(cmd + "\n") },
				"enter":   g.SendEnter,
				"ctrl-c":  g.SendCtrlC,
			} {
				err := send()
				time.Sleep(300 * time.Millisecond)
				if _, statErr := os.Stat(marker); statErr == nil {
					t.Fatalf("%s: the message ran as a command in the exited agent's shell (err=%v)", name, err)
				}
				var boundary *InputBoundaryError
				if !errors.As(err, &boundary) || boundary.Typed {
					t.Fatalf("%s: err = %v, want an untyped refusal", name, err)
				}
				// The screen alone already refuses a lone Enter on a bare prompt.
				if (bare == "" || name != "enter") && !strings.Contains(err.Error(), "interactive shell") {
					t.Fatalf("%s: err = %v, want the shell named", name, err)
				}
			}
			after, err := s.CapturePaneFresh()
			if err != nil {
				t.Fatal(err)
			}
			if after != content {
				t.Fatalf("pane changed although every write was refused:\n%s", after)
			}
		})
	}
}

// unreadablePane passes on the screen, but nobody can say what runs in it.
type unreadablePane struct {
	fakeInputPane
	shell string
	err   error
	calls int
	// okCalls is how many checks still find the agent.
	okCalls int
}

func (p *unreadablePane) ForegroundShell(string) (string, error) {
	p.calls++
	if p.calls <= p.okCalls {
		return "", nil
	}
	return p.shell, p.err
}

type fakeInputPane struct {
	screen string
	keys   []string
}

func (p *fakeInputPane) CapturePaneFresh() (string, error) { return p.screen, nil }

func (p *fakeInputPane) batch(before func() error, key string) error {
	if err := before(); err != nil {
		return err
	}
	p.keys = append(p.keys, key)
	return nil
}

func (p *fakeInputPane) SendKeysAndEnterCheckedGuarded(keys string, capture func() (string, error), check tmux.PostPasteCheck, before func() error) error {
	if err := p.batch(before, keys); err != nil {
		return err
	}
	raw, err := capture()
	if ok, err := check(raw, err); !ok {
		return err
	}
	return p.batch(before, "Enter")
}

func (p *fakeInputPane) SendEnterChecked(before func() error) error { return p.batch(before, "Enter") }

func (p *fakeInputPane) SendKeysChunkedChecked(s string, before func() error) error {
	return p.batch(before, s)
}

func (p *fakeInputPane) SendDraftChecked(s string, before func() error) error {
	return p.batch(before, s)
}

func (p *fakeInputPane) SendCtrlCChecked(before func() error) error { return p.batch(before, "C-c") }

// sendThrough runs one message through the gate on t.
func sendThrough(t gatedTransport, tool string) error {
	g := Gated(struct{}{}, tool)
	g.resolved, g.pane = true, t
	return g.SendKeysAndEnter("hello")
}

// TestGate_ForegroundUnknownTypesNothing: when it cannot be told what runs
// in the pane, nothing is typed, and the caller learns that the message was
// not typed at all, so it can send it again.
func TestGate_ForegroundUnknownTypesNothing(t *testing.T) {
	p := &unreadablePane{fakeInputPane: fakeInputPane{screen: exitedAgentFrames[GateClaude]}, err: errors.New("no process table")}
	err := sendThrough(p, GateClaude)
	var boundary *InputBoundaryError
	if !errors.As(err, &boundary) || boundary.Typed || !strings.Contains(err.Error(), "cannot tell") {
		t.Fatalf("err = %v, want an untyped refusal that says so", err)
	}
	if len(p.keys) != 0 {
		t.Fatalf("typed %q", p.keys)
	}
}

// TestGate_AgentExitsBetweenPasteAndEnter: the Enter is checked on its own.
func TestGate_AgentExitsBetweenPasteAndEnter(t *testing.T) {
	p := &unreadablePane{fakeInputPane: fakeInputPane{screen: exitedAgentFrames[GateClaude]}, shell: "zsh", okCalls: 1}
	err := sendThrough(p, GateClaude)
	var boundary *InputBoundaryError
	if !errors.As(err, &boundary) || !boundary.Typed {
		t.Fatalf("err = %v, want a refusal after typing", err)
	}
	if len(p.keys) != 1 || p.keys[0] != "hello" {
		t.Fatalf("keys = %q, want the text without its Enter", p.keys)
	}
}

// TestApproveCodexPrompt_RefusedAboveExitedCodex_RealTmux: a stale approval
// menu above a shell gets no key.
func TestApproveCodexPrompt_RefusedAboveExitedCodex_RealTmux(t *testing.T) {
	menu := "  Would you like to run the following command?\n\n  $ touch x\n\n› 1. Yes, proceed (y)\n  2. No, and tell Codex what to do differently (esc)\n\n  Press enter to confirm or esc to cancel\n"
	frame := filepath.Join(t.TempDir(), "menu.txt")
	if err := os.WriteFile(frame, []byte(menu), 0o600); err != nil {
		t.Fatal(err)
	}
	// The shell has no prompt text, so the menu stays the bottom of the pane.
	s := startGatePane(t, "Press enter", promptEnv(t, ""), "sh", "-c", fmt.Sprintf("cat %q; exec sh -i", frame))
	res, err := ApproveCodexPrompt(s, "once", CodexApprovalOptions{VerifyTimeout: time.Second})
	if res.KeyAttempted || !errors.Is(err, ErrInputBoundary) {
		t.Fatalf("result %+v, err %v; want no key and an input boundary refusal", res, err)
	}
}

// TestGate_ShellAndCustomToolsStillReachTheirShell_RealTmux: a shell is what
// these two families talk to, so the foreground rule is not for them.
func TestGate_ShellAndCustomToolsStillReachTheirShell_RealTmux(t *testing.T) {
	for _, tool := range []string{GateShell, GateCustom} {
		t.Run(tool, func(t *testing.T) {
			s := startGatePane(t, "shell$", promptEnv(t, "shell$ "), "sh", "-i")
			marker := filepath.Join(t.TempDir(), "executed")
			if err := Gated(s, tool).SendKeysAndEnter(fmt.Sprintf("touch %q", marker)); err != nil {
				t.Fatalf("send: %v", err)
			}
			deadline := time.Now().Add(3 * time.Second)
			for {
				if _, err := os.Stat(marker); err == nil {
					return
				}
				if time.Now().After(deadline) {
					t.Fatal("command never ran in the shell")
				}
				time.Sleep(25 * time.Millisecond)
			}
		})
	}
}
