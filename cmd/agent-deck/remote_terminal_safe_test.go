package main

import (
	"io"
	"os"
	"testing"
)

// terminalSafe filters a terminal, flushes at the end, and leaves pipes and
// files byte-exact.
func TestTerminalSafe_FiltersTerminalsOnly(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	raw := "a\x1b]8;;file:///x\x1b\\link\x1b]8;;\x1b\\\x1b[31m\r\nb\r"

	w, flush := terminalSafe(f)
	_, _ = io.WriteString(w, raw)
	flush()
	data, _ := os.ReadFile(f.Name())
	if string(data) != raw {
		t.Fatalf("a file got %q, want the bytes unchanged", data)
	}

	orig := isTerminal
	isTerminal = func(*os.File) bool { return true }
	defer func() { isTerminal = orig }()
	g, err := os.CreateTemp(t.TempDir(), "tty")
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	w, flush = terminalSafe(g)
	_, _ = io.WriteString(w, raw)
	flush()
	data, _ = os.ReadFile(g.Name())
	if want := "alink\nb\n"; string(data) != want {
		t.Fatalf("a terminal got %q, want %q", data, want)
	}
}
