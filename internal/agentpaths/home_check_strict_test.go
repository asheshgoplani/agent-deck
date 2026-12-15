//go:build unix

package agentpaths

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// mkdirMode makes dir and forces its mode past the umask.
func mkdirMode(t *testing.T, dir string, mode os.FileMode) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, mode); err != nil {
		t.Fatal(err)
	}
	// Let t.TempDir's cleanup remove what sits inside.
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	return dir
}

func writeMode(t *testing.T, path, body string, mode os.FileMode) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func wantHomeRefused(t *testing.T, home, want string) {
	t.Helper()
	t.Setenv(HomeEnv, home)
	for fn, resolve := range map[string]func() (string, error){
		"ConfigDir": ConfigDir, "DataDir": DataDir, "CacheDir": CacheDir, "LegacyDir": LegacyDir,
	} {
		if got, err := resolve(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s() = %q, %v; want an error naming %q", fn, got, err, want)
		}
	}
	if err := ValidateHome(); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("ValidateHome() = %v; want an error naming %q", err, want)
	}
}

func wantHomeAccepted(t *testing.T, home string) {
	t.Helper()
	t.Setenv(HomeEnv, home)
	if got, err := ConfigDir(); err != nil || got != home {
		t.Fatalf("ConfigDir() = %q, %v; want %q accepted", got, err, home)
	}
	if err := ValidateHome(); err != nil {
		t.Fatalf("ValidateHome() = %v; want nil", err)
	}
}

// A group member could plant config.toml in a group-writable home and run
// code as this user: refused, not just warned about, whatever the group.
func TestHomeCheck_RefusesGroupWritableHome(t *testing.T) {
	setupHome(t)
	home := mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o770)
	wantHomeRefused(t, home, "group-writable")
}

// Whoever can write an ancestor without the sticky bit can rename the home
// away and put their own in its place (OpenSSH StrictModes).
func TestHomeCheck_RefusesWritableAncestorWithoutSticky(t *testing.T) {
	for name, mode := range map[string]os.FileMode{"group": 0o770, "world": 0o777} {
		t.Run(name, func(t *testing.T) {
			setupHome(t)
			shared := mkdirMode(t, filepath.Join(t.TempDir(), "shared"), mode)
			home := mkdirMode(t, filepath.Join(shared, "deck"), 0o700)
			wantHomeRefused(t, home, "without the sticky bit")
			// A missing home is not created under such an ancestor either.
			missing := filepath.Join(shared, "new", "deck")
			wantHomeRefused(t, missing, "without the sticky bit")
			if _, err := os.Lstat(filepath.Join(shared, "new")); !os.IsNotExist(err) {
				t.Fatalf("a refused home was created anyway: lstat err = %v", err)
			}
		})
	}
}

// The sticky bit excuses a writable ancestor only when root owns it (like
// /tmp). A sticky directory the user owns and lets others write gets the
// plain rule: refused, and the fix names go-w (or g-w) on it.
func TestHomeCheck_RefusesOwnStickyWritableAncestor(t *testing.T) {
	for name, tc := range map[string]struct {
		mode os.FileMode
		verb string
	}{
		"1777": {0o777 | os.ModeSticky, "chmod go-w "},
		"1775": {0o775 | os.ModeSticky, "chmod g-w "},
	} {
		t.Run(name, func(t *testing.T) {
			setupHome(t)
			sticky := mkdirMode(t, filepath.Join(t.TempDir(), "tmp"), tc.mode)
			home := mkdirMode(t, filepath.Join(sticky, "deck"), 0o700)
			wantHomeRefused(t, home, "not owned by root")
			wantHomeRefused(t, home, tc.verb+shellArg(sticky))
		})
	}
}

