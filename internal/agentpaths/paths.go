package agentpaths

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/sandboxguard"
)

const AppDirName = "agent-deck"

// HomeEnv names the single-directory override. When it holds an absolute
// path, that directory is agent-deck's config, data and cache dir and its
// legacy dir: every resolver in this package returns it, and neither the XDG
// base dirs nor ~/.agent-deck are consulted. It lets two decks on one machine
// keep fully separate state without overriding XDG_*, which agent-deck's tmux
// server would hand to every pane. The layout inside it is the flat legacy
// layout (config.toml, profiles/, hooks/, ... side by side); the file names
// of the three categories never collide (see migrationItems).
const HomeEnv = "AGENT_DECK_HOME"

// HomeOverride returns the cleaned $AGENT_DECK_HOME and true when it is set
// to an absolute path. An empty or relative value is ignored, the same way
// xdgDir ignores a relative $XDG_*_HOME.
func HomeOverride() (string, bool) {
	value := strings.TrimSpace(os.Getenv(HomeEnv))
	if value == "" || !filepath.IsAbs(value) {
		return "", false
	}
	return filepath.Clean(value), true
}

// homeOverrideDir is HomeOverride with the test-time real-home guard and the
// ownership and mode checks of prepareHomeDir applied.
func homeOverrideDir() (string, bool, error) {
	dir, ok := HomeOverride()
	if !ok {
		return "", false, nil
	}
	if err := ensureSafeForTest(dir); err != nil {
		return "", true, err
	}
	if err := prepareHomeDir(dir); err != nil {
		return "", true, err
	}
	return dir, true, nil
}

// S4 data-loss safeguard (2026-06-04 incident).
//
// Path resolution uses $HOME and XDG_* env vars. Under go test, a package that
// forgot testutil.IsolateHome() can otherwise resolve config, data, cache, or
// legacy paths under the developer's real home and write live user data.
//
// The guard below is intentionally test-only. Production binaries keep normal
// XDG and legacy fallback behavior; tests fail closed when a resolved
// agent-deck path lands under the OS user's real home.
var (
	unsafeTestPathWarnOnce sync.Once
	unsafeTestPathWarnMu   sync.Mutex
	unsafeTestPathWarnSink io.Writer = os.Stderr
)

func homeDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("get home dir: %w", err)
	}
	return home, nil
}

func osUserRealHome() string {
	if u, err := user.Current(); err == nil && u.HomeDir != "" {
		return filepath.Clean(u.HomeDir)
	}
	return ""
}

func pathUnderRealHome(path, realHome string) bool {
	if realHome == "" {
		return false
	}
	clean := filepath.Clean(path)
	return clean == realHome || strings.HasPrefix(clean, realHome+string(os.PathSeparator))
}

func warnUnsafeTestPathOnce(resolved string) {
	unsafeTestPathWarnMu.Lock()
	once := &unsafeTestPathWarnOnce
	sink := unsafeTestPathWarnSink
	unsafeTestPathWarnMu.Unlock()
	once.Do(func() {
		fmt.Fprintf(sink,
			"agentpaths: resolved agent-deck path under the real home (%s); "+
				"this touches REAL user data. If this is a test, it is NOT sandboxed; "+
				"call testutil.IsolateHome() in TestMain and run with a temp HOME+XDG "+
				"(2026-06-04 data-loss incident, S4).\n",
			resolved)
	})
}

// isolationRootEnvs are the base-dir env vars testutil.IsolateHome manages.
// It swaps HOME to a fresh tempdir and clears the XDG_* vars; individual tests
// then point specific XDG dirs at their own t.TempDir(), which lives under
// TMPDIR rather than under the isolated HOME. Both shapes have to count.
var isolationRootEnvs = []string{
	"HOME",
	"XDG_CONFIG_HOME",
	"XDG_DATA_HOME",
	"XDG_CACHE_HOME",
	"XDG_STATE_HOME",
}

// underIsolatedRoot reports whether resolved sits inside one of the currently
// configured isolation roots, ignoring any root that IS the passwd home (that
// is the un-isolated case the guard exists to catch).
func underIsolatedRoot(resolved string) bool {
	realHome := osUserRealHome()
	for _, env := range isolationRootEnvs {
		root := strings.TrimSpace(os.Getenv(env))
		if root == "" || !filepath.IsAbs(root) {
			continue
		}
		root = filepath.Clean(root)
		if root == realHome {
			continue
		}
		if pathUnderRealHome(resolved, root) {
			return true
		}
	}
	return false
}

