package links

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/asheshgoplani/agent-deck/internal/recall/reader"
)

// Transcript containment. Scan reads a session's transcript only when the
// path, resolved through every symlink, is inside a Root of the session's
// tool, and it opens exactly that resolved file:
//
//  1. The path must be absolute. A path not lexically under a configured
//     or resolved root is refused without touching the filesystem.
//  2. resolveInRoots resolves the path through symlinks one component at a
//     time, starting at the real root (each Root.Dir resolved with
//     filepath.EvalSymlinks): a symlink, or a symlinked parent directory,
//     whose target leads out of the roots is refused without the target
//     being looked at. Only if a directory is swapped for a symlink while
//     this runs can one lstat pass through it to an outside path; step 3
//     never opens anything through it.
//  3. The resolved path is opened one component at a time from "/" with
//     openat and O_NOFOLLOW (O_DIRECTORY for directories): the root, a
//     parent or the file swapped for a symlink after step 2 fails the open
//     instead of being followed. O_NONBLOCK keeps a FIFO from blocking.
//  4. Before the open, fstatat on the anchored parent must show a regular
//     file; after it, fstat must show a regular file with the same device
//     and inode, so a file swapped in between is refused rather than read.
//  5. After the open, and again after the read but before anything is
//     written, a fresh anchored walk must find that same file at the
//     resolved path, so a root or parent directory renamed out of the roots
//     while the file was open is refused and nothing read from it is kept.
//
// Accepted limit: the open fd stays bound to the file confirmed inside a
// root. A process that can rename directories in a root can move that file
// out and back while it is read; user space cannot block a rename. The
// bytes read are still that one file's, and if it is outside at the final
// check nothing from the pass is stored. Nothing ensures the file stays
// inside a root during the read itself.

// lstat and readlink are the only calls the path resolution makes (tests
// wrap them to see every path it touches).
var (
	lstat    = os.Lstat
	readlink = os.Readlink
)

// errMissing is a transcript path inside a root that does not exist (yet).
var errMissing = errors.New("transcript does not exist")

// TranscriptRoots maps recall harness homes (session.RecallRoots) to the
// directories each tool keeps its transcripts in, the roots Scan accepts:
// claude <dir>/projects; codex <dir>/sessions and <dir>/archived_sessions;
// gemini <dir>/tmp; pi <dir>/agent/sessions and <dir>/agent-deck; opencode
// the storage dir itself (recall's OpenCode home is already
// <data>/opencode/storage). Homes of tools Scan does not read (Hermes) are
// left out.
func TranscriptRoots(homes []reader.Root) []Root {
	subdirs := map[string][]string{
		reader.HarnessClaude:   {"projects"},
		reader.HarnessCodex:    {"sessions", "archived_sessions"},
		reader.HarnessGemini:   {"tmp"},
		reader.HarnessPi:       {filepath.Join("agent", "sessions"), "agent-deck"},
		reader.HarnessOpenCode: {"."},
	}
	var out []Root
	for _, h := range homes {
		for _, sub := range subdirs[h.Harness] {
			out = append(out, Root{Tool: h.Harness, Dir: filepath.Join(h.Dir, sub)})
		}
	}
	return out
}

// toolRoots returns the cleaned and the symlink-resolved directories of
// tool's roots. A relative root, a missing one and one that is or resolves
// to the filesystem root are dropped.
func toolRoots(roots []Root, tool string) (configured, real []string) {
	for _, r := range roots {
		if r.Tool != tool || r.Dir == "" || strings.ContainsRune(r.Dir, 0) || !filepath.IsAbs(r.Dir) {
			continue
		}
		dir := filepath.Clean(r.Dir)
		if dir == string(filepath.Separator) {
			continue
		}
		realDir, err := filepath.EvalSymlinks(dir)
		if err != nil || !filepath.IsAbs(realDir) || realDir == string(filepath.Separator) {
			continue
		}
		configured = append(configured, dir)
		real = append(real, realDir)
	}
	return configured, real
}

// openTranscript opens path read-only under the containment rules above.
// The returned contained func repeats the last check (the file is still at
// its resolved path inside a root); Scan calls it after reading, before it
// writes anything. It returns errMissing for a path inside a root that does
// not exist, ErrOutsideRoots or ErrNotRegular for one it refuses. Errors
// never carry the path.
func openTranscript(roots []Root, tool, path string) (*os.File, func() bool, error) {
	realRoot, rel, err := resolveTranscript(roots, tool, path)
	if err != nil {
		return nil, nil, err
	}
	if afterResolve != nil {
		afterResolve()
	}
	return openUnder(realRoot, rel)
}

