package atomicfile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// privateMaxPerm is the widest mode WritePrivate ever gives a file: owner read
// and write. User config files (settings.json with hooks and env values,
// config.toml with provider tokens, their backups) must not be readable by
// other users.
const privateMaxPerm os.FileMode = 0o600

// WritePrivate atomically and durably writes data to path, a user config file
// that may hold tokens, so it is never readable by group or others.
//
// The written file's mode is 0600 for a new file; an existing file keeps a
// stricter mode (0400 stays 0400) but is never left wider than 0600 (0644
// becomes 0600): the mode is the existing permission bits masked with 0600.
// The temp file is created in the target's directory with O_CREATE|O_EXCL and
// mode 0600 and is chmod'ed through its descriptor to the final mode before
// any byte is written, then fsync'd and renamed. Nothing is chmod'ed after the
// rename, so a target that is removed or replaced while WritePrivate runs can
// never end up wider than 0600.
//
// A symlink at path is followed and preserved, exactly like WriteFile.
func WritePrivate(path string, data []byte) error {
	return writePrivate(path, data, true, nil)
}

// ReplacePrivate is WritePrivate for a path whose symlink, if any, must not be
// followed: the entry at path itself is replaced. Callers that refuse a
// symlink (and check that before calling) use it so a link that appears in
// between is replaced rather than written through.
func ReplacePrivate(path string, data []byte) error {
	return writePrivate(path, data, false, nil)
}

// privateHooks are test-only points inside one writePrivate call. They are
// passed per call, never stored in a package variable.
type privateHooks struct {
	// afterMode runs once the final mode is decided, before the temp file
	// exists.
	afterMode func(target string, mode os.FileMode)
	// beforeRename runs after the temp file is written, synced and closed,
	// right before it is renamed onto target.
	beforeRename func(tmpPath, target string)
}

func writePrivate(path string, data []byte, follow bool, hooks *privateHooks) error {
	target := path
	if follow {
		resolved, err := resolveTarget(path)
		if err != nil {
			return err
		}
		target = resolved
	}
	mode, err := privateMode(target, follow)
	if err != nil {
		return err
	}
	if hooks != nil && hooks.afterMode != nil {
		hooks.afterMode(target, mode)
	}

	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("atomicfile: mkdir %s: %w", dir, err)
	}
	// os.CreateTemp opens with O_RDWR|O_CREATE|O_EXCL and mode 0600, so the
	// temp file is private from the moment it exists.
	tmp, err := os.CreateTemp(dir, ".atomicfile-*")
	if err != nil {
		return fmt.Errorf("atomicfile: create temp in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("atomicfile: chmod temp: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("atomicfile: write temp: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("atomicfile: fsync temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("atomicfile: close temp: %w", err)
	}
	if hooks != nil && hooks.beforeRename != nil {
		hooks.beforeRename(tmpPath, target)
	}
	if err := os.Rename(tmpPath, target); err != nil {
		if errors.Is(err, syscall.EXDEV) {
			return fmt.Errorf("atomicfile: cross-filesystem symlink not supported for %s: %w", target, err)
		}
		return fmt.Errorf("atomicfile: rename to %s: %w", target, err)
	}
	committed = true
	// Best-effort directory fsync so the rename itself is durable.
	if d, derr := os.Open(dir); derr == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// privateMode is the mode WritePrivate gives target: 0600 when it does not
// exist (or is not a regular file), else its permission bits masked with
// 0600. follow=false looks at the entry itself (Lstat) rather than a link's
// target.
func privateMode(target string, follow bool) (os.FileMode, error) {
	stat := os.Stat
	if !follow {
		stat = os.Lstat
	}
	info, err := stat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return privateMaxPerm, nil
		}
		return 0, fmt.Errorf("atomicfile: stat %s: %w", target, err)
	}
	if !info.Mode().IsRegular() {
		return privateMaxPerm, nil
	}
	return info.Mode().Perm() & privateMaxPerm, nil
}
