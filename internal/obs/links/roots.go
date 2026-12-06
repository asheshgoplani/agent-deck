package links

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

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
//  3. The file is opened through os.OpenRoot on that real root, relative
//     to it, with O_NOFOLLOW and O_NONBLOCK: a parent directory swapped for
//     a symlink after step 2 cannot lead the open out of the root, and a
//     FIFO swapped in cannot block it.
//  4. The opened file must be a regular file and os.SameFile with a fresh
//     Lstat of the resolved path, so a file swapped after step 2 (for a
//     symlink or another file) is refused rather than read.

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

// openUnder opens rel, already resolved, under realRoot and checks that the
// open file is the regular file the resolved path names.
func openUnder(realRoot, rel string) (*os.File, error) {
	root, err := os.OpenRoot(realRoot)
	if err != nil {
		return nil, fmt.Errorf("opening transcript root: %w", ErrOutsideRoots)
	}
	defer root.Close()
	// Refuse anything but a regular file before opening it, so a device's
	// open-time side effects never run; the checks after the open decide.
	if info, err := root.Lstat(rel); err == nil {
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			return nil, ErrOutsideRoots // swapped in after resolving
		case !info.Mode().IsRegular():
			return nil, ErrNotRegular
		}
	}
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, errMissing
		}
		// os.Root refuses a path that escapes the root; O_NOFOLLOW refuses
		// a final symlink.
		return nil, ErrOutsideRoots
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("reading transcript info: %w", err)
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, ErrNotRegular
	}
	now, err := os.Lstat(filepath.Join(realRoot, rel))
	if err != nil || !os.SameFile(info, now) {
		_ = f.Close()
		return nil, ErrOutsideRoots
	}
	return f, nil
}
