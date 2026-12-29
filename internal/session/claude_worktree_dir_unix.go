//go:build unix

package session

import (
	"os"

	"golang.org/x/sys/unix"
)

// dirsInside returns the names of the real directories in the directory path
// (symlinks to path are followed, symlinks in it are left out), but only when
// path lies strictly inside base; otherwise errWorktreesOutside. Everything is
// asked of the one opened directory: its real parents are followed up from the
// handle until base is met, which needs no read permission on them.
func dirsInside(path, base string) ([]string, error) {
	fail := func(op string, err error) ([]string, error) {
		return nil, &os.PathError{Op: op, Path: path, Err: err}
	}
	var fd int
	for {
		var err error
		if fd, err = unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0); err == nil {
			break
		} else if err != unix.EINTR {
			return fail("open", err)
		}
	}
	dir := os.NewFile(uintptr(fd), "worktrees") // the name is only a label
	defer dir.Close()
	inside, err := dirInside(fd, base)
	if err != nil {
		return fail("locate", err)
	}
	if !inside {
		return nil, errWorktreesOutside
	}
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return fail("read", err)
	}
	var dirs []string
	for _, name := range names {
		var st unix.Stat_t
		if err := unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err == nil && st.Mode&unix.S_IFMT == unix.S_IFDIR {
			dirs = append(dirs, name)
		} else if err != nil && err != unix.ENOENT {
			return fail("read", err)
		}
	}
	return dirs, nil
}

func dirInside(fd int, base string) (bool, error) {
	var want, last unix.Stat_t
	if err := unix.Stat(base, &want); err != nil {
		return false, err
	}
	if err := unix.Fstat(fd, &last); err != nil {
		return false, err
	}
	same := func(a, b *unix.Stat_t) bool { return a.Dev == b.Dev && a.Ino == b.Ino }
	if same(&last, &want) {
		return false, nil // base itself
	}
	for up := ".."; ; up += "/.." {
		var parent unix.Stat_t
		if err := unix.Fstatat(fd, up, &parent, 0); err != nil {
			return false, err
		}
		if same(&parent, &want) {
			return true, nil
		}
		if same(&parent, &last) {
			return false, nil // the root is its own parent
		}
		last = parent
	}
}

// entryExists reports whether path names anything, a dangling link included.
func entryExists(path string) bool {
	var st unix.Stat_t
	return unix.Lstat(path, &st) == nil
}
