//go:build unix

package session

import (
	"fmt"
	"os"
	"syscall"
)

// tightenPrivateDir sets path to conductorDirPerm when it is a real directory
// owned by the current user that others can access. The dir is opened with
// O_NOFOLLOW and changed through that descriptor, so a symlink swapped in
// after the check is not followed.
func tightenPrivateDir(path string) error {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		// ELOOP (a symlink) or ENOTDIR: not ours to change.
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Getuid() {
		return nil
	}
	if info.Mode().Perm()&0o077 == 0 {
		return nil
	}
	if err := f.Chmod(conductorDirPerm); err != nil {
		return fmt.Errorf("tighten mode: %w", err)
	}
	return nil
}

// openPrivateLogFile opens path for appending, creating it 0600, without
// following a symlink in its last component (ELOOP) and without blocking on
// a FIFO.
func openPrivateLogFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
}