func ensureSafeForTest(resolved string) error {
	if !testing.Testing() {
		return nil
	}
	// The HOME the test binary started with is a real home too, even when it
	// is not the passwd home (a sandbox that runs tests with HOME=/tmp/home).
	// sandboxguard captured it before any TestMain could swap it.
	if err := sandboxguard.Check("agent-deck path", resolved); err != nil {
		warnUnsafeTestPathOnce(resolved)
		return fmt.Errorf("agentpaths: %w (2026-06-04 data-loss incident, S4)", err)
	}
	// Honor the marker testutil.IsolateHome (internal/testutil/homeenv.go)
	// sets once it has swapped HOME+XDG — but only for a path that actually
	// resolves inside one of those isolated roots.
	//
	// The guard compares against user.Current().HomeDir, read from
	// /etc/passwd. In some build sandboxes the isolated dirs NEST inside that
	// home: the Nix sandbox puts nixbld's passwd home and TMPDIR both under
	// /build, so an isolated HOME of /build/tmp.XXXX — and any t.TempDir()
	// a test points XDG_CACHE_HOME at — is "under the real home" by prefix,
	// and every correctly-isolated test is refused.
	//
	// Checking the roots rather than trusting the marker alone keeps the guard
	// honest: a test that points HOME back at the real home to exercise the
	// refusal path is NOT isolated, marker or not, and must still be refused.
	if os.Getenv("AGENT_DECK_TEST_HOME_ISOLATED") == "1" && underIsolatedRoot(resolved) {
		return nil
	}
	if realHome := osUserRealHome(); pathUnderRealHome(resolved, realHome) {
		warnUnsafeTestPathOnce(resolved)
		return fmt.Errorf(
			"agentpaths: refusing to resolve agent-deck path under the real home %q "+
				"(resolved %q) while running under test; call testutil.IsolateHome() "+
				"in TestMain (2026-06-04 data-loss incident, S4)",
			realHome, resolved)
	}
	return nil
}

func LegacyDir() (string, error) {
	if dir, ok, err := homeOverrideDir(); ok {
		return dir, err
	}
	return HomeLegacyDir()
}

// HomeLegacyDir is ~/.agent-deck whatever AGENT_DECK_HOME says: the legacy
// root of the deck that runs without the override. Only for telling that
// deck's files apart (dir-local config discovery); resolve paths with
// LegacyDir.
func HomeLegacyDir() (string, error) {
	home, err := homeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, ".agent-deck")
	if err := ensureSafeForTest(dir); err != nil {
		return "", err
	}
	return dir, nil
}

func xdgDir(envName string, fallbackParts ...string) (string, error) {
	if dir, ok, err := homeOverrideDir(); ok {
		return dir, err
	}
	return xdgBaseDir(envName, fallbackParts...)
}

// xdgBaseDir is xdgDir without AGENT_DECK_HOME: the default deck's dir.
func xdgBaseDir(envName string, fallbackParts ...string) (string, error) {
	if value := strings.TrimSpace(os.Getenv(envName)); value != "" {
		if filepath.IsAbs(value) {
			dir := filepath.Join(value, AppDirName)
			if err := ensureSafeForTest(dir); err != nil {
				return "", err
			}
			return dir, nil
		}
	}

	home, err := homeDir()
	if err != nil {
		return "", err
	}

	parts := append([]string{home}, fallbackParts...)
	parts = append(parts, AppDirName)
	dir := filepath.Join(parts...)
	if err := ensureSafeForTest(dir); err != nil {
		return "", err
	}
	return dir, nil
}

func ConfigDir() (string, error) {
	return xdgDir("XDG_CONFIG_HOME", ".config")
}

func DataDir() (string, error) {
	return xdgDir("XDG_DATA_HOME", ".local", "share")
}

func CacheDir() (string, error) {
	return xdgDir("XDG_CACHE_HOME", ".cache")
}

// DefaultDeckCacheDir is the default deck's cache dir, whether or not
// AGENT_DECK_HOME is set: for host-wide state that belongs to the default
// deck's services (the launchd re-registration marker) and must be found by
// the default deck even when a custom deck wrote it. Without an override it
// equals CacheDir.
func DefaultDeckCacheDir() (string, error) {
	return xdgBaseDir("XDG_CACHE_HOME", ".cache")
}

