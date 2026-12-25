package send

import (
	"errors"
	"fmt"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// The screen cannot tell a live agent from the last screen of one that has
// exited: a shell prompt right below an old composer reads as its footer, a
// bare "❯" may be the shell's own prompt, and whatever is typed there runs
// as a command. So once a batch has passed on the screen, the gate also asks
// the kernel who owns the pane's terminal and refuses when that is a shell
// that took over from the agent (tmux.PinnedPane.ForegroundShell), also with
// another program in front of it, or when it cannot be told.

// foregroundShellReader is implemented by *tmux.PinnedPane.
type foregroundShellReader interface {
	ForegroundShell(family string) (string, error)
}

// refuseShellForeground refuses a batch judgeSurface has just passed when
// the agent no longer owns the pane.
func (g *GatedPane) refuseShellForeground(t gatedTransport, stage gateStage) error {
	reader, ok := t.(foregroundShellReader)
	if !ok {
		return nil // not a tmux pane
	}
	reason := shellForegroundReason(reader, g.tool)
	if reason == "" {
		return nil
	}
	g.mu.Lock()
	g.typed-- // judgeSurface counted this batch as sent
	typed := g.typed > 0
	if !typed {
		g.prompt, g.anchor = nil, nil // nor did it start a typing row
	}
	g.mu.Unlock()
	gateLog.Info("input_gate_refused", "tool", g.tool, "stage", stageName(stage), "reason", "agent not in the foreground")
	return &InputBoundaryError{Typed: typed || stage == stageEnter, Reason: reason + " (checked before " + stageName(stage) + ")"}
}

// nameLeftoverShell rewords the refusal of a screen without Crush's input box
// when Crush has ended and left a shell: no dialog is open there.
func (g *GatedPane) nameLeftoverShell(t gatedTransport, err error) error {
	var refused *InputBoundaryError
	reader, ok := t.(foregroundShellReader)
	if !ok || g.tool != GateCrush || !errors.As(err, &refused) || !refused.Menu {
		return err
	}
	if shell, readErr := reader.ForegroundShell(g.tool); readErr != nil || shell == "" {
		return err
	}
	return &InputBoundaryError{Typed: refused.Typed, Reason: shellForegroundReason(reader, g.tool)}
}

// shellForegroundReason says why keys meant for gate family tool must not go
// into the pane, or "". A shell session is not checked. A custom tool is
// checked only when its configured command visibly falls back to a shell
// (session.ShellFallback); otherwise the tool may be a shell itself.
func shellForegroundReason(reader foregroundShellReader, tool string) string {
	if tool == GateShell || !knownComposerFamily(tool) {
		return ""
	}
	shell, err := reader.ForegroundShell(tool)
	switch {
	case errors.Is(err, tmux.ErrRemoteLeftoverShell):
		return fmt.Sprintf("cannot tell whether %s still runs on the remote host (%v); restart the session", tool, err)
	case err != nil:
		return fmt.Sprintf("cannot tell whether %s still runs in the pane (%v)", tool, err)
	case shell != "":
		if tool == GateCustom {
			return fmt.Sprintf("the tool's agent is not running: the pane fell back to an interactive shell (%s); restart the session", shell)
		}
		hint := ""
		if tool == GateClaude || tool == GateCodex {
			hint = fmt.Sprintf(" (for another program name, add a [tools.NAME] entry with that command and compatible_with = %q)", tool)
		}
		return fmt.Sprintf("%s is not running: the pane fell back to an interactive shell (%s); restart the session, or start %s there by its own name%s", tool, shell, tool, hint)
	}
	return ""
}

// AgentForeground is the same check for the few writers that do not go
// through GatedPane (a slash command, a menu answer, an inserted
// reference): nil when keys for gate family tool may go into the pane pin
// returns, else an untyped *InputBoundaryError. Call it right before the key.
func AgentForeground(pin func() (*tmux.PinnedPane, error), tool string) error {
	pane, err := pin()
	if err != nil {
		return &InputBoundaryError{Reason: fmt.Sprintf("pane could not be pinned (%v)", err)}
	}
	if reason := shellForegroundReason(pane, tool); reason != "" {
		return &InputBoundaryError{Reason: reason}
	}
	return nil
}