func TestHomeCheck_AcceptsHomeUnderRootOwnedStickyTmp(t *testing.T) {
	setupHome(t)
	info, err := os.Stat("/tmp")
	if err != nil {
		t.Skipf("no /tmp: %v", err)
	}
	st := info.Sys().(*syscall.Stat_t)
	if st.Uid != 0 || info.Mode()&os.ModeSticky == 0 || info.Mode().Perm()&0o002 == 0 {
		t.Skipf("/tmp is not root-owned sticky world-writable (mode %v uid %d)", info.Mode(), st.Uid)
	}
	dir, err := os.MkdirTemp("/tmp", "agentpaths-home-check-")
	if err != nil {
		t.Skipf("cannot create in /tmp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	wantHomeAccepted(t, dir)
}

// The symlink's target is judged with its own ancestors: a link to a home
// in a group-writable directory is refused.
func TestHomeCheck_RefusesSymlinkIntoGroupWritableDir(t *testing.T) {
	setupHome(t)
	shared := mkdirMode(t, filepath.Join(t.TempDir(), "shared"), 0o770)
	target := mkdirMode(t, filepath.Join(shared, "deck"), 0o700)
	link := filepath.Join(t.TempDir(), "deck-link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	wantHomeRefused(t, link, "without the sticky bit")
}

// config.toml names the commands the deck runs: it must be a regular file
// only this user can write, also behind a symlink.
func TestHomeCheck_RefusesUnsafeConfig(t *testing.T) {
	t.Run("group-writable", func(t *testing.T) {
		setupHome(t)
		home := mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o700)
		writeMode(t, filepath.Join(home, "config.toml"), "", 0o660)
		wantHomeRefused(t, home, "config.toml")
	})
	t.Run("symlink to a world-writable file", func(t *testing.T) {
		setupHome(t)
		home := mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o700)
		target := writeMode(t, filepath.Join(t.TempDir(), "config.toml"), "", 0o666)
		if err := os.Symlink(target, filepath.Join(home, "config.toml")); err != nil {
			t.Fatal(err)
		}
		wantHomeRefused(t, home, "config.toml")
	})
	t.Run("symlink into a world-writable dir", func(t *testing.T) {
		setupHome(t)
		home := mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o700)
		shared := mkdirMode(t, filepath.Join(t.TempDir(), "shared"), 0o777)
		target := writeMode(t, filepath.Join(shared, "config.toml"), "", 0o600)
		if err := os.Symlink(target, filepath.Join(home, "config.toml")); err != nil {
			t.Fatal(err)
		}
		wantHomeRefused(t, home, "without the sticky bit")
	})
	t.Run("not a regular file", func(t *testing.T) {
		setupHome(t)
		home := mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o700)
		mkdirMode(t, filepath.Join(home, "config.toml"), 0o700)
		wantHomeRefused(t, home, "not a regular file")
	})
	t.Run("safe symlink accepted", func(t *testing.T) {
		setupHome(t)
		home := mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o700)
		target := writeMode(t, filepath.Join(t.TempDir(), "config.toml"), "", 0o600)
		if err := os.Symlink(target, filepath.Join(home, "config.toml")); err != nil {
			t.Fatal(err)
		}
		wantHomeAccepted(t, home)
	})
}

// A refusal is re-evaluated: fixing the mode lets the next call through.
func TestHomeCheck_DoesNotCacheErrors(t *testing.T) {
	setupHome(t)
	home := mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o777)
	wantHomeRefused(t, home, "world-writable")
	if err := os.Chmod(home, 0o700); err != nil {
		t.Fatal(err)
	}
	wantHomeAccepted(t, home)
}

// The accepted verdict belongs to the directory that was checked, not to the
// pathname: a different directory at the same path is checked again.
func TestHomeCheck_SwappedHomeIsCheckedAgain(t *testing.T) {
	setupHome(t)
	home := mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o700)
	wantHomeAccepted(t, home)
	if err := os.Rename(home, home+".old"); err != nil {
		t.Fatal(err)
	}
	mkdirMode(t, home, 0o777)
	wantHomeRefused(t, home, "world-writable")
}

// OpenHomeFile reads through the directory that was checked: a home swapped
// between the check and the open is refused instead of read.
func TestOpenHomeFile_BindsToCheckedHome(t *testing.T) {
	setupHome(t)
	home := mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o700)
	writeMode(t, filepath.Join(home, "config.toml"), "mine", 0o600)
	t.Setenv(HomeEnv, home)

	f, err := OpenHomeFile("config.toml")
	if err != nil {
		t.Fatalf("OpenHomeFile() on a safe home: %v", err)
	}
	body, _ := io.ReadAll(f)
	_ = f.Close()
	if string(body) != "mine" {
		t.Fatalf("OpenHomeFile() read %q, want %q", body, "mine")
	}

	afterHomeCheckHook = func() {
		if err := os.Rename(home, home+".old"); err != nil {
			t.Fatal(err)
		}
		mkdirMode(t, home, 0o700)
		writeMode(t, filepath.Join(home, "config.toml"), "planted", 0o600)
	}
	t.Cleanup(func() { afterHomeCheckHook = nil })
	f, err = OpenHomeFile("config.toml")
	if err == nil {
		body, _ := io.ReadAll(f)
		_ = f.Close()
		t.Fatalf("OpenHomeFile() read %q from a home swapped after the check; want a refusal", body)
	}
	if !strings.Contains(err.Error(), "changed") {
		t.Fatalf("OpenHomeFile() error = %v; want it to say the home changed", err)
	}
}

// The opened file itself is judged (fstat): a config.toml made writable by
// others after the home check is refused.
func TestOpenHomeFile_JudgesTheOpenedFile(t *testing.T) {
	setupHome(t)
	home := mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o700)
	cfg := writeMode(t, filepath.Join(home, "config.toml"), "x", 0o600)
	t.Setenv(HomeEnv, home)
	afterHomeCheckHook = func() {
		if err := os.Chmod(cfg, 0o666); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { afterHomeCheckHook = nil })
	if f, err := OpenHomeFile("config.toml"); err == nil {
		_ = f.Close()
		t.Fatal("OpenHomeFile() opened a world-writable config.toml; want a refusal")
	} else if !strings.Contains(err.Error(), "world-writable") {
		t.Fatalf("OpenHomeFile() error = %v; want world-writable refusal", err)
	}
	// A missing file reports fs.ErrNotExist so callers can fall back to defaults.
	afterHomeCheckHook = nil
	if err := os.Chmod(cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenHomeFile("missing.toml"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("OpenHomeFile(missing) error = %v; want not-exist", err)
	}
}
