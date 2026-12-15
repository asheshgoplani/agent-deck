//go:build unix

package agentpaths

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// checkHomeDir judges an AGENT_DECK_HOME the way OpenSSH's StrictModes judges
// ~/.ssh: nobody but this user (and root) may write the home or its
// config.toml, or replace either through a directory on the way to them.
//
//   - Every existing component of the literal path and of its
//     symlink-resolved target: a symlink must be owned by this user or root;
//     an ancestor directory must be owned by this user or root, and when
//     group or others can write it, it must also be sticky (like /tmp), so
//     nobody else can rename this user's entries in it.
//   - A missing home is created 0700 (with any missing parents) after its
//     existing ancestors passed, so no later MkdirAll with a looser mode can
//     create it world-readable.
//   - The home (the symlink's target) must be a directory owned by this user
//     that neither group nor others can write.
//   - An existing config.toml in it must be a regular file (a symlink is
//     judged as above, with its target's ancestors) owned by this user that
//     neither group nor others can write.
//
// An existing home's mode is never changed, and nothing inside it is touched.
// It returns the identity of the accepted directory.
func checkHomeDir(dir string) (fileID, error) {
	if err := checkTraversal(dir, dir); err != nil {
		return fileID{}, err
	}
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fileID{}, fmt.Errorf("creating %s %s: %w", HomeEnv, DisplayPath(dir), err)
		}
		// Judge what now exists (a racing creator is caught here).
		if err := checkTraversal(dir, dir); err != nil {
			return fileID{}, err
		}
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return fileID{}, fmt.Errorf("checking %s %s: %w", HomeEnv, DisplayPath(dir), err)
	}
	if real != dir {
		if err := checkTraversal(dir, real); err != nil {
			return fileID{}, err
		}
	}
	info, err := os.Lstat(real)
	if err != nil {
		return fileID{}, fmt.Errorf("checking %s %s: %w", HomeEnv, DisplayPath(dir), err)
	}
	if !info.IsDir() {
		return fileID{}, fmt.Errorf("%s %s is not a directory", HomeEnv, DisplayPath(dir))
	}
	if err := checkHomeOwner(dir, info); err != nil {
		return fileID{}, err
	}
	if err := checkNotWritableByOthers(HomeEnv+" "+DisplayPath(dir), info, "another user could plant its config.toml; chmod 700 it"); err != nil {
		return fileID{}, err
	}
	if err := checkHomeConfig(dir, filepath.Join(real, homeConfigFileName)); err != nil {
		return fileID{}, err
	}
	return idOf(info), nil
}

func checkHomeOwner(dir string, info os.FileInfo) error {
	uid, ok := ownerOf(info)
	if !ok {
		return fmt.Errorf("%s %s: owner unknown", HomeEnv, DisplayPath(dir))
	}
	if int(uid) != os.Getuid() {
		return fmt.Errorf("%s %s is owned by uid %d, not %d", HomeEnv, DisplayPath(dir), uid, os.Getuid())
	}
	return nil
}

// checkNotWritableByOthers refuses a group- or world-writable object; what
// names it in the message, hint says what to do.
func checkNotWritableByOthers(what string, info os.FileInfo, hint string) error {
	perm := info.Mode().Perm()
	if perm&0o002 != 0 {
		return fmt.Errorf("%s is world-writable (mode %04o): %s", what, perm, hint)
	}
	if perm&0o020 != 0 {
		return fmt.Errorf("%s is group-writable (mode %04o): %s", what, perm, hint)
	}
	return nil
}

// trustedOwner reports whether uid is this user or root: the only owners
// whose symlinks and directories may sit on the way to the home.
func trustedOwner(uid uint32) bool {
	return uid == 0 || int(uid) == os.Getuid()
}

// checkTraversal checks every existing component of p from the root down,
// with Lstat, for the home dir (named in messages). A symlink component must
// have a trusted owner; every directory above p must have a trusted owner
// and, when group or others can write it, the sticky bit. p itself, when not
// a symlink, is left to the caller. The walk stops at the first missing
// component: what is missing is created 0700 later.
func checkTraversal(dir, p string) error {
	var chain []string
	for q := p; ; q = filepath.Dir(q) {
		chain = append(chain, q)
		if q == filepath.Dir(q) {
			break
		}
	}
	for i := len(chain) - 1; i >= 0; i-- {
		q := chain[i]
		info, err := os.Lstat(q)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("checking %s %s: %s: %w", HomeEnv, DisplayPath(dir), DisplayPath(q), err)
		}
		uid, ok := ownerOf(info)
		if !ok {
			return fmt.Errorf("%s %s: owner of %s unknown", HomeEnv, DisplayPath(dir), DisplayPath(q))
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			if !trustedOwner(uid) {
				return fmt.Errorf("%s %s: symlink %s is owned by uid %d, not %d or root: its owner could repoint it", HomeEnv, DisplayPath(dir), DisplayPath(q), uid, os.Getuid())
			}
			continue
		}
		if i == 0 || !info.IsDir() {
			continue
		}
		if !trustedOwner(uid) {
			return fmt.Errorf("%s %s: directory %s is owned by uid %d, not %d or root: its owner could replace the home", HomeEnv, DisplayPath(dir), DisplayPath(q), uid, os.Getuid())
		}
		perm := info.Mode().Perm()
		if perm&0o022 != 0 && info.Mode()&fs.ModeSticky == 0 {
			return fmt.Errorf("%s %s: directory %s is writable by group or others (mode %04o) without the sticky bit: another user could replace the home; chmod go-w it", HomeEnv, DisplayPath(dir), DisplayPath(q), perm)
		}
	}
	return nil
}

