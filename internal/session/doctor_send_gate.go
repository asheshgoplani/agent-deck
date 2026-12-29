package session

import (
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/send"
)

// SendGateNotes are doctor's lines on how agent-deck tells a running agent
// from a shell it left behind: where exit_to_shell has no effect, and which
// custom tools it can only partly check.
func SendGateNotes(cfg *UserConfig) []string {
	if cfg == nil {
		return nil
	}
	var notes []string
	if cfg.Shell.GetExitToShell() {
		notes = append(notes, "config: [shell] exit_to_shell does not apply to ssh sessions: when the agent ends, the session ends. A session started over ssh by an older version keeps its shell and refuses messages until it is restarted")
	}
	var checked, unchecked []string
	for _, name := range slices.Sorted(maps.Keys(cfg.Tools)) {
		def := GetToolDef(name)
		if def == nil || InputGateTool(name) != send.GateCustom {
			continue
		}
		command, err := (&Instance{Tool: name}).applyWrapper(def.Command)
		if err != nil {
			continue
		}
		switch {
		case ShellFallback(command) != "":
			checked = append(checked, name)
		case !endsInShell(command, 0):
			unchecked = append(unchecked, name)
		}
	}
	if len(checked) > 0 {
		notes = append(notes, "config: custom tools whose command leaves a shell behind: "+strings.Join(checked, ", ")+". Once their agent has ended, messages are refused until a restart. If the shell is the tool itself, join its setup steps with && instead of ;")
	}
	if len(unchecked) > 0 {
		notes = append(notes, "config: custom tools whose command does not show whether it leaves a shell behind: "+strings.Join(unchecked, ", ")+". If it does, a message sent after their agent has ended runs in that shell")
	}
	return notes
}

// RefusedSession is a running session that takes no messages now, because a
// shell stands where its agent should be.
type RefusedSession struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Reason string `json:"reason"`
}

// SendRefusals checks every running session the way a send does, without
// typing anything.
func SendRefusals(instances []*Instance) []RefusedSession {
	var refused []RefusedSession
	for _, inst := range instances {
		pane := inst.GetTmuxSession()
		if pane == nil || !pane.Exists() || pane.IsPaneDead() {
			continue
		}
		if err := send.AgentForeground(pane.PinPrimaryPane, InputGateTool(inst.Tool)); err != nil {
			reason := err.Error()
			var boundary *send.InputBoundaryError
			if errors.As(err, &boundary) {
				reason = boundary.Reason
			}
			refused = append(refused, RefusedSession{ID: inst.ID, Title: inst.Title, Reason: reason})
		}
	}
	return refused
}
