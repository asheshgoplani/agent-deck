//go:build unix

package agentpaths

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"unicode"
)

// Seams for the private-group lookups (tests fake the accounts).
var (
	homeCurrentUser   = user.Current
	homeLookupGroupID = user.LookupGroupId
	homePasswdPath    = "/etc/passwd"
	homeGroupPath     = "/etc/group"
	homeNSSwitchPath  = "/etc/nsswitch.conf"
)

// maxSymlinkHops bounds resolveChecked the way the kernel's ELOOP limit
// bounds a path walk.
const maxSymlinkHops = 40

// privateGroupHint ends a group-write refusal (never a world-write one): on
// a user-private-group host (umask 002) the refusal would otherwise read as
// a false positive.
const privateGroupHint = "(group write is accepted only when the group is your own private group)"

// checkHomeDir judges an AGENT_DECK_HOME the way OpenSSH's StrictModes judges
// ~/.ssh: nobody but this user (and root) may write the home or its
// config.toml, or replace either through a directory on the way to them.
//
//   - The path must not hold a control character: it is printed in help,
//     doctor and error messages, where one would break or forge a line.
//   - Every existing component of the literal path, of the path each symlink
//     on the way names (one hop at a time) and of the resolved target: a
//     symlink must be owned by this user or root; an ancestor directory must
//     be owned by this user or root, and when others can write it, or a
//     group other than the user's private group (see privateGroup) can, it
//     must also be sticky (like /tmp), so nobody else can rename this user's
//     entries in it.
//   - A missing home is created 0700 (with any missing parents) after its
//     existing ancestors passed, so no later MkdirAll with a looser mode can
//     create it world-readable.
//   - The home (the symlink's target) must be a directory owned by this user
//     that others cannot write, nor a group other than the user's private
//     group.
//   - An existing config.toml in it must be a regular file (a symlink is
//     judged as above, with its targets' ancestors) owned by this user that
//     others cannot write, nor a group other than the user's private group.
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
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fileID{}, fmt.Errorf("creating %s %s: %w", HomeEnv, DisplayPath(dir), err)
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

// checkNotWritableByOthers refuses a world-writable object, and a
// group-writable one unless its group is the user's private group; what
// names it in the message, hint says what to do.
func checkNotWritableByOthers(what string, info os.FileInfo, hint string) error {
	perm := info.Mode().Perm()
	if perm&0o002 != 0 {
		return fmt.Errorf("%s is world-writable (mode %04o): %s", what, perm, hint)
	}
	if perm&0o020 != 0 && !privateGroupOf(info) {
		return fmt.Errorf("%s is group-writable (mode %04o): %s %s", what, perm, hint, privateGroupHint)
	}
	return nil
}

// privateGroupOf reports whether info's group is the user's private group.
func privateGroupOf(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && privateGroup(st.Gid)
}

// privateGroup reports whether gid is the user's private group, the
// Debian/Ubuntu USERGROUPS_ENAB layout behind umask 002, where every
// directory the user makes is 0775 and every file 0664. Group write there
// gives nobody else access, so it is accepted like the user's own (as
// Debian's OpenSSH does for StrictModes, which likewise never trusts the
// group's name). All of these must hold:
//
//   - gid is the user's primary gid from the passwd entry (not merely the
//     process gid);
//   - the account database is local files only (privateGroupDBLocal): an
//     LDAP/sssd/NIS source could add a member these scans cannot see;
//   - /etc/group has an entry for gid, and no entry for gid lists a member
//     other than the user;
//   - no /etc/passwd entry other than the user's has gid as its primary gid.
//
// The group's name is not evidence: a group named after the user can still
// hold another account (usermod -aG, or a shared primary gid). Whatever
// cannot be determined (a failed lookup, a group missing from /etc/group, an
// unreadable or NIS-included passwd or group file, a non-local account
// source) counts as shared, so the object is refused.
func privateGroup(gid uint32) bool {
	u, err := homeCurrentUser()
	want := strconv.FormatUint(uint64(gid), 10)
	if err != nil || u.Gid != want || u.Username == "" {
		return false
	}
	if _, err := homeLookupGroupID(want); err != nil {
		return false
	}
	if !privateGroupDBLocal() {
		return false
	}
	found := false
	ok := scanColonFile(homeGroupPath, func(f []string) bool {
		// name:password:gid:member,member
		if len(f) < 4 || f[2] != want {
			return true
		}
		found = true
		for _, m := range strings.Split(f[3], ",") {
			if m != "" && m != u.Username {
				return false
			}
		}
		return true
	})
	if !ok || !found {
		return false
	}
	return scanColonFile(homePasswdPath, func(f []string) bool {
		// name:password:uid:gid:...
		return len(f) < 4 || f[3] != want || f[0] == u.Username
	})
}

