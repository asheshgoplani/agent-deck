package store

import (
	"errors"
	"fmt"
	"os"
	"sync"
)

// Serialize creation through the close of the new file. Closing a second
// descriptor on an existing database or -shm can release SQLite's POSIX
// locks for the entire process, so tighten existing files by path.
var createMu sync.Mutex

// prepareDatabase runs before SQLite opens the writer. New WAL and SHM
// files inherit the database mode. Old ones can outlive a previous run.
func prepareDatabase(path string) error {
	createMu.Lock()
	defer createMu.Unlock()

	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	switch {
	case err == nil:
		if err := errors.Join(f.Chmod(0o600), f.Close()); err != nil {
			return err
		}
	case errors.Is(err, os.ErrExist):
		if err := tightenFile(path); err != nil {
			return err
		}
	default:
		return err
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if err := tightenFile(path + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func tightenFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	if info.Mode().Perm() != 0o600 {
		return os.Chmod(path, 0o600)
	}
	return nil
}
