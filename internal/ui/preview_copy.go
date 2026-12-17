package ui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/clipboard"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// buildSessionInfoForCopy produces a plain-text payload of the right-pane
// preview values (#791): Repo / Path / Branch for worktree sessions, the
// full project-path list for multi-repo sessions, or just Path for plain
// sessions. The shape is deliberately label-prefixed and newline-separated
// so a paste lands cleanly in a shell prompt, an issue tracker, or a doc
// without further editing.
func buildSessionInfoForCopy(inst *session.Instance) string {
	if inst == nil {
		return ""
	}

	var b strings.Builder
	// Runs in a tea.Cmd, off the update loop: the path, tool and session ids
	// as one copy under the session's lock, which a web or CLI edit takes to
	// write them (#3639).
	f := inst.DisplayFieldsThreadSafe()
	projectPath := f.ProjectPath

	if inst.IsMultiRepo() {
		b.WriteString("Paths:\n")
		for i, p := range append([]string{projectPath}, inst.AdditionalPaths...) {
			fmt.Fprintf(&b, "  %d. %s\n", i+1, p)
		}
	} else if inst.IsWorktree() {
		if inst.WorktreeRepoRoot != "" {
			fmt.Fprintf(&b, "Repo: %s\n", inst.WorktreeRepoRoot)
		}
		path := inst.WorktreePath
		if path == "" {
			path = projectPath
		}
		if path != "" {
			fmt.Fprintf(&b, "Path: %s\n", path)
		}
		if inst.WorktreeBranch != "" {
			fmt.Fprintf(&b, "Branch: %s\n", inst.WorktreeBranch)
		}
	} else if projectPath != "" {
		fmt.Fprintf(&b, "Path: %s\n", projectPath)
	}

	// Session ID line (matches the "Session:" value shown in the preview pane),
	// emitted only when the tool has a detected session so empty sessions don't
	// produce a dangling label.
	if id := inst.DisplaySessionIDWith(f); id != "" {
		fmt.Fprintf(&b, "Session: %s\n", id)
	}

	return strings.TrimRight(b.String(), "\n")
}

// copySessionInfo returns a tea.Cmd that copies the preview pane's
// session-info payload (#791) to the system clipboard, mirroring the
// fallback chain used by copySessionOutput.
func (h *Home) copySessionInfo(inst *session.Instance) tea.Cmd {
	return func() tea.Msg {
		payload := buildSessionInfoForCopy(inst)
		if payload == "" {
			return copyResultMsg{err: fmt.Errorf("no session info to copy")}
		}

		termInfo := tmux.GetTerminalInfo()
		result, err := clipboard.Copy(payload, termInfo.SupportsOSC52)
		if err != nil {
			return copyResultMsg{err: fmt.Errorf("clipboard: %w", err)}
		}
		return copyResultMsg{
			sessionTitle: inst.GetTitleThreadSafe(),
			lineCount:    result.LineCount,
		}
	}
}
