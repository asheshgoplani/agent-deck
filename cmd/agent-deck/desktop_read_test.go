package main

import (
	"io"
	"os"
	"path/filepath"

	"strings"
	"testing"

	"github.com/creack/pty"
)

func TestDesktopReadPrompt(t *testing.T) {
	for _, tc := range []struct {
		input, action, reply string
		enabled              bool
	}{
		{"r\nHello $(ignored)\n", "r", "Hello $(ignored)", true},
		{"o\n", "o", "", false},
		{"q\n", "", "", true},
		{"r\nno\n", "", "", false},
		{"r\n  \n", "", "", true},
	} {
		var out strings.Builder
		action, reply := desktopReadPrompt(strings.NewReader(tc.input), &out, "test\x1b[2J", strings.Repeat("x", 4500)+"\nend\x1b]52;c;AAAA\a", tc.enabled)
		if action != tc.action || reply != tc.reply {
			t.Errorf("input %q gave %q %q", tc.input, action, reply)
		}
		if !strings.Contains(out.String(), strings.Repeat("x", 4500)+"\nend") || strings.ContainsAny(out.String(), "\x1b\a") {
			t.Error("shortened reply or unsafe control sequence")
		}
	}
}

func TestDesktopReadOpenInheritsTTY(t *testing.T) {
	master, tty, err := pty.Open()
	if err != nil {
		t.Skipf("pty unavailable: %v", err)
	}
	defer master.Close()
	defer tty.Close()
	exe := filepath.Join(t.TempDir(), "viewer")
	script := `#!/bin/sh
[ "$*" = "-p work session focus --attach local-id" ] && [ -t 0 ] && [ -t 1 ] && [ -t 2 ]
`
	if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := desktopReadCommand(exe, "work", "local-id", "o", "", tty, tty, tty).Run(); err != nil {
		t.Fatalf("focus must inherit the terminal: %v", err)
	}
	reply := desktopReadCommand(exe, "work", "local-id", "r", "private answer", tty, tty, tty)
	data, err := io.ReadAll(reply.Stdin)
	if err != nil || string(data) != "private answer" || strings.Contains(strings.Join(reply.Args, " "), "private answer") {
		t.Fatal("reply must travel on stdin only")
	}
}
