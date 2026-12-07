//go:build unix

package statedb

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// withUmask sets the process umask for the test and restores it after.
func withUmask(t *testing.T, mask int) {
	t.Helper()
	old := syscall.Umask(mask)
	t.Cleanup(func() { syscall.Umask(old) })
}

func modeOf(t *testing.T, path string) os.FileMode {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat %s: %v", filepath.Base(path), err)
	}
	return fi.Mode().Perm()
}

// A state.db that Open creates is private (0600), whatever the umask, and
// so are its WAL side files. Before the fix SQLite created it 0644 under the
// usual 022 umask, and the stats security probe then reported agent-deck's
// own new profile DB as a high, new, unsafe secret_file_mode signal.
func TestOpen_NewStateDBIsPrivate(t *testing.T) {
	withUmask(t, 0o022)
	path := filepath.Join(t.TempDir(), "profiles", "p2", "state.db")
	db, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if got := modeOf(t, path); got != 0o600 {
		t.Fatalf("new state.db mode = %04o, want 0600", got)
	}
	for _, side := range []string{path + "-wal", path + "-shm"} {
		if _, err := os.Lstat(side); err == nil {
			if got := modeOf(t, side); got != 0o600 {
				t.Fatalf("%s mode = %04o, want 0600", filepath.Base(side), got)
			}
		}
	}
}

// A state.db left 0644 by an older release (and its side files) is
// tightened to 0600 the next time a writer opens it.
func TestOpen_ExistingWideStateDBIsTightened(t *testing.T) {
	withUmask(t, 0o022)
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if _, err := os.Lstat(p); err == nil {
			if err := os.Chmod(p, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	db, err = Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if _, err := os.Lstat(p); err == nil {
			if got := modeOf(t, p); got != 0o600 {
				t.Fatalf("%s mode = %04o after reopen, want 0600", filepath.Base(p), got)
			}
		}
	}
}

// Open never chmods through a symlink: a state.db that is a link keeps
// working, and the link's target keeps its own mode.
func TestOpen_SymlinkedStateDBTargetModeUntouched(t *testing.T) {
	withUmask(t, 0o022)
	dir := t.TempDir()
	target := filepath.Join(dir, "real.db")
	if err := os.WriteFile(target, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "state.db")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	db, err := Open(link)
	if err != nil {
		t.Fatalf("Open through symlink: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if got := modeOf(t, target); got != 0o644 {
		t.Fatalf("symlink target mode = %04o, want it left at 0644", got)
	}
}
