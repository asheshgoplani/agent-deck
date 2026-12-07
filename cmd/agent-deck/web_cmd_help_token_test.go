package main

import (
	"errors"
	"flag"
	"io"
	"os"
	"strings"
	"testing"
)

// W-3: the help must not teach an inline, guessable token for a LAN bind.
func TestWebHelp_ExposedExampleUsesTokenFile(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	_, perr := parseWebCommandOptions([]string{"--help"})
	os.Stdout = old
	_ = w.Close()
	out, _ := io.ReadAll(r)
	if !errors.Is(perr, flag.ErrHelp) {
		t.Fatalf("parse --help: %v", perr)
	}
	help := string(out)
	if strings.Contains(help, "--token secret") {
		t.Fatalf("help still shows an inline weak token example:\n%s", help)
	}
	if !strings.Contains(help, "--listen 0.0.0.0:8420 --token-file") {
		t.Fatalf("help should show the --token-file LAN example:\n%s", help)
	}
}
