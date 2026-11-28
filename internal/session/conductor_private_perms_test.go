//go:build unix

package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// withUmask022 runs the test under the common default umask so the checks
// below see what a real first run would create.
func withUmask022(t *testing.T) {
	t.Helper()
	old := syscall.Umask(0o022)
	t.Cleanup(func() { syscall.Umask(old) })
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("%s mode = %o, want %o", path, got, want)
	}
}

// TestConductorSetupFirstRunCreatesPrivateDirs: when `conductor setup` is the
// very first agent-deck command, the data root and the conductor dirs do not
// exist yet. They hold bridge.log (chat text and replies), so they must be
// created owner-only, not world-readable.
func TestConductorSetupFirstRunCreatesPrivateDirs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	xdgData := filepath.Join(home, "xdg-data")
	t.Setenv("XDG_DATA_HOME", xdgData)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg-config"))
	withUmask022(t)

	// Same order as `agent-deck conductor setup`.
	if err := InstallSharedConductorInstructions(ConductorAgentClaude, ""); err != nil {
		t.Fatalf("InstallSharedConductorInstructions: %v", err)
	}
	if err := InstallPolicyMD(""); err != nil {
		t.Fatalf("InstallPolicyMD: %v", err)
	}
	if err := InstallLearningsMD(); err != nil {
		t.Fatalf("InstallLearningsMD: %v", err)
	}
	if err := SetupConductor("demo", "default", false, true, "", "", "", "", nil, ""); err != nil {
		t.Fatalf("SetupConductor: %v", err)
	}
	if err := InstallBridgeScript(); err != nil {
		t.Fatalf("InstallBridgeScript: %v", err)
	}

	base, err := ConductorDir()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(base, xdgData+string(os.PathSeparator)) {
		t.Fatalf("conductor dir %s is not under the temp XDG data dir", base)
	}
	assertMode(t, filepath.Join(xdgData, "agent-deck"), 0o700)
	assertMode(t, base, 0o700)
	assertMode(t, filepath.Join(base, "demo"), 0o700)
}

// TestBridgeServiceUnitsSetPrivateUmask: systemd and launchd create
// bridge.log for the bridge's stdout with the service umask, so the
// generated units must set an owner-only umask.
func TestBridgeServiceUnitsSetPrivateUmask(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "xdg-data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg-config"))
	if findPython3() == "" {
		t.Skip("python3 not found; unit generation needs it")
	}
	unit, err := GenerateSystemdBridgeService()
	if err != nil {
		t.Fatalf("GenerateSystemdBridgeService: %v", err)
	}
	if !strings.Contains(unit, "\nUMask=0077\n") {
		t.Errorf("systemd bridge unit has no UMask=0077:\n%s", unit)
	}
	plist, err := GenerateLaunchdPlist()
	if err != nil {
		t.Fatalf("GenerateLaunchdPlist: %v", err)
	}
	if !strings.Contains(plist, "<key>Umask</key>\n    <integer>63</integer>") {
		t.Errorf("launchd bridge plist has no Umask 63 (0077):\n%s", plist)
	}
}

// TestEmbeddedBridgeLogIsPrivate: the bridge opens <conductor>/bridge.log
// itself when run by hand. A new log must be created 0600, and a log left
// world-readable by an older version must be tightened to 0600 on start.
func TestEmbeddedBridgeLogIsPrivate(t *testing.T) {
	py := findPython3()
	if py == "" {
		t.Skip("python3 not found; cannot exercise the embedded bridge")
	}
	withUmask022(t)
	modDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(modDir, "bridge.py"), []byte(conductorBridgePy), 0o600); err != nil {
		t.Fatalf("write temp bridge.py: %v", err)
	}
	script := `
import sys, types
sys.modules.setdefault("toml", types.SimpleNamespace(load=lambda *a, **k: {}))
sys.path.insert(0, sys.argv[1])
import bridge
bridge.log.info("bridge log perms check")
`
	for _, existing := range []bool{false, true} {
		condDir := t.TempDir()
		logPath := filepath.Join(condDir, "bridge.log")
		if existing {
			if err := os.WriteFile(logPath, []byte("old\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(logPath, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command(py, "-I", "-c", script, modDir)
		cmd.Env = append(os.Environ(), "HOME="+t.TempDir(), "AGENT_DECK_CONDUCTOR_DIR="+condDir)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("bridge import failed: %v\n%s", err, out)
		}
		assertMode(t, logPath, 0o600)
	}
}
