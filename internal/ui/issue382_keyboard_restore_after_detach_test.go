package ui

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Regression for #382: after detaching from an attached session the outer
// terminal stayed in Kitty/CSI u key-reporting mode, so Bubble Tea dropped
// every Shift+letter hotkey (M, R, F, W, ...) on the main UI.
//
// Every message that brings the TUI back from an attach must, when its
// returned commands run, write the Kitty pop sequence (ESC [ < u) to the
// terminal. The existing #613 guard only counts the batch length, which other
// commands in the batch satisfy on their own, so this executes the commands
// and checks what actually reaches the terminal.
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
			h := NewHome()
			h.width, h.height = 120, 40

			// RestoreLegacyKeyboardCmd binds its writer when Update builds the
			// batch, so os.Stdout only has to point at the capture file while
			// Update runs.
			capture, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
			if err != nil {
				t.Fatalf("create capture file: %v", err)
			}
			defer capture.Close()
			realStdout := os.Stdout
			os.Stdout = capture
			_, cmd := h.Update(tc.msg)
			os.Stdout = realStdout

			runCmdTree(t, cmd, 3)

			got, err := os.ReadFile(capture.Name())
			if err != nil {
				t.Fatalf("read capture file: %v", err)
			}
			if !strings.Contains(string(got), "\x1b[<u") {
				t.Fatalf("returning from attach via %T wrote %q to the terminal; want the Kitty pop sequence %q so Shift+key hotkeys work again (#382)",
					tc.msg, got, "\x1b[<u")
			}
		})
	}
}

// runCmdTree runs cmd and, recursively, any tea.BatchMsg it returns. Each
// command gets a bounded wait so a slow tick cannot hang the test; the attach
// return batches only carry short ticks and immediate side effects.
func runCmdTree(t *testing.T, cmd tea.Cmd, depth int) {
	t.Helper()
	if cmd == nil || depth < 0 {
		return
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	var msg tea.Msg
	select {
	case msg = <-done:
	case <-time.After(3 * time.Second):
		return
	}
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, c := range batch {
			runCmdTree(t, c, depth-1)
		}
	}
}