// resolveTranscript resolves path under the containment rules above
// (steps 1 and 2) and returns the real root it is inside and its path
// relative to that root (never "."). It opens nothing. Errors never carry
// the path.
func resolveTranscript(roots []Root, tool, path string) (string, string, error) {
	if path == "" || strings.ContainsRune(path, 0) || !filepath.IsAbs(path) {
		return "", "", ErrOutsideRoots
	}
	path = filepath.Clean(path)
	configured, realRoots := toolRoots(roots, tool)
	resolved, err := resolveInRoots(path, configured, realRoots)
	if err != nil {
		return "", "", err
	}
	for _, realRoot := range realRoots {
		if rel, ok := within(realRoot, resolved); ok && rel != "." {
			return realRoot, rel, nil
		}
	}
	return "", "", ErrOutsideRoots
}

// openDirAt opens the directory realRoot/rel ("." for the root itself), a
// path with no symlink in it at resolve time, one component at a time from
// "/" with O_DIRECTORY|O_NOFOLLOW, and returns its fd (the caller closes
// it). A component swapped for a symlink fails the open instead of being
// followed.
func openDirAt(realRoot, rel string) (int, error) {
	full := filepath.Join(realRoot, rel)
	dir, name, err := walkToParent(full)
	if err != nil {
		return -1, err
	}
	defer func() { _ = unix.Close(dir) }()
	fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, openError(err)
	}
	return fd, nil
}

// openChildDir opens the directory name inside the directory fd dir with
// O_DIRECTORY|O_NOFOLLOW: a symlink (in or out of the roots) is refused
// with ErrOutsideRoots, a missing one is errMissing.
func openChildDir(dir int, name string) (int, error) {
	if !plainName(name) {
		return -1, ErrOutsideRoots
	}
	fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, openError(err)
	}
	return fd, nil
}

// openChildFile opens the regular file name inside the directory fd dir
// read-only with O_NOFOLLOW|O_NONBLOCK: a symlink is refused with
// ErrOutsideRoots, anything not a regular file with ErrNotRegular (a FIFO
// or device is never opened), a missing file is errMissing. The returned
// file is named without its path.
func openChildFile(dir int, name string) (*os.File, error) {
	if !plainName(name) {
		return nil, ErrOutsideRoots
	}
	var st unix.Stat_t
	if err := unix.Fstatat(dir, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return nil, openError(err)
	}
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFREG:
	case unix.S_IFLNK:
		return nil, ErrOutsideRoots
	default:
		return nil, ErrNotRegular
	}
	fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, openError(err)
	}
	f := os.NewFile(uintptr(fd), "transcript")
	var after unix.Stat_t
	if err := unix.Fstat(fd, &after); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("reading transcript info: %w", err)
	}
	if after.Mode&unix.S_IFMT != unix.S_IFREG || after.Dev != st.Dev || after.Ino != st.Ino {
		_ = f.Close()
		return nil, ErrOutsideRoots // swapped between the check and the open
	}
	return f, nil
}

// plainName reports whether name is one literal path component.
func plainName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsRune(name, 0) && !strings.ContainsRune(name, filepath.Separator)
}

// maxSymlinks bounds the symlinks one resolution follows (the kernel's
// own limit is 40).
const maxSymlinks = 40

// resolveInRoots resolves the cleaned absolute path through symlinks, as
// filepath.EvalSymlinks does, without following any symlink whose target is
// outside the roots (a directory swapped for a symlink while it runs can
// still let one lstat pass through to an outside path). It starts at the real root the path is lexically under (as
// written or under a configured root, which maps to that root's real
// path) and takes one component at a time with lstat. A symlink is read
// with readlink and its target, joined to the current directory and
// cleaned, must again be lexically under a root before anything below it
// is looked at; resolution then goes on from there. So a symlink that
// leads out of the roots is refused without its target being stat'ed, and
// an existing outside path cannot be told from a missing one. It returns
// errMissing for a component that does not exist (or a file where a
// directory is needed) inside the roots, ErrOutsideRoots otherwise.
func resolveInRoots(path string, configured, realRoots []string) (string, error) {
	cur, rest, ok := startIn(path, configured, realRoots)
	if !ok {
		return "", ErrOutsideRoots
	}
	links := 0
	for len(rest) > 0 {
		name := rest[0]
		rest = rest[1:]
		if name == "" || name == "." || name == ".." {
			// Cleaned paths under a root have none of these.
			return "", ErrOutsideRoots
		}
		next := filepath.Join(cur, name)
		info, err := lstat(next)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENOTDIR) {
				return "", errMissing
			}
			return "", ErrOutsideRoots
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			if len(rest) > 0 && !info.IsDir() {
				return "", errMissing // a file where a directory is needed
			}
			cur = next
			continue
		}
		links++
		if links > maxSymlinks {
			return "", ErrOutsideRoots
		}
		target, err := readlink(next)
		if err != nil || target == "" || strings.ContainsRune(target, 0) {
			return "", ErrOutsideRoots
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(cur, target)
		}
		root, more, ok := startIn(filepath.Clean(target), configured, realRoots)
		if !ok {
			return "", ErrOutsideRoots
		}
		cur, rest = root, append(more, rest...)
	}
	return cur, nil
}

