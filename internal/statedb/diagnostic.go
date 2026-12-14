package statedb

import (
	"errors"
	"os"
	"path/filepath"
)

// InspectIdle runs a diagnostic only on a quiescent main database. Even a
// mode=ro WAL reader can create sidecars or pin a checkpoint. Never join the
// WAL, and discard results if a writer appeared during the immutable read.
// Callers must ignore all results on error.
func InspectIdle(path string, read func(*StateDB) error) error {
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	before, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !before.Mode().IsRegular() || !idleDatabase(path) {
		return errors.New("profile database is busy or unavailable")
	}
	db, err := OpenReadOnly(path)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	if err := read(db); err != nil {
		return err
	}
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) || before.Size() != after.Size() ||
		!before.ModTime().Equal(after.ModTime()) || !idleDatabase(path) {
		return errors.New("profile database changed during inspection")
	}
	return nil
}

func idleDatabase(path string) bool {
	// A truncated WAL has no frames. Its shared-memory index may
	// still exist, but the main file contains every committed row.
	for _, suffix := range []string{"-wal", "-journal"} {
		info, err := os.Lstat(path + suffix)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() || info.Size() != 0 {
			return false
		}
	}
	return true
}
