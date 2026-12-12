package ui

import (
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Regression for #382: after detaching from an attached session the outer
// terminal stayed in Kitty/CSI u key-reporting mode, so Bubble Tea dropped
// every Shift+letter hotkey (M, R, F, W, ...) on the main UI.
//
// The restore runs in the exec wrapper every attach goes through
// (execHoldingInput), so it no longer depends on which message brings the TUI
// back. For each message an attach can return with, run a real exec round
// trip and check what actually reached the terminal: the Kitty pop sequence
// (ESC [ < u), written before the message is handled.
func TestRegression_Issue382_AttachReturnRestoresLegacyKeyboard(t *testing.T) {
	cases := []struct {
		name string
		msg  tea.Msg
	}{
		{
			name: "issue382 statusUpdateMsg after local attach",
			msg:  statusUpdateMsg{},
		},
		{
			name: "issue382 openSwitcherMsg after in-attach switch key",
			msg:  openSwitcherMsg{},
		},
		{
			name: "issue382 remoteCreateDirNeededMsg after remote create attach",
			msg: remoteCreateDirNeededMsg{
				remoteName: "box",
				opts:       session.RemoteAddOptions{Path: "/srv/missing"},
				err:        errors.New("directory does not exist"),
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			back := tc.msg
			atMsg, _, got := runExecReturn(t, newAttachReturnHome(false),
				execHoldingInput(fakeAttachExec{}, func(error) tea.Msg { return back }))
			if got == nil {
				t.Fatal("the attach callback's message never reached the program")
			}
			if !strings.Contains(atMsg, kittyPop) {
				t.Fatalf("returning from attach via %T, the terminal had received %q; want the Kitty pop sequence %q so Shift+key hotkeys work again (#382)",
					tc.msg, atMsg, kittyPop)
			}
		})
	}
}
