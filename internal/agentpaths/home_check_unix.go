//go:build unix

package agentpaths

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode"

	"golang.org/x/sys/unix"
)

// maxSymlinkHops bounds resolveChecked the way the kernel's ELOOP limit
// bounds a path walk.
const maxSymlinkHops = 40

// checkHomeDir judges an AGENT_DECK_HOME the way OpenSSH's StrictModes judges
// ~/.ssh: nobody but this user (and root) may write the home or its
// config.toml, or replace either through a directory on the way to them.
//
//   - The path must not hold a control character: it is printed in help,
//     doctor and error messages, where one would break or forge a line.
//   - Every existing component of the literal path, of the path each symlink
//     on the way names (one hop at a time) and of the resolved target: a
//     symlink must be owned by this user or root; an ancestor directory must
//     be owned by this user or root and must not be writable by its group or
//     by others (see checkTraversal; only a root-owned sticky directory such
//     as /tmp is excused).
//   - A missing home is created 0700 (with any missing parents) only after
//     its existing ancestors passed AND the folder it would be created in,
//     reached through any links on the way, passed as a folder on the way
//     (see createHome): a refused home is never created. What was
//     created is then judged again like an existing home. So no later
//     MkdirAll with a looser mode can create it world-readable.
//   - The home (the symlink's target) must be a directory owned by this user
//     that neither its group nor others can write.
//   - An existing config.toml in it must be a regular file (a symlink is
//     judged as above, with its targets' ancestors) owned by this user that
//     neither its group nor others can write.
//
// Group write is refused whatever the group: no file or service can prove
// that a group holds nobody but this user (members come from nsswitch
// sources, systemd userdb, PAM and more), so none is trusted. With a POSIX
// ACL the group bits are the ACL mask, so a named user or group granted
// write shows up as group write and is refused too. An ACL that does not
// show in the mode bits (NFSv4 on Linux, any ACL on macOS; see
// aclWriteGrant) is read where the system exposes it.
//
// The check itself changes no mode and touches nothing inside the home
// (callers that later tighten the state roots, such as
// session.EnsureStateRootPrivate, may chmod the home to 0700). It returns the
// identity of the accepted directory.
func checkHomeDir(dir string) (fileID, error) {
	if strings.IndexFunc(dir, unicode.IsControl) >= 0 {
		return fileID{}, fmt.Errorf("%s %s contains a control character; use a path without one", HomeEnv, DisplayPath(dir))
	}
	if err := checkTraversal(dir, dir); err != nil {
		return fileID{}, err
	}
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		// The links in dir decide where the home lands: judge the folder
		// it would be created in before anything is made, and create
		// below that folder only, so a refused home is never created
		// (nor, on macOS, inherits an ACL) where another account can
		// write.
		if err := createHome(dir); err != nil {
			return fileID{}, err
		}
		if h := afterHomeCreateHook; h != nil {
			h(dir)
		}
		// Judge what now exists (a racing creator is caught here).
		if err := checkTraversal(dir, dir); err != nil {
			return fileID{}, err
		}
	}
	real, err := resolveChecked(dir, dir)
	if err != nil {
		return fileID{}, err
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
	if err := checkNotWritableByOthers(HomeEnv+" "+DisplayPath(dir), dir, real, nil, info, "another user could plant its config.toml"); err != nil {
		return fileID{}, err
	}
	if err := checkHomeConfig(dir, filepath.Join(real, homeConfigFileName)); err != nil {
		return fileID{}, err
	}
	return idOf(info), nil
}