// localAccountSources are the nsswitch.conf sources whose accounts the
// passwd and group scans see, or that only serve ids outside the ranges of
// regular accounts: "files" and "compat" read /etc/passwd and /etc/group
// (NIS "+"/"-" lines in them are refused by scanColonFile), and "systemd"
// serves systemd's dynamic and homed users, whose gids come from their own
// reserved ranges and are never shared with a regular account.
var localAccountSources = map[string]bool{"files": true, "compat": true, "systemd": true}

// privateGroupDBLocal reports whether the passwd and group databases come
// only from local sources (see localAccountSources), per nsswitch.conf. With
// no nsswitch.conf, only Linux is files-only (musl, or glibc's default);
// elsewhere (macOS Directory Services) the accounts cannot all be read.
func privateGroupDBLocal() bool {
	data, err := os.ReadFile(homeNSSwitchPath)
	if errors.Is(err, fs.ErrNotExist) {
		return runtime.GOOS == "linux"
	}
	if err != nil {
		return false
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		db, sources, ok := strings.Cut(line, ":")
		db = strings.TrimSpace(db)
		if !ok || (db != "passwd" && db != "group") {
			continue
		}
		seen[db] = true
		inAction := false
		for _, s := range strings.Fields(sources) {
			// [NOTFOUND=return] and the like are actions, not sources.
			if strings.HasPrefix(s, "[") {
				inAction = true
			}
			if inAction {
				inAction = !strings.HasSuffix(s, "]")
				continue
			}
			if !localAccountSources[s] {
				return false
			}
		}
	}
	// A database with no line uses glibc's default, which is files only on
	// Linux.
	return runtime.GOOS == "linux" || (seen["passwd"] && seen["group"])
}

// scanColonFile calls fn with the fields of each entry of a passwd-style
// file until fn returns false. It reports whether every entry passed; an
// unreadable file does not, nor one with an NIS include line ("+" or "-"
// prefix), whose entries live elsewhere.
func scanColonFile(path string, fn func(fields []string) bool) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if line[0] == '+' || line[0] == '-' {
			return false
		}
		if !fn(strings.Split(line, ":")) {
			return false
		}
	}
	return sc.Err() == nil
}

// trustedOwner reports whether uid is this user or root: the only owners
// whose symlinks and directories may sit on the way to the home.
func trustedOwner(uid uint32) bool {
	return uid == 0 || int(uid) == os.Getuid()
}

// checkTraversal checks every existing component of p from the root down,
// with Lstat, for the home dir (named in messages). A symlink component must
// have a trusted owner; every directory above p must have a trusted owner
// and, when others can write it, or a group other than the user's private
// group can, the sticky bit. p itself, when not a symlink, is left to the
// caller. The walk stops at the first missing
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
		if info.Mode()&fs.ModeSticky != 0 {
			continue
		}
		if perm&0o002 != 0 {
			return fmt.Errorf("%s %s: directory %s is writable by group or others (mode %04o) without the sticky bit: another user could replace the home; chmod go-w it", HomeEnv, DisplayPath(dir), DisplayPath(q), perm)
		}
		if perm&0o020 != 0 && !privateGroupOf(info) {
			return fmt.Errorf("%s %s: directory %s is writable by group or others (mode %04o) without the sticky bit: another user could replace the home; chmod go-w it %s", HomeEnv, DisplayPath(dir), DisplayPath(q), perm, privateGroupHint)
		}
	}
	return nil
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
// file owned by this user that others cannot write, nor a group other than
// the user's private group.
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
		real, err := resolveChecked(dir, path)
		if err != nil {
			return nil, err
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
