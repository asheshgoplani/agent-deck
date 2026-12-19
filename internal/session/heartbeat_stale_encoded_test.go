package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The generated unit and plist encode the script path ('%' doubled in a
// systemd unit, '&' XML-escaped in a plist), so a freshly generated daemon
// must not be reported stale just because the raw path is not in its text.
func TestHeartbeatDaemonStale_FreshUnitWithEncodedPath(t *testing.T) {
	_, _, _ = setupSessionXDGPathEnv(t)
	odd := filepath.Join(t.TempDir(), "h%n&x")
	if err := os.MkdirAll(odd, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", odd)
	t.Setenv("XDG_DATA_HOME", filepath.Join(odd, "data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(odd, "config"))
	ClearUserConfigCache()

	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "agent-deck"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	const name = "alpha"
	dir, err := ConductorNameDir(name)
	if err != nil {
		t.Fatalf("ConductorNameDir: %v", err)
	}
	if !strings.Contains(dir, "%") || !strings.Contains(dir, "&") {
		t.Fatalf("conductor dir %q lacks the characters under test", dir)
	}

	unit, err := GenerateSystemdHeartbeatService(name)
	if err != nil {
		t.Fatalf("GenerateSystemdHeartbeatService: %v", err)
	}
	svcPath, err := SystemdHeartbeatServicePath(name)
	if err != nil {
		t.Fatalf("SystemdHeartbeatServicePath: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(svcPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(svcPath, []byte(unit), 0o600); err != nil {
		t.Fatal(err)
	}
	if HeartbeatDaemonStale(name) {
		t.Errorf("HeartbeatDaemonStale = true for a freshly generated systemd unit (script path %q)", filepath.Join(dir, "heartbeat.sh"))
	}

	plist, err := GenerateHeartbeatPlist(name, 15)
	if err != nil {
		t.Fatalf("GenerateHeartbeatPlist: %v", err)
	}
	plistPath, err := HeartbeatPlistPath(name)
	if err != nil {
		t.Fatalf("HeartbeatPlistPath: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(plistPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plistPath, []byte(plist), 0o600); err != nil {
		t.Fatal(err)
	}
	if HeartbeatDaemonStale(name) {
		t.Errorf("HeartbeatDaemonStale = true for a freshly generated plist (script path %q)", filepath.Join(dir, "heartbeat.sh"))
	}

	// A daemon naming another script is still stale.
	if err := os.WriteFile(plistPath, []byte("<string>"+filepath.Join(odd, "old", "heartbeat.sh")+"</string>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !HeartbeatDaemonStale(name) {
		t.Errorf("HeartbeatDaemonStale = false for a plist naming another script")
	}
}