func statExists(path string) (bool, error) {
	_, err := os.Stat(path)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, fmt.Errorf("stat %q: %w", path, err)
}

func cleanLocal(name string) (string, error) {
	cleaned := filepath.Clean(name)
	if cleaned == "." || !filepath.IsLocal(cleaned) {
		return "", fmt.Errorf("path must be local: %q", name)
	}
	return cleaned, nil
}

// EffectiveConfigPathIn is EffectiveConfigPath for a process started with
// XDG_CONFIG_HOME set to configHome ("" or a relative value counts as
// unset, as xdgDir does) and HOME set to home, such as the update timer's
// run: the XDG path when it exists, else the legacy one when that exists,
// else the XDG path.
func EffectiveConfigPathIn(name, configHome, home string) (string, error) {
	base := filepath.Base(name)
	dir := filepath.Join(home, ".config", AppDirName)
	if v := strings.TrimSpace(configHome); v != "" && filepath.IsAbs(v) {
		dir = filepath.Join(v, AppDirName)
	}
	xdgPath := filepath.Join(dir, base)
	legacyPath := filepath.Join(home, ".agent-deck", base)
	for _, p := range []string{xdgPath, legacyPath} {
		if err := ensureSafeForTest(p); err != nil {
			return "", err
		}
		ok, err := statExists(p)
		if err != nil {
			return "", err
		}
		if ok {
			return p, nil
		}
	}
	return xdgPath, nil
}

func EffectiveConfigPath(name string) (string, error) {
	configDir, err := ConfigDir()
	if err != nil {
		return "", err
	}
	// Config paths are leaf filenames; callers should not pass nested paths here.
	xdgPath := filepath.Join(configDir, filepath.Base(name))
	ok, err := statExists(xdgPath)
	if err != nil {
		return "", err
	}
	if ok {
		return xdgPath, nil
	}

	legacyDir, err := LegacyDir()
	if err != nil {
		return "", err
	}
	legacyPath := filepath.Join(legacyDir, filepath.Base(name))
	ok, err = statExists(legacyPath)
	if err != nil {
		return "", err
	}
	if ok {
		return legacyPath, nil
	}

	return xdgPath, nil
}

func EffectiveDataDir(markers ...string) (string, error) {
	dataDir, err := DataDir()
	if err != nil {
		return "", err
	}

	cleanMarkers := make([]string, 0, len(markers))
	for _, marker := range markers {
		if marker == "" {
			continue
		}
		cleanMarker, err := cleanLocal(marker)
		if err != nil {
			return "", err
		}
		cleanMarkers = append(cleanMarkers, cleanMarker)
	}
	if len(cleanMarkers) == 0 {
		return dataDir, nil
	}

	for _, marker := range cleanMarkers {
		ok, err := statExists(filepath.Join(dataDir, marker))
		if err != nil {
			return "", err
		}
		if ok {
			return dataDir, nil
		}
	}

	legacyDir, err := LegacyDir()
	if err != nil {
		return "", err
	}
	for _, marker := range cleanMarkers {
		ok, err := statExists(filepath.Join(legacyDir, marker))
		if err != nil {
			return "", err
		}
		if ok {
			return legacyDir, nil
		}
	}

	return dataDir, nil
}

func EffectiveDataPath(name string, markers ...string) (string, error) {
	cleanName, err := cleanLocal(name)
	if err != nil {
		return "", err
	}
	dataDir, err := EffectiveDataDir(markers...)
	if err != nil {
		return "", err
	}
	return filepath.Join(dataDir, cleanName), nil
}

func CachePath(name string) (string, error) {
	cleanName, err := cleanLocal(name)
	if err != nil {
		return "", err
	}
	cacheDir, err := CacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cacheDir, cleanName), nil
}

// ProfileRuntimeDir returns "<data dir>/runtime/profiles/<profile>", the
// per-profile directory for sockets and owner locks (the profile daemon's
// socket lives here). It creates nothing. profile must be one path segment.
func ProfileRuntimeDir(profile string) (string, error) {
	name, err := cleanLocal(profile)
	if err != nil || name != filepath.Base(name) {
		return "", fmt.Errorf("invalid profile name: %q", profile)
	}
	return EffectiveDataPath(filepath.Join("runtime", "profiles", name), "runtime")
}
