package ui

import (
	"bytes"
	"errors"
	"io"
	"os/exec"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Regression for #382 and its sibling (CRM defect 514): after a detach, the
// outer terminal stays in the Kitty/CSI u keyboard mode tmux's extended keys
// turned on, and Bubble Tea drops every Shift+letter hotkey until legacy
// reporting is restored. The restore used to live in each message handler, so
// a handler that returned early (statusUpdateMsg while a storage reload was in
// flight) left Shift hotkeys dead. It now runs in execHoldingInput's callback,
// which every tea.Exec of the TUI goes through (TestTUIExecsAllHoldTheInput).
//
// These tables cover every way back into the TUI.

const kittyPop = "\x1b[<u"

// lockedBuffer is written by the program's event loop and read by the test.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// captureExecReturnKeyboard points restoreKeyboardAfterExec at a buffer.
func captureExecReturnKeyboard(t *testing.T) *lockedBuffer {
	t.Helper()
	buf := &lockedBuffer{}
	prev := execReturnKeyboardOut
	execReturnKeyboardOut = buf
	t.Cleanup(func() { execReturnKeyboardOut = prev })
	return buf
}

// fakeAttachExec stands in for the attach client: it returns err at once.
type fakeAttachExec struct{ err error }

func (e fakeAttachExec) Run() error          { return e.err }
func (e fakeAttachExec) SetStdin(io.Reader)  {}
func (e fakeAttachExec) SetStdout(io.Writer) {}
func (e fakeAttachExec) SetStderr(io.Writer) {}

// execReturnModel starts one exec and quits on the message its callback
// returns, handing that message to the real Home.Update first (and running
// what it returns) as the production loop would. It records what the terminal
// had received at the moment the message arrived.
type execReturnModel struct {
	home    *Home
	start   tea.Cmd
	out     *lockedBuffer
	atMsg   *string
	gotMsg  *tea.Msg
	handled bool
}

type execReturnDoneMsg struct{}

func (m *execReturnModel) Init() tea.Cmd { return m.start }
func (m *execReturnModel) View() string  { return "" }

func (m *execReturnModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	// Only the messages an exec callback brings back. Bubble Tea also hands
	// Update its own messages (the exec request itself, sizes, repaints).
	switch msg.(type) {
	case statusUpdateMsg, openSwitcherMsg, openScrollbackMsg,
		remoteSessionCreatedMsg, remoteCreateDirNeededMsg, execReturnDoneMsg:
	default:
		return m, nil
	}
	if m.handled {
		return m, nil
	}
	m.handled = true
	*m.atMsg = m.out.String()
	*m.gotMsg = msg
	if _, ok := msg.(execReturnDoneMsg); !ok && m.home != nil {
		_, cmd := m.home.Update(msg)
		collectCmdMsgs(cmd, 3, nil)
	}
	return m, tea.Quit
}

// runExecReturn runs start in a real Bubble Tea program and returns what the
// terminal had received when the callback's message arrived, what it received
// in total, and that message.
func runExecReturn(t *testing.T, home *Home, start tea.Cmd) (atMsg, total string, msg tea.Msg) {
	t.Helper()
	out := captureExecReturnKeyboard(t)
	m := &execReturnModel{home: home, start: start, out: out, atMsg: &atMsg, gotMsg: &msg}
	// An idle pipe, not nil: Bubble Tea rebuilds its input reader after the
	// exec, and a nil input has no reader to rebuild.
	in, inW := io.Pipe()
	t.Cleanup(func() { _ = inW.Close() })
	p := tea.NewProgram(m, tea.WithInput(in), tea.WithOutput(io.Discard), tea.WithoutSignalHandler())
	done := make(chan error, 1)
	go func() { _, err := p.Run(); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("program: %v", err)
		}
	case <-time.After(15 * time.Second):
		p.Kill()
		t.Fatal("program did not finish the exec round trip")
	}
	return atMsg, out.String(), msg
}

// collectCmdMsgs runs cmd and, recursively, any batch it returns, adding each
// message to msgs. Each command gets a bounded wait so a tick cannot hang the
// test.
func collectCmdMsgs(cmd tea.Cmd, depth int, msgs *[]tea.Msg) {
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
			collectCmdMsgs(c, depth-1, msgs)
		}
		return
	}
	if msgs != nil {
		*msgs = append(*msgs, msg)
	}
}

func newAttachReturnHome(reloading bool) *Home {
	h := NewHome()
	h.width, h.height = 120, 40
	if reloading {
		h.reloadMu.Lock()
		h.isReloading = true
		h.reloadMu.Unlock()
	}
	return h
}

