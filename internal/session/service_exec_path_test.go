package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// systemd unescapes "$$" to "$" only where it substitutes variables, which
// is the arguments of an ExecStart= command line, never its first word (the
// program to execute; systemd.service(5)). A '$' in the program path must
// therefore be written as is, while a '$' in an argument is still doubled.
func TestSystemdExecStart_ProgramPathKeepsSingleDollar(t *testing.T) {
	_, _, _ = setupSessionXDGPathEnv(t)
	odd := filepath.Join(t.TempDir(), "h$x")
	if err := os.MkdirAll(odd, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", odd)
	t.Setenv("XDG_DATA_HOME", filepath.Join(odd, "data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(odd, "config"))
	ClearUserConfigCache()

	bin := filepath.Join(odd, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	agentDeck := filepath.Join(bin, "agent-deck")
	if err := os.WriteFile(agentDeck, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if got := FindAgentDeck(); got != agentDeck {
		t.Fatalf("FindAgentDeck = %q, want %q", got, agentDeck)
	}

	condDir, err := ConductorDir()
	if err != nil {
		t.Fatalf("ConductorDir: %v", err)
	}
	python := filepath.Join(condDir, "venv", "bin", "python3")
	if err := os.MkdirAll(filepath.Dir(python), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(python, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(condDir, "alpha"), 0o700); err != nil {
		t.Fatal(err)
	}

	doubled := func(p string) string { return strings.ReplaceAll(p, "$", "$$") }

	notifier, err := GenerateSystemdTransitionNotifierService()
	if err != nil {
		t.Fatalf("GenerateSystemdTransitionNotifierService: %v", err)
	}
	orders, err := GenerateSystemdOrdersService()
	if err != nil {
		t.Fatalf("GenerateSystemdOrdersService: %v", err)
	}
	bridge, err := GenerateSystemdBridgeService()
	if err != nil {
		t.Fatalf("GenerateSystemdBridgeService: %v", err)
	}
	heartbeat, err := GenerateSystemdHeartbeatService("alpha")
	if err != nil {
		t.Fatalf("GenerateSystemdHeartbeatService: %v", err)
	}

	for _, tc := range []struct {
		unit, name, want string
	}{
		{notifier, "notify daemon", `ExecStart="` + agentDeck + `" notify-daemon`},
		{orders, "orders service", `ExecStart="` + agentDeck + `" orders tick`},
		{bridge, "bridge", `ExecStart="` + python + `" "` + doubled(filepath.Join(condDir, "bridge.py")) + `"`},
		{heartbeat, "heartbeat", `ExecStart=/bin/bash "` + doubled(filepath.Join(condDir, "alpha", "heartbeat.sh")) + `"`},
	} {
		if !strings.Contains(tc.unit, tc.want+"\n") && !strings.Contains(tc.unit, tc.want+" ") {
			t.Errorf("%s unit lacks %q; ExecStart line: %q", tc.name, tc.want, execStartLine(tc.unit))
		}
	}
}

// An ordinary program path is written exactly as before.
func TestSystemdExecStart_PlainProgramPathUnchanged(t *testing.T) {
	_, _, _ = setupSessionXDGPathEnv(t)
	bin := t.TempDir()
	agentDeck := filepath.Join(bin, "agent-deck")
	if err := os.WriteFile(agentDeck, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	unit, err := GenerateSystemdTransitionNotifierService()
	if err != nil {
		t.Fatalf("GenerateSystemdTransitionNotifierService: %v", err)
	}
	if got, want := execStartLine(unit), `ExecStart="`+agentDeck+`" notify-daemon`; got != want {
		t.Errorf("ExecStart line = %q, want %q", got, want)
	}
}

func execStartLine(unit string) string {
	for _, line := range strings.Split(unit, "\n") {
		if strings.HasPrefix(line, "ExecStart=") {
			return line
		}
	}
	return ""
}
