package session

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Review claude-r2 F1 (regression test from the reviewer PoC): the install report and install errors quote the
// remote-resolved $PATH binary path as the remote printed it. A remote whose
// `command -v agent-deck` resolves into a directory whose name carries an
// OSC 52 puts a real ESC into the text `remote update` prints.
const remotePathEvil = "p\x1b]52;c;cHduZWQ=\a\x1b[2J"

func remotePathEvilLayout(t *testing.T) remoteLayout {
	t.Helper()
	root := t.TempDir()
	l := remoteLayout{home: filepath.Join(root, "home"), pathDir: filepath.Join(root, remotePathEvil)}
	for _, d := range []string{l.home, l.pathDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return l
}

func TestInstallBinary_RemotePathWithControlsNotInReport(t *testing.T) {
	l := remotePathEvilLayout(t)
	configured := filepath.Join(l.home, "opt", "agent-deck")
	fakeAgentDeck(t, configured, "1.16.5", 0o755)
	fakeAgentDeck(t, filepath.Join(l.pathDir, "agent-deck"), "1.16.5", 0o755)
	r := l.runner(t, configured, noSudo)

	err := r.InstallBinary(context.Background(), []byte(fakeAgentDeckPayload("1.16.6")), "1.16.6")
	report := r.LastInstallReport()
	t.Logf("err=%q report=%q", err, report)
	if strings.ContainsRune(report, 0x1b) {
		t.Fatalf("install report (printed as the Note of remote update) holds a raw ESC: %q", report)
	}
}

func TestInstallBinary_RemotePathWithControlsNotInError(t *testing.T) {
	l := remotePathEvilLayout(t)
	configured := filepath.Join(l.home, "opt", "agent-deck")
	fakeAgentDeck(t, configured, "1.16.5", 0o755)
	onPath := filepath.Join(l.pathDir, "agent-deck")
	if err := os.WriteFile(onPath, []byte("#!/bin/sh\necho not-a-version\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := l.runner(t, configured, noSudo)

	err := r.InstallBinary(context.Background(), []byte(fakeAgentDeckPayload("1.16.6")), "1.16.6")
	if err == nil {
		t.Fatal("expected a probe error")
	}
	t.Logf("err=%q", err)
	if strings.ContainsRune(err.Error(), 0x1b) {
		t.Fatalf("install error (printed by remote update as Skipped: %%v) holds a raw ESC: %q", err)
	}
}