// Every exec the TUI runs, and every message its callback can bring back,
// restores legacy keyboard reporting exactly once (a second pop could pop an
// entry the user's own terminal pushed), and before the message is handled.
func TestEveryExecReturnRestoresLegacyKeyboard(t *testing.T) {
	statusBack := func(error) tea.Msg { return statusUpdateMsg{} }
	cases := []struct {
		name      string
		reloading bool
		start     func() tea.Cmd
	}{
		{"local attach, detach (statusUpdateMsg)", false, func() tea.Cmd {
			return execHoldingInput(fakeAttachExec{}, statusBack)
		}},
		{"local attach, detach while a storage reload is in flight (defect 514)", true, func() tea.Cmd {
			return execHoldingInput(fakeAttachExec{}, statusBack)
		}},
		{"attach under holdInputForExec (container shell, remote attach)", false, func() tea.Cmd {
			defer holdInputForExec()()
			return execHoldingInput(fakeAttachExec{}, statusBack)
		}},
		{"in-attach switch key (openSwitcherMsg)", false, func() tea.Cmd {
			return execHoldingInput(fakeAttachExec{}, func(error) tea.Msg { return openSwitcherMsg{} })
		}},
		{"in-attach scrollback key (openScrollbackMsg)", false, func() tea.Cmd {
			return execHoldingInput(fakeAttachExec{}, func(error) tea.Msg { return openScrollbackMsg{} })
		}},
		{"remote create+attach (remoteSessionCreatedMsg)", false, func() tea.Cmd {
			return execHoldingInput(fakeAttachExec{}, func(error) tea.Msg { return remoteSessionCreatedMsg{notice: "queued"} })
		}},
		{"remote create refused path (remoteCreateDirNeededMsg)", false, func() tea.Cmd {
			return execHoldingInput(fakeAttachExec{}, func(error) tea.Msg {
				return remoteCreateDirNeededMsg{remoteName: "box", opts: session.RemoteAddOptions{Path: "/srv/missing"}, err: errors.New("no such directory")}
			})
		}},
		{"attach that fails (Run error)", false, func() tea.Cmd {
			return execHoldingInput(fakeAttachExec{err: errors.New("attach failed")}, func(err error) tea.Msg {
				return remoteSessionCreatedMsg{err: err}
			})
		}},
		{"external program: editor, login, updater (execProcessHoldingInput)", false, func() tea.Cmd {
			if _, err := exec.LookPath("true"); err != nil {
				t.Skip("true not on PATH")
			}
			return execProcessHoldingInput(exec.Command("true"), func(error) tea.Msg { return execReturnDoneMsg{} })
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			atMsg, total, msg := runExecReturn(t, newAttachReturnHome(tc.reloading), tc.start())
			if msg == nil {
				t.Fatal("the exec callback's message never reached the program")
			}
			if !strings.Contains(atMsg, kittyPop) {
				t.Fatalf("when %T reached the TUI the terminal had received %q; want the Kitty pop %q already written, or Shift hotkeys are dead after the detach (#382)", msg, atMsg, kittyPop)
			}
			if n := strings.Count(total, kittyPop); n != 1 {
				t.Fatalf("one exec return wrote the Kitty pop %d times (%q); want exactly once", n, total)
			}
		})
	}
}

// Every message that brings the TUI back from an attach returns the shared
// terminal cleanup (mouse reporting back on, size re-polled), including the
// storage-reload early return of statusUpdateMsg, which used to skip part of it.
func TestEveryAttachReturnHandlerRestoresTerminal(t *testing.T) {
	mouseType := reflect.TypeOf(tea.EnableMouseCellMotion())
	sizeType := reflect.TypeOf(tea.WindowSize()())
	cases := []struct {
		name      string
		reloading bool
		msg       tea.Msg
	}{
		{"statusUpdateMsg", false, statusUpdateMsg{}},
		{"statusUpdateMsg while a storage reload is in flight", true, statusUpdateMsg{}},
		{"openSwitcherMsg", false, openSwitcherMsg{}},
		{"openScrollbackMsg", false, openScrollbackMsg{}},
		{"remoteSessionCreatedMsg", false, remoteSessionCreatedMsg{notice: "queued"}},
		{"remoteCreateDirNeededMsg", false, remoteCreateDirNeededMsg{remoteName: "box", opts: session.RemoteAddOptions{Path: "/srv/missing"}, err: errors.New("no such directory")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newAttachReturnHome(tc.reloading)
			_, cmd := h.Update(tc.msg)
			var msgs []tea.Msg
			collectCmdMsgs(cmd, 3, &msgs)
			var mouse, size bool
			for _, m := range msgs {
				switch reflect.TypeOf(m) {
				case mouseType:
					mouse = true
				case sizeType:
					size = true
				}
			}
			if !mouse || !size {
				t.Fatalf("returning via %T: mouse re-enabled=%v, size re-polled=%v; want both (attachReturnTerminalCmds). Got messages %T", tc.msg, mouse, size, msgs)
			}
		})
	}
}

// The exec callback restores the keyboard only when the program ran. When
// Bubble Tea fails to release the terminal it still calls the callback, but
// the TUI never gave the terminal up, so it must not write to it.
func TestExecReturnCallbackRestoresOnlyWhenTheProgramRan(t *testing.T) {
	for _, ran := range []bool{true, false} {
		buf := captureExecReturnKeyboard(t)
		var ranFlag atomic.Bool
		ranFlag.Store(ran)
		released := false
		var gotErr error
		releaseErr := errors.New("release failed")
		msg := execReturnCallback(&ranFlag, func() { released = true }, func(err error) tea.Msg {
			gotErr = err
			return execReturnDoneMsg{}
		})(releaseErr)
		if _, ok := msg.(execReturnDoneMsg); !ok || gotErr != releaseErr || !released {
			t.Fatalf("ran=%v: callback returned %T, passed err %v, released=%v; want fn's message, the exec error and the input hold released", ran, msg, gotErr, released)
		}
		want := ""
		if ran {
			want = kittyPop
		}
		if got := buf.String(); got != want {
			t.Fatalf("ran=%v: the exec callback wrote %q to the terminal, want %q", ran, got, want)
		}
	}
}

// The restore writes exactly the Kitty pop with extended keys on (default).
func TestRestoreKeyboardAfterExecWritesKittyPop(t *testing.T) {
	buf := captureExecReturnKeyboard(t)
	restoreKeyboardAfterExec()
	if got := buf.String(); got != kittyPop {
		t.Fatalf("restoreKeyboardAfterExec wrote %q, want %q", got, kittyPop)
	}
}
