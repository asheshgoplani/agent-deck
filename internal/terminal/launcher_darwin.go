//go:build darwin

package terminal

import (
	"fmt"
	"os/exec"
)

// OpenSessionInNewWindow opens a new iTerm2 tab or window (per
// req.OpenAs) and types the attach command into its session. On macOS
// this requires that iTerm2 is installed; if osascript reports it cannot
// find the application we surface that error to the caller so the TUI
// can fall back gracefully.
//
// The command is built via BuildAttachCommand so it stays in lockstep
// with the cross-platform tests.
func OpenSessionInNewWindow(req AttachRequest) error {
	cmd := BuildAttachCommand(req)
	if cmd == "" {
		return fmt.Errorf("terminal: empty attach command (missing session name or remote host)")
	}
	script := buildITerm2AppleScript(cmd, req.OpenAs)
	return exec.Command("osascript", "-e", script).Run()
}

// OpenSessionInSplitPane opens a new iTerm2 vertical split pane next to the
// current session and runs the attach command inside it. Issue #1470.
func OpenSessionInSplitPane(req AttachRequest) error {
	cmd := BuildAttachCommand(req)
	if cmd == "" {
		return fmt.Errorf("terminal: empty attach command (missing session name or remote host)")
	}
	script := buildITerm2SplitPaneAppleScript(cmd)
	return exec.Command("osascript", "-e", script).Run()
}
