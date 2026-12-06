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
//  2. filepath.EvalSymlinks resolves the path; the real path must be inside
//     a real root (each Root.Dir resolved the same way) by whole path
//     components. A symlink, or a symlinked parent directory, that leads
//     out of the roots is refused, as is a dangling one.
//  3. The resolved path is opened one component at a time from "/" with
//     openat and O_NOFOLLOW (O_DIRECTORY for directories): the root, a
//     parent or the file swapped for a symlink after step 2 fails the open
//     instead of being followed. O_NONBLOCK keeps a FIFO from blocking.
//  4. Before the open, fstatat on the anchored parent must show a regular
//     file; after it, fstat must show a regular file with the same device
//     and inode, so a file swapped in between is refused rather than read.

// errMissing is a transcript path inside a root that does not exist (yet).
var errMissing = errors.New("transcript does not exist")

// TranscriptRoots maps recall harness homes (session.RecallRoots) to the
// directories each tool keeps its transcripts in, the roots Scan accepts:
// claude <dir>/projects; codex <dir>/sessions and <dir>/archived_sessions;
// gemini <dir>/tmp; pi <dir>/agent/sessions and <dir>/agent-deck. Homes of
// tools Scan does not read are left out.
func TranscriptRoots(homes []reader.Root) []Root {
	subdirs := map[string][]string{
		reader.HarnessClaude: {"projects"},
		reader.HarnessCodex:  {"sessions", "archived_sessions"},
		reader.HarnessGemini: {"tmp"},
		reader.HarnessPi:     {filepath.Join("agent", "sessions"), "agent-deck"},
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

// openTranscript opens path read-only under the containment rules above. It
// returns errMissing for a path inside a root that does not exist,
// ErrOutsideRoots or ErrNotRegular for one it refuses. Errors never carry
// the path.
func openTranscript(roots []Root, tool, path string) (*os.File, error) {
	if path == "" || strings.ContainsRune(path, 0) || !filepath.IsAbs(path) {
		return nil, ErrOutsideRoots
	}
	path = filepath.Clean(path)
	configured, realRoots := toolRoots(roots, tool)
	base, ok := lexicalBase(path, configured, realRoots)
	if !ok {
		return nil, ErrOutsideRoots
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, missingAnswer(path, base, realRoots)
	}
	for _, realRoot := range realRoots {
		if rel, ok := within(realRoot, resolved); ok && rel != "." {
			if afterResolve != nil {
				afterResolve()
			}
			return openUnder(realRoot, rel)
		}
	}
	return nil, ErrOutsideRoots
}

// lexicalBase returns the configured or resolved root the cleaned path is
// lexically under, without touching the filesystem.
func lexicalBase(path string, sets ...[]string) (string, bool) {
	for _, set := range sets {
		for _, root := range set {
			if lexicallyWithin(root, path) {
				return root, true
			}
		}
	}
	return "", false
}

// missingAnswer answers for a path that does not resolve: errMissing only
// when the nearest existing parent resolves inside a root and the path
// itself does not exist; anything that exists but will not resolve (a
// dangling symlink at any depth) or leads outside is ErrOutsideRoots. The
// walk never leaves base.
func missingAnswer(path, base string, realRoots []string) error {
	for p := path; lexicallyWithin(base, p); p = filepath.Dir(p) {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			if p == path {
				return ErrOutsideRoots
			}
			for _, realRoot := range realRoots {
				if _, ok := within(realRoot, real); ok {
					return errMissing
				}
			}
			return ErrOutsideRoots
		}
		if _, err := os.Lstat(p); err == nil || !errors.Is(err, fs.ErrNotExist) {
			return ErrOutsideRoots
		}
	}
	return ErrOutsideRoots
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
// after the resolve fails the open instead of being followed, so nothing
// outside the resolved path is ever opened. The file is checked with
// fstatat on its anchored parent before the open (a device or FIFO is never
// opened) and with fstat after it (regular, and the same file).
func openUnder(realRoot, rel string) (*os.File, error) {
	full := filepath.Join(realRoot, rel)
	if !filepath.IsAbs(full) {
		return nil, ErrOutsideRoots
	}
	parts := strings.Split(strings.TrimPrefix(full, string(filepath.Separator)), string(filepath.Separator))
	dir, err := unix.Open(string(filepath.Separator), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("opening filesystem root: %w", err)
	}
	defer func() { _ = unix.Close(dir) }()
	for _, name := range parts[:len(parts)-1] {
		if name == "" || name == "." || name == ".." {
			return nil, ErrOutsideRoots
		}
		next, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return nil, openError(err)
		}
		_ = unix.Close(dir)
		dir = next
	}
	name := parts[len(parts)-1]
	if name == "" || name == "." || name == ".." {
		return nil, ErrOutsideRoots
	}
	var before unix.Stat_t
	if err := unix.Fstatat(dir, name, &before, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return nil, openError(err)
	}
	switch before.Mode & unix.S_IFMT {
	case unix.S_IFREG:
	case unix.S_IFLNK:
		return nil, ErrOutsideRoots // swapped in after resolving
	default:
		return nil, ErrNotRegular
	}
	fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, openError(err)
	}
	var after unix.Stat_t
	if err := unix.Fstat(fd, &after); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("reading transcript info: %w", err)
	}
	if after.Mode&unix.S_IFMT != unix.S_IFREG {
		_ = unix.Close(fd)
		return nil, ErrNotRegular
	}
	if after.Dev != before.Dev || after.Ino != before.Ino {
		_ = unix.Close(fd)
		return nil, ErrOutsideRoots // swapped between the check and the open
	}
	return os.NewFile(uintptr(fd), full), nil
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
