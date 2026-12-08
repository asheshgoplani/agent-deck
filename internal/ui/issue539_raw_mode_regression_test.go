package ui

import (
	"os"
	"runtime"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Regression for #539: v1.4.1 handed Bubble Tea a CSI u translating reader
// that was a plain io.Reader. Bubble Tea only puts the terminal in raw mode
// when its input is a term.File (has Fd()), so the TUI ran on a cooked
// terminal: the line discipline held arrow keys (and every other key) until
// Enter and echoed them as visible "^[[A" text.
//
// Each input the TUI may hand Bubble Tea is run in a real program on a pty.
// The terminal must end up raw (no ICANON, no ECHO) and an arrow key typed
// without Enter must arrive as a key.
func TestRegression_Issue539_TUIInputsPutTerminalInRawMode(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("termios check uses TCGETS")
	}
	cases := []struct {
		name  string
		input func(t *testing.T, tty *os.File) any
	}{
		{"NewTUIInput", func(t *testing.T, tty *os.File) any { return NewTUIInput(tty) }},
		{"NewCSIuReader", func(t *testing.T, tty *os.File) any { return NewCSIuReader(tty) }},
		{"NewTUIRouterInput", func(t *testing.T, tty *os.File) any {
			// The router polls its File's Fd() on Bubble Tea's read goroutine,
			// which can outlive Program.Run by one poll interval. Give it its own
			// descriptor for the same pty so the rig's cleanup closing tty cannot
			// race that read. The dup is left for process exit on purpose:
			// closing it would reintroduce the race.
			fd, err := unix.Dup(int(tty.Fd()))
			if err != nil {
				t.Fatalf("dup tty: %v", err)
			}
			router := NewSessionInputRouter(os.NewFile(uintptr(fd), tty.Name()))
			t.Cleanup(router.Deactivate)
			return NewTUIRouterInput(router)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newTUIInputRig(t, func(tty *os.File) any { return tc.input(t, tty) })

			tios, err := unix.IoctlGetTermios(int(r.tty.Fd()), unix.TCGETS)
			if err != nil {
				t.Fatalf("TCGETS: %v", err)
			}
			if tios.Lflag&unix.ICANON != 0 {
				t.Errorf("terminal still in canonical (line) mode under the TUI: keys wait for Enter")
			}
			if tios.Lflag&unix.ECHO != 0 {
				t.Errorf("terminal still echoes under the TUI: arrow keys show as ^[[A")
			}

			if _, err := r.ptmx.Write([]byte("\x1b[A")); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(3 * time.Second)
			for !r.sawKey("up") {
				if time.Now().After(deadline) {
					r.mu.Lock()
					got := append([]string(nil), r.keys...)
					r.mu.Unlock()
					t.Fatalf("arrow up typed without Enter never reached the TUI; keys seen: %q", got)
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}
