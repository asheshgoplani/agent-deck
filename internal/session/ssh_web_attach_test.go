package session

import (
	"slices"
	"strings"
	"testing"
)

func TestSSHRunnerWebAttachCommand(t *testing.T) {
	r := NewSSHRunner("macbook", RemoteConfig{
		Host:          "alice@macbook.ts.net",
		AgentDeckPath: "/Users/alice/.local/bin/agent-deck",
		Profile:       "work",
		SSHConfig:     "/tmp/custom_ssh_config",
	})

	cmd, err := r.WebAttachCommand("sess-123", false)
	if err != nil {
		t.Fatalf("WebAttachCommand: %v", err)
	}
	args := cmd.Args
	if len(args) < 6 || args[0] != "ssh" {
		t.Fatalf("unexpected argv: %q", args)
	}
	// Dedicated connection options must precede ControlMaster=auto from sshConnOpts.
	if args[1] != "-tt" || args[2] != "-o" || args[3] != "ControlMaster=no" || args[4] != "-o" || args[5] != "ControlPath=none" {
		t.Fatalf("expected dedicated non-mux PTY flags first, got %q", args)
	}
	if !slices.Contains(args, "BatchMode=yes") {
		t.Fatalf("expected BatchMode=yes in %q", args)
	}
	if !slices.Contains(args, "-F") || !slices.Contains(args, "/tmp/custom_ssh_config") {
		t.Fatalf("expected custom ssh_config -F flag in %q", args)
	}
	sep := slices.Index(args, "--")
	if sep < 0 || sep+2 >= len(args) {
		t.Fatalf("expected '-- <host> <remoteCmd>' in %q", args)
	}
	if args[sep+1] != "alice@macbook.ts.net" {
		t.Fatalf("host = %q, want alice@macbook.ts.net", args[sep+1])
	}
	remoteCmd := args[sep+2]
	for _, want := range []string{
		"env TERM=xterm-256color COLORTERM=truecolor",
		"/Users/alice/.local/bin/agent-deck",
		"-p 'work'",
		"'session' 'attach' 'sess-123'",
	} {
		if !strings.Contains(remoteCmd, want) {
			t.Fatalf("remoteCmd %q missing %q", remoteCmd, want)
		}
	}
	if strings.Contains(remoteCmd, "AGENTDECK_ATTACH_IGNORE_SIZE=1") {
		t.Fatalf("desktop attach unexpectedly set AGENTDECK_ATTACH_IGNORE_SIZE: %q", remoteCmd)
	}

	phoneCmd, err := r.WebAttachCommand("sess-123", true)
	if err != nil {
		t.Fatalf("WebAttachCommand(ignoreSize=true): %v", err)
	}
	phoneSep := slices.Index(phoneCmd.Args, "--")
	if phoneSep < 0 || phoneSep+2 >= len(phoneCmd.Args) {
		t.Fatalf("expected '-- <host> <remoteCmd>' in %q", phoneCmd.Args)
	}
	phoneRemoteCmd := phoneCmd.Args[phoneSep+2]
	if !strings.Contains(phoneRemoteCmd, "env TERM=xterm-256color COLORTERM=truecolor AGENTDECK_ATTACH_IGNORE_SIZE=1 ") {
		t.Fatalf("phone remoteCmd %q missing AGENTDECK_ATTACH_IGNORE_SIZE=1", phoneRemoteCmd)
	}
}

func TestSSHRunnerWebAttachCommandRejectsUnsafeInputs(t *testing.T) {
	badHost := NewSSHRunner("bad", RemoteConfig{Host: "-oProxyCommand=evil"})
	if _, err := badHost.WebAttachCommand("sess-123", false); err == nil {
		t.Fatal("expected option-shaped host to be rejected")
	}

	goodHost := NewSSHRunner("ok", RemoteConfig{Host: "alice@box.ts.net"})
	for _, badID := range []string{"", "-flag", "a;whoami", "../escape", "has space"} {
		if _, err := goodHost.WebAttachCommand(badID, true); err == nil {
			t.Fatalf("expected sessionID %q to be rejected", badID)
		}
	}
}