// checkHomeConfig judges an existing config.toml at cfg (see checkHomeDir).
// A missing one is fine.
func checkHomeConfig(dir, cfg string) error {
	_, err := checkTrustedFile(dir, cfg)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// checkTrustedFile judges the file at path: a symlink must have a trusted
// owner, and the file it resolves to (with that file's ancestors) must be a
// regular file owned by this user that neither group nor others can write.
// It returns the resolved file's info; a missing file is fs.ErrNotExist.
func checkTrustedFile(dir, path string) (os.FileInfo, error) {
	li, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("checking %s: %w", DisplayPath(path), err)
	}
	if li.Mode()&fs.ModeSymlink != 0 {
		uid, _ := ownerOf(li)
		if !trustedOwner(uid) {
			return nil, fmt.Errorf("%s %s: symlink %s is owned by uid %d, not %d or root: its owner could repoint it", HomeEnv, DisplayPath(dir), DisplayPath(path), uid, os.Getuid())
		}
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			return nil, fmt.Errorf("checking %s: %w", DisplayPath(path), err)
		}
		if err := checkTraversal(dir, real); err != nil {
			return nil, err
		}
		if li, err = os.Lstat(real); err != nil {
			return nil, fmt.Errorf("checking %s: %w", DisplayPath(real), err)
		}
	}
	if err := judgeTrustedFile(path, li); err != nil {
		return nil, err
	}
	return li, nil
}

// judgeTrustedFile applies the file rules of checkTrustedFile to info, the
// (l)stat or fstat of what path names.
func judgeTrustedFile(path string, info os.FileInfo) error {
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s in %s is not a regular file (mode %v)", DisplayPath(path), HomeEnv, info.Mode())
	}
	uid, ok := ownerOf(info)
	if !ok || int(uid) != os.Getuid() {
		return fmt.Errorf("%s in %s is owned by uid %d, not %d", DisplayPath(path), HomeEnv, uid, os.Getuid())
	}
	return checkNotWritableByOthers(DisplayPath(path)+" in "+HomeEnv, info, "another user could change the commands it names; chmod 600 it")
}

// OpenHomeFile opens name (a file directly in the active AGENT_DECK_HOME,
// such as config.toml) bound to the home that passed the check: it opens the
// home with os.OpenRoot, refuses it unless it is still the directory that
// was checked (device and inode), opens name through it, and judges the
// opened file itself (fstat: regular, owned by this user, not writable by
// group or others). A symlinked name is judged like checkHomeDir judges
// config.toml. A missing file is reported as fs.ErrNotExist.
func OpenHomeFile(name string) (*os.File, error) {
	dir, ok := HomeOverride()
	if !ok {
		return nil, fmt.Errorf("opening %s: %s is not set", name, HomeEnv)
	}
	if err := ensureSafeForTest(dir); err != nil {
		return nil, err
	}
	if name != filepath.Base(name) || name == "." || name == ".." {
		return nil, fmt.Errorf("opening %s in %s: not a file name", name, HomeEnv)
	}
	want, err := validatedHome(dir)
	if err != nil {
		return nil, err
	}
	if h := afterHomeCheckHook; h != nil {
		h()
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("opening %s %s: %w", HomeEnv, DisplayPath(dir), err)
	}
	defer root.Close()
	ri, err := root.Stat(".")
	if err != nil {
		return nil, fmt.Errorf("checking %s %s: %w", HomeEnv, DisplayPath(dir), err)
	}
	if idOf(ri) != want {
		homeDirChecked.CompareAndDelete(dir, want)
		return nil, fmt.Errorf("%s %s changed after it was checked; refusing to read it", HomeEnv, DisplayPath(dir))
	}
	path := filepath.Join(dir, name)
	li, err := root.Lstat(name)
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", DisplayPath(path), err)
	}
	var f *os.File
	if li.Mode()&fs.ModeSymlink != 0 {
		// os.Root refuses a link that leaves the home; judge its target the
		// way the home check does and open that.
		info, err := checkTrustedFile(dir, path)
		if err != nil {
			return nil, err
		}
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			return nil, fmt.Errorf("opening %s: %w", DisplayPath(path), err)
		}
		if f, err = os.Open(real); err != nil {
			return nil, fmt.Errorf("opening %s: %w", DisplayPath(path), err)
		}
		if fi, err := f.Stat(); err != nil || idOf(fi) != idOf(info) {
			_ = f.Close()
			return nil, fmt.Errorf("%s changed after it was checked; refusing to read it", DisplayPath(path))
		}
	} else if f, err = root.Open(name); err != nil {
		return nil, fmt.Errorf("opening %s: %w", DisplayPath(path), err)
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("checking %s: %w", DisplayPath(path), err)
	}
	if err := judgeTrustedFile(path, fi); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func ownerOf(info os.FileInfo) (uint32, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return st.Uid, true
}

func idOf(info os.FileInfo) fileID {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fileID{}
	}
	return fileID{dev: uint64(st.Dev), ino: uint64(st.Ino)} //nolint:unconvert // Dev and Ino widths differ by platform
}

// statID is the identity of what path resolves to (symlinks followed).
func statID(path string) (fileID, error) {
	info, err := os.Stat(path)
	if err != nil {
		return fileID{}, err
	}
	return idOf(info), nil
}
