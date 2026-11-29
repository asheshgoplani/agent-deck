package main

import (
	"io"
	"os"

	"golang.org/x/term"

	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

// terminalSafe wraps w so the output of a remote command forwarded to it
// cannot drive the user's terminal (OSC 52 clipboard writes, screen clears,
// title changes, OSC 8 links, cursor moves) when w is a terminal: escape
// sequences go whole, newlines and tabs stay, a CR becomes a newline
// (termtext.Writer). A pipe or a file gets the remote's bytes unchanged, so
// scripts and --json consumers see exactly what the remote printed.
//
// The returned flush must be called once the forwarding is done: it writes
// out a UTF-8 sequence or CR the filter still holds.
func terminalSafe(w io.Writer) (io.Writer, func()) {
	if f, ok := w.(*os.File); ok && isTerminal(f) {
		sw := termtext.NewWriter(f)
		return sw, func() { _ = sw.Close() }
	}
	return w, func() {}
}

// isTerminal is a seam for tests.
var isTerminal = func(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }
