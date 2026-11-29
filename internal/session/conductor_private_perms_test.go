//go:build unix

package session

import (
	"errors"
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

// TestConductorSetupTightensExistingDirs: MkdirAll only sets the mode on dirs
// it creates, so an install an older version laid out 0755 must have its
// data root and conductor dirs tightened to 0700 on the next setup. A
// symlinked conductor dir is not followed: its target keeps its mode.
func TestConductorSetupTightensExistingDirs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	xdgData := filepath.Join(home, "xdg-data")
	t.Setenv("XDG_DATA_HOME", xdgData)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg-config"))
	withUmask022(t)

	root := filepath.Join(xdgData, "agent-deck")
	base := filepath.Join(root, "conductor")
	demo := filepath.Join(base, "demo")
	if err := os.MkdirAll(demo, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{xdgData, root, base, demo} {
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	shared := filepath.Join(home, "shared-target")
	if err := os.Mkdir(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(shared, filepath.Join(base, "linked")); err != nil {
		t.Fatal(err)
	}

	if got, err := ConductorDir(); err != nil || got != base {
		t.Fatalf("ConductorDir() = %q, %v; want %q", got, err, base)
	}
	if err := SetupConductor("demo", "default", false, true, "", "", "", "", nil, ""); err != nil {
		t.Fatalf("SetupConductor: %v", err)
	}
	if err := InstallBridgeScript(); err != nil {
		t.Fatalf("InstallBridgeScript: %v", err)
	}
	if err := ensureConductorDir(filepath.Join(base, "linked")); err != nil {
		t.Fatalf("ensureConductorDir(linked): %v", err)
	}

	assertMode(t, root, 0o700)
	assertMode(t, base, 0o700)
	assertMode(t, demo, 0o700)
	assertMode(t, shared, 0o755)
}

// TestEmbeddedBridgeSkipsLogItCannotSecure: when bridge.log cannot be made
// owner-only (here it is a symlink, which the bridge must not follow), the
// bridge must not write chat text into it, and must say so on stdout.
func TestEmbeddedBridgeSkipsLogItCannotSecure(t *testing.T) {
	py := findPython3()
	if py == "" {
		t.Skip("python3 not found; cannot exercise the embedded bridge")
	}
	withUmask022(t)
	modDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(modDir, "bridge.py"), []byte(conductorBridgePy), 0o600); err != nil {
		t.Fatalf("write temp bridge.py: %v", err)
	}
	condDir := t.TempDir()
	target := filepath.Join(t.TempDir(), "elsewhere.log")
	if err := os.WriteFile(target, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(condDir, "bridge.log")); err != nil {
		t.Fatal(err)
	}
	script := `
import sys, types
sys.modules.setdefault("toml", types.SimpleNamespace(load=lambda *a, **k: {}))
sys.path.insert(0, sys.argv[1])
import bridge
bridge.log.info("secret chat line")
`
	cmd := exec.Command(py, "-I", "-c", script, modDir)
	cmd.Env = append(os.Environ(), "HOME="+t.TempDir(), "AGENT_DECK_CONDUCTOR_DIR="+condDir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bridge import failed: %v\n%s", err, out)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "secret chat line") {
		t.Errorf("bridge logged chat text through a bridge.log it could not secure:\n%s", data)
	}
	if !strings.Contains(string(out), "not logging to it") {
		t.Errorf("bridge did not report that file logging is off:\n%s", out)
	}
}

// TestEmbeddedBridgeLogFailsClosedWithoutNoFollow: where os.O_NOFOLLOW does
// not exist the bridge cannot open bridge.log safely, so it must not log to
// the file at all rather than open it in a way that follows a symlink.
func TestEmbeddedBridgeLogFailsClosedWithoutNoFollow(t *testing.T) {
	py := findPython3()
	if py == "" {
		t.Skip("python3 not found; cannot exercise the embedded bridge")
	}
	withUmask022(t)
	modDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(modDir, "bridge.py"), []byte(conductorBridgePy), 0o600); err != nil {
		t.Fatalf("write temp bridge.py: %v", err)
	}
	condDir := t.TempDir()
	script := `
import os, sys, types
del os.O_NOFOLLOW
sys.modules.setdefault("toml", types.SimpleNamespace(load=lambda *a, **k: {}))
sys.path.insert(0, sys.argv[1])
import bridge
bridge.log.info("secret chat line")
`
	cmd := exec.Command(py, "-I", "-c", script, modDir)
	cmd.Env = append(os.Environ(), "HOME="+t.TempDir(), "AGENT_DECK_CONDUCTOR_DIR="+condDir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bridge import failed: %v\n%s", err, out)
	}
	if data, err := os.ReadFile(filepath.Join(condDir, "bridge.log")); err == nil && strings.Contains(string(data), "secret chat line") {
		t.Errorf("bridge logged to bridge.log without a no-follow open:\n%s", data)
	}
	if !strings.Contains(string(out), "not logging to it") {
		t.Errorf("bridge did not report that file logging is off:\n%s", out)
	}
}

// TestPrepareBridgeLogRefusesSymlink: the service manager appends bridge
// output to <conductor>/bridge.log, so a bridge.log that is a symlink must be
// refused, and its target must be neither chmodded nor kept as the log.
func TestPrepareBridgeLogRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "elsewhere.log")
	if err := os.WriteFile(target, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o644); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "bridge.log")
	if err := os.Symlink(target, logPath); err != nil {
		t.Fatal(err)
	}
	if err := ensurePrivateLogFile(logPath); err == nil {
		t.Errorf("ensurePrivateLogFile accepted a symlinked bridge.log")
	}
	assertMode(t, target, 0o644)

	// A regular world-readable log is still tightened.
	plain := filepath.Join(dir, "plain.log")
	if err := os.WriteFile(plain, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(plain, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ensurePrivateLogFile(plain); err != nil {
		t.Fatalf("ensurePrivateLogFile(plain): %v", err)
	}
	assertMode(t, plain, 0o600)
}

// TestEnsurePrivateLogFile_ReturnsCloseError: the log is opened for writing,
// so a failed Close is reported, not dropped.
func TestEnsurePrivateLogFile_ReturnsCloseError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bridge.log")
	closeErr := errors.New("close failed")
	orig := closePrivateLogFile
	closePrivateLogFile = func(f *os.File) error {
		_ = f.Close()
		return closeErr
	}
	t.Cleanup(func() { closePrivateLogFile = orig })

	err := ensurePrivateLogFile(path)
	if !errors.Is(err, closeErr) {
		t.Fatalf("ensurePrivateLogFile = %v, want the close error", err)
	}
	assertMode(t, path, 0o600)
}