// startIn returns the real root that the cleaned absolute path p is
// lexically under, either as that real root or as the configured root it
// was resolved from, and p's components below it. It never touches the
// filesystem.
func startIn(p string, configured, realRoots []string) (string, []string, bool) {
	sep := string(filepath.Separator)
	for i, realRoot := range realRoots {
		for _, base := range []string{realRoot, configured[i]} {
			if !lexicallyWithin(base, p) {
				continue
			}
			rel := strings.TrimPrefix(p[len(base):], sep)
			if rel == "" {
				return realRoot, nil, true
			}
			return realRoot, strings.Split(rel, sep), true
		}
	}
	return "", nil, false
}

// lexicallyWithin reports whether the cleaned path p is base or below it,
// by whole path components.
func lexicallyWithin(base, p string) bool {
	return p == base || strings.HasPrefix(p, base+string(filepath.Separator))
}

// within reports whether p is root or inside it, and p relative to root.
func within(root, p string) (string, bool) {
	rel, err := filepath.Rel(root, p)
	if err != nil || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}

// openUnder opens realRoot/rel, a path with no symlink in it at resolve
// time, one component at a time from "/": every directory with openat
// O_DIRECTORY|O_NOFOLLOW, the file with O_NOFOLLOW|O_NONBLOCK|O_NOCTTY. A
// component (the root itself, a parent, or the file) swapped for a symlink
// after the resolve fails the open instead of being followed. The file is
// checked with fstatat on its anchored parent before the open (a device or
// FIFO is never opened) and with fstat after it (regular, and the same
// file). Last, a second anchored walk must find that same file (device and
// inode) at the resolved path: a root or parent directory renamed out of
// the roots after the first walk opened it fails this check, so the file is
// read only if it is inside a root after it was opened.
func openUnder(realRoot, rel string) (*os.File, func() bool, error) {
	full := filepath.Join(realRoot, rel)
	dir, name, err := walkToParent(full)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = unix.Close(dir) }()
	var before unix.Stat_t
	if err := unix.Fstatat(dir, name, &before, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return nil, nil, openError(err)
	}
	switch before.Mode & unix.S_IFMT {
	case unix.S_IFREG:
	case unix.S_IFLNK:
		return nil, nil, ErrOutsideRoots // swapped in after resolving
	default:
		return nil, nil, ErrNotRegular
	}
	fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, openError(err)
	}
	// Named without the path, so a read error never carries it.
	f := os.NewFile(uintptr(fd), "transcript")
	var after unix.Stat_t
	if err := unix.Fstat(fd, &after); err != nil {
		_ = f.Close()
		return nil, nil, fmt.Errorf("reading transcript info: %w", err)
	}
	if after.Mode&unix.S_IFMT != unix.S_IFREG {
		_ = f.Close()
		return nil, nil, ErrNotRegular
	}
	if after.Dev != before.Dev || after.Ino != before.Ino {
		_ = f.Close()
		return nil, nil, ErrOutsideRoots // swapped between the check and the open
	}
	if afterWalk != nil {
		afterWalk()
	}
	if !stillAt(full, after) {
		_ = f.Close()
		return nil, nil, ErrOutsideRoots // a directory moved out of the roots
	}
	return f, func() bool { return stillAt(full, after) }, nil
}

// stillAt reports whether a fresh anchored walk finds the file with want's
// device and inode at full.
func stillAt(full string, want unix.Stat_t) bool {
	dir, name, err := walkToParent(full)
	if err != nil {
		return false
	}
	defer func() { _ = unix.Close(dir) }()
	var now unix.Stat_t
	if err := unix.Fstatat(dir, name, &now, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return false
	}
	return now.Mode&unix.S_IFMT == unix.S_IFREG && now.Dev == want.Dev && now.Ino == want.Ino
}

// walkToParent opens the directories of the absolute, symlink-free path
// full one at a time from "/" with O_DIRECTORY|O_NOFOLLOW and returns the
// fd of its parent directory (the caller closes it) and its last component.
func walkToParent(full string) (int, string, error) {
	if !filepath.IsAbs(full) {
		return -1, "", ErrOutsideRoots
	}
	parts := strings.Split(strings.TrimPrefix(full, string(filepath.Separator)), string(filepath.Separator))
	name := parts[len(parts)-1]
	if name == "" || name == "." || name == ".." {
		return -1, "", ErrOutsideRoots
	}
	dir, err := unix.Open(string(filepath.Separator), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, "", fmt.Errorf("opening filesystem root: %w", err)
	}
	for _, part := range parts[:len(parts)-1] {
		if part == "" || part == "." || part == ".." {
			_ = unix.Close(dir)
			return -1, "", ErrOutsideRoots
		}
		next, err := unix.Openat(dir, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		_ = unix.Close(dir)
		if err != nil {
			return -1, "", openError(err)
		}
		dir = next
	}
	return dir, name, nil
}

// openError maps an openat failure: a missing component is errMissing; a
// symlink where a directory or the file was (ELOOP, ENOTDIR) or anything
// else is a refusal.
func openError(err error) error {
	if errors.Is(err, unix.ENOENT) {
		return errMissing
	}
	return ErrOutsideRoots
}