// createHome creates the missing home dir 0700, with any missing parents,
// only below a folder that passed. The deepest existing part of dir,
// resolved one link at a time with every link and every target's ancestors
// judged (resolveChecked), is judged with its own ancestors as a folder on
// the way (checkLeftDir: owner, group or world write, the ACL on macOS and
// Linux). A folder that passes is one nobody else can write or repoint, so
// what is created in it is created 0700 and inherits no ACL entry that
// grants write (an inheritable one on that folder would have been refused).
// Any Lstat error but a missing component refuses.
//
// The missing levels are then made one at a time relative to that folder,
// opened (mkdirBelow), never by path: in a root-owned sticky folder such as
// /tmp another account may add a missing name between the check and the
// create, and a create by path would follow a link put there. A level that
// appeared in that window is not created in: nothing more is made, and the
// path is judged again from the top (so a second agent-deck creating the
// same home passes, and a planted link or folder is refused).
func createHome(dir string) error {
	for tries := 0; ; tries++ {
		if tries > 0 {
			if err := checkTraversal(dir, dir); err != nil {
				return err
			}
		}
		anc, missing := dir, []string(nil)
		for {
			_, err := os.Lstat(anc)
			if err == nil {
				break
			}
			if !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("checking %s %s: %s: %w", HomeEnv, DisplayPath(dir), DisplayPath(anc), err)
			}
			up := filepath.Dir(anc)
			if up == anc {
				return fmt.Errorf("checking %s %s: %w", HomeEnv, DisplayPath(dir), err)
			}
			missing = append([]string{filepath.Base(anc)}, missing...)
			anc = up
		}
		if len(missing) == 0 {
			return nil // it appeared meanwhile; the caller judges it
		}
		real, err := resolveChecked(dir, anc)
		if err != nil {
			return err
		}
		if err := checkLeftDir(dir, real); err != nil {
			return err
		}
		raced, err := mkdirBelow(dir, real, missing)
		if err != nil {
			return err
		}
		if !raced {
			return nil
		}
		if tries == 2 {
			return fmt.Errorf("creating %s %s: a folder on the way kept appearing while it was being created; try again", HomeEnv, DisplayPath(dir))
		}
	}
}

// homeDirOpenFlags opens a directory and nothing else, never through a link
// at the last name.
const homeDirOpenFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC

// mkdirBelow creates the names in missing, each in the one before it, the
// first in parent (a folder createHome judged), 0700. Each level is made
// with mkdirat in the opened level above and then opened with openat and
// O_NOFOLLOW, so no level is reached by path again and no link is
// followed. raced reports that a name already existed: nothing at or
// below it was created, and the caller judges the path again.
func mkdirBelow(dir, parent string, missing []string) (raced bool, err error) {
	fail := func(p string, err error) error {
		return fmt.Errorf("creating %s %s: %s: %w", HomeEnv, DisplayPath(dir), DisplayPath(p), err)
	}
	fd, err := unix.Open(parent, homeDirOpenFlags, 0)
	if err != nil {
		return false, fail(parent, err)
	}
	defer func() { unix.Close(fd) }()
	p := parent
	for i, name := range missing {
		if name == "." || name == ".." || strings.ContainsRune(name, filepath.Separator) {
			return false, fail(filepath.Join(p, name), syscall.EINVAL)
		}
		if h := beforeHomeMkdirHook; h != nil {
			h(p, name)
		}
		p = filepath.Join(p, name)
		if err := unix.Mkdirat(fd, name, 0o700); err != nil {
			if errors.Is(err, unix.EEXIST) {
				return true, nil
			}
			return false, fail(p, err)
		}
		if i == len(missing)-1 {
			break
		}
		next, err := unix.Openat(fd, name, homeDirOpenFlags, 0)
		if err != nil {
			return false, fail(p, err)
		}
		unix.Close(fd)
		fd = next
	}
	return false, nil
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

// checkNotWritableByOthers refuses an object its group or others can write;
// what names it in the message, path is how the user names it (the fix,
// chmod g-w or go-w, is given on that path), real is the object itself
// with no symlink left (f, when not nil, is it opened; its ACL is read from
// f or real), and risk says what could happen.
func checkNotWritableByOthers(what, path, real string, f *os.File, info os.FileInfo, risk string) error {
	perm := info.Mode().Perm()
	switch {
	case perm&0o002 != 0:
		return fmt.Errorf("%s is world-writable (mode %04o): %s; %s", what, perm, risk, writeFix(perm, path))
	case perm&0o020 != 0:
		return fmt.Errorf("%s is group-writable (mode %04o): %s; %s", what, perm, risk, writeFix(perm, path))
	}
	return checkNoWriteACL(what, real, f, risk)
}

// checkNoWriteACL refuses an object whose ACL lets someone other than its
// owner write it although the mode bits do not show it (see aclWriteGrant);
// an ACL that cannot be read is refused too.
func checkNoWriteACL(what, path string, f *os.File, risk string) error {
	who, err := aclWriteGrant(path, f)
	if err != nil {
		return fmt.Errorf("%s: cannot read its ACL (%v), so who else can write it is unknown; %s", what, err, aclFix(path))
	}
	if who != "" {
		return fmt.Errorf("%s has an ACL that lets %s write it: %s; %s", what, DisplayPath(who), risk, aclFix(path))
	}
	return nil
}

// writeFix is the remedy for an object whose mode perm lets its group or
// others write it: chmod g-w, or go-w when others can write too, on paths.
func writeFix(perm os.FileMode, paths ...string) string {
	verb := "chmod g-w"
	if perm&0o002 != 0 {
		verb = "chmod go-w"
	}
	for _, p := range paths {
		verb += " " + shellArg(p)
	}
	return verb
}

// shellArg prints p for a command line the user can paste: as it is when
// it needs no quoting, else in single quotes (a path with a character that
// is not printable is shown Go-quoted by DisplayPath instead).
func shellArg(p string) string {
	if d := DisplayPath(p); d != p {
		return d
	}
	if p != "" && strings.Trim(p, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-+./,:@%=") == "" {
		return p
	}
	return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'"
}

// trustedOwner reports whether uid is this user or root: the only owners
// whose symlinks and directories may sit on the way to the home.
func trustedOwner(uid uint32) bool {
	return uid == 0 || int(uid) == os.Getuid()
}

// checkTraversal checks every existing component of p from the root down,
// with Lstat, for the home dir (named in messages). A symlink component must
// have a trusted owner; every directory above p must have a trusted owner
// and must not be writable by its group or by others, unless it is owned by
// root and sticky (like /tmp: nobody else can rename this user's entries in
// it). A sticky directory this user owns is not excused: the rule for what
// the user controls is the plain one, and chmod g-w (or go-w) fixes it.
// Every writable directory on the way is named in one refusal, so one
// chmod fixes them all. p itself, when not a symlink, is left to the
// caller. The walk stops at the first missing component: what is missing
// is created 0700 later.
func checkTraversal(dir, p string) error {
	return walkTraversal(dir, p, false)
}

// checkLeftDir judges the directory d that a path walks through and then
// leaves with "..", with its ancestors, as checkTraversal judges a
// directory on the way: d is never the home nor a parent of it, so nothing
// else would judge it, yet whoever can write d (or a directory above it)
// can replace the component just walked with a link and send the ".."
// somewhere else.
func checkLeftDir(dir, d string) error {
	return walkTraversal(dir, d, true)
}

// walkTraversal is checkTraversal; with judgeLast, p itself is judged as a
// directory on the way too, and must be one.
func walkTraversal(dir, p string, judgeLast bool) error {
	var chain []string
	for q := p; ; q = filepath.Dir(q) {
		chain = append(chain, q)
		if q == filepath.Dir(q) {
			break
		}
	}
	var writable []string // directories on the way others can write
	var first error       // the refusal naming the first of them
	var modes os.FileMode // the union of their modes, for the chmod verb
	refuse := func() error {
		if first == nil {
			return nil
		}
		return fmt.Errorf("%w; %s", first, writeFix(modes, writable...))
	}
	for i := len(chain) - 1; i >= 0; i-- {
		q := chain[i]
		info, err := os.Lstat(q)
		if errors.Is(err, fs.ErrNotExist) {
			return refuse()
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
		if i == 0 && judgeLast && !info.IsDir() {
			return fmt.Errorf("checking %s %s: %s/..: %w", HomeEnv, DisplayPath(dir), DisplayPath(q), syscall.ENOTDIR)
		}
		if (i == 0 && !judgeLast) || !info.IsDir() {
			continue
		}
		if !trustedOwner(uid) {
			return fmt.Errorf("%s %s: directory %s is owned by uid %d, not %d or root: its owner could replace the home", HomeEnv, DisplayPath(dir), DisplayPath(q), uid, os.Getuid())
		}
		perm, sticky := info.Mode().Perm(), info.Mode()&fs.ModeSticky != 0
		if sticky && uid == 0 {
			continue
		}
		if perm&0o022 != 0 {
			if first == nil {
				why := "without the sticky bit"
				if sticky {
					why = "and is not owned by root (the sticky bit is trusted only on root-owned directories such as /tmp)"
				}
				first = fmt.Errorf("%s %s: directory %s is writable by group or others (mode %04o) %s: another user could replace the home", HomeEnv, DisplayPath(dir), DisplayPath(q), perm, why)
			}
			writable, modes = append(writable, q), modes|perm
			continue
		}
		if err := checkNoWriteACL(HomeEnv+" "+DisplayPath(dir)+": directory "+DisplayPath(q), q, nil, "another user could replace the home"); err != nil {
			return err
		}
	}
	return refuse()
}

// resolveChecked resolves the absolute path p one symlink at a time, the way
// the kernel walks it, and runs checkTraversal on the path each link names.
// Checking only the literal and the fully resolved path would skip the
// directory holding an intermediate link (safe/deck -> shared/cur -> real):
// whoever can write shared could repoint cur. It returns the resolved path;
// a missing component is an fs.ErrNotExist error, more than maxSymlinkHops
// links is ELOOP.
func resolveChecked(dir, p string) (string, error) {
	resolved, rest := string(filepath.Separator), p
	for hops := 0; rest != ""; {
		var name string
		name, rest, _ = strings.Cut(rest, string(filepath.Separator))
		switch name {
		case "", ".":
			continue
		case "..":
			// The kernel walks through resolved before it leaves it; see
			// checkLeftDir.
			if err := checkLeftDir(dir, resolved); err != nil {
				return "", err
			}
			resolved = filepath.Dir(resolved)
			continue
		}
		next := filepath.Join(resolved, name)
		info, err := os.Lstat(next)
		if err != nil {
			return "", fmt.Errorf("checking %s %s: %s: %w", HomeEnv, DisplayPath(dir), DisplayPath(next), err)
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			resolved = next
			continue
		}
		if hops++; hops > maxSymlinkHops {
			return "", fmt.Errorf("checking %s %s: %s: %w", HomeEnv, DisplayPath(dir), DisplayPath(p), syscall.ELOOP)
		}
		target, err := os.Readlink(next)
		if err != nil {
			return "", fmt.Errorf("checking %s %s: %s: %w", HomeEnv, DisplayPath(dir), DisplayPath(next), err)
		}
		// The directory holding this link, and the link's owner, in every
		// shape: when the previous hop named that directory itself, it was
		// left "to the caller", and an absolute or ".." target would drop it
		// from the path checked below (safe/L/cur, safe/L -> shared,
		// shared/cur -> /real).
		if err := checkTraversal(dir, next); err != nil {
			return "", err
		}
		if filepath.IsAbs(target) {
			resolved = string(filepath.Separator)
		}
		if err := checkTraversal(dir, filepath.Join(resolved, target)); err != nil {
			return "", err
		}
		rest = target + string(filepath.Separator) + rest
	}
	return resolved, nil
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
// owner, every hop's target is judged with its ancestors (resolveChecked),
// and the file it resolves to (with that file's ancestors) must be a regular
// file owned by this user that neither its group nor others can write.
// It returns the resolved file's info; a missing file is fs.ErrNotExist.
func checkTrustedFile(dir, path string) (os.FileInfo, error) {
	li, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("checking %s: %w", DisplayPath(path), err)
	}
	real := path
	if li.Mode()&fs.ModeSymlink != 0 {
		uid, _ := ownerOf(li)
		if !trustedOwner(uid) {
			return nil, fmt.Errorf("%s %s: symlink %s is owned by uid %d, not %d or root: its owner could repoint it", HomeEnv, DisplayPath(dir), DisplayPath(path), uid, os.Getuid())
		}
		if real, err = resolveChecked(dir, path); err != nil {
			return nil, err
		}
		if err := checkTraversal(dir, real); err != nil {
			return nil, err
		}
		if li, err = os.Lstat(real); err != nil {
			return nil, fmt.Errorf("checking %s: %w", DisplayPath(real), err)
		}
	}
	if err := judgeTrustedFile(path, real, nil, li); err != nil {
		return nil, err
	}
	return li, nil
}

// judgeTrustedFile applies the file rules of checkTrustedFile to info, the
// lstat of real (what path resolves to), or the fstat of f when f is not
// nil.
func judgeTrustedFile(path, real string, f *os.File, info os.FileInfo) error {
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s in %s is not a regular file (mode %v)", DisplayPath(path), HomeEnv, info.Mode())
	}
	uid, ok := ownerOf(info)
	if !ok || int(uid) != os.Getuid() {
		return fmt.Errorf("%s in %s is owned by uid %d, not %d", DisplayPath(path), HomeEnv, uid, os.Getuid())
	}
	return checkNotWritableByOthers(DisplayPath(path)+" in "+HomeEnv, path, real, f, info, "another user could change the commands it names")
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
	if err := judgeTrustedFile(path, path, f, fi); err != nil {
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
