// Package atomicfile provides symlink-preserving atomic file writes for
// user-managed config files.
//
// WriteFile writes to a temp file in the destination's directory and renames it
// into place. When the destination path is a symlink, the real target is
// resolved first and the write lands on that target, so the symlink itself is
// preserved — a dotfiles-managed ~/.claude/settings.json stays a symlink.
//
// This is the OPPOSITE of the intentional behavior in
// internal/session.atomicWriteFile (worker_scratch.go) and
// internal/session.writeFileDurable (inbox.go), which replace a symlink at
// the path with a regular file. Those helpers target agent-deck's own internal
// state and must not be consolidated here.
//
// The package imports only the standard library so any internal package can
// depend on it without import cycles.
package atomicfile

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// WriteFile atomically writes data to path, preserving a symlink AT path. If
// path is a symlink, the write targets the resolved real file and the link is
// left intact. For a regular or new file it behaves like a temp-file + rename.
// perm is applied to the written file.
//
// Writing across filesystems via a symlink is unsupported: os.Rename cannot
// cross filesystems, so a symlink whose target lives on a different filesystem
// than the link returns an explicit error rather than silently falling back to
// a non-atomic write.
func WriteFile(path string, data []byte, perm os.FileMode) error {
	target, err := resolveTarget(path)
	if err != nil {
		return err
	}
	return writeAtomic(target, data, perm, false)
}

// WriteFileDurable behaves like WriteFile but adds crash durability: the temp
// file is fsync'd before the rename and the target's parent directory is
// best-effort fsync'd after, so both the file contents and the rename survive a
// power loss. Use it for files where a torn or lost write on crash matters (for
// example agent-deck's own config.toml). The symlink-preserving resolution is
// identical to WriteFile.
func WriteFileDurable(path string, data []byte, perm os.FileMode) error {
	target, err := resolveTarget(path)
	if err != nil {
		return err
	}
	return writeAtomic(target, data, perm, true)
}

// WriteFileWithin is WriteFile for a file inside a directory tree someone else
// may control, such as a cloned repository. The real file it would write, after
// following every symlink on the way (the file itself and its parent
// directories), must lie under root; a link that leads outside is refused
// instead of followed, so a repository cannot point its config file at an
// unrelated file of the user. A link that stays inside root is preserved like
// WriteFile does.
func WriteFileWithin(root, path string, data []byte, perm os.FileMode) error {
	anchor, err := os.OpenRoot(filepath.Clean(root))
	if err != nil {
		return fmt.Errorf("atomicfile: open root %s: %w", root, err)
	}
	defer anchor.Close()
	rel, err := targetWithin(root, path)
	if err != nil {
		return err
	}
	return writeTempWithin(anchor, rel, data, perm)
}

// CheckWithin reports the error WriteFileWithin(root, path, ...) would refuse
// with, without writing. Callers that open a file beside path first (a lock)
// check both paths before touching either.
func CheckWithin(root, path string) error {
	_, err := targetWithin(root, path)
	return err
}

// ErrOutsideRoot is wrapped by the errors WriteFileWithin and CheckWithin
// return when the real file lies outside root, so callers can add advice.
var ErrOutsideRoot = errors.New("resolves outside the allowed directory")

// targetWithin returns a local path for use through the open root. Resolve
// existing symlinks first so even absolute links within the tree still work.
// Missing components are created later by Root.MkdirAll.
func targetWithin(root, path string) (string, error) {
	if root == "" || path == "" {
		return "", ErrOutsideRoot
	}
	root = filepath.Clean(root)
	path = filepath.Clean(path)
	if local, err := filepath.Rel(root, path); err != nil || local == "." || !filepath.IsLocal(local) {
		return "", fmt.Errorf("atomicfile: refusing to write %s outside %s: %w", path, root, ErrOutsideRoot)
	}
	target, err := resolveTarget(path)
	if err != nil {
		return "", err
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("atomicfile: resolve %s: %w", root, err)
	}
	existing := filepath.Dir(target)
	missing := filepath.Base(target)
	var firstMissing string
	realDir, err := filepath.EvalSymlinks(existing)
	for err != nil {
		if !os.IsNotExist(err) {
			return "", fmt.Errorf("atomicfile: resolve %s: %w", existing, err)
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return "", fmt.Errorf("atomicfile: resolve %s: %w", target, err)
		}
		firstMissing = filepath.Base(existing)
		missing = filepath.Join(firstMissing, missing)
		existing = parent
		realDir, err = filepath.EvalSymlinks(existing)
	}
	rel, err := filepath.Rel(realRoot, filepath.Join(realDir, missing))
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		real := filepath.Join(realDir, missing)
		if filepath.Clean(path) != filepath.Clean(target) {
			return "", fmt.Errorf("atomicfile: refusing to write %s: it is a symlink to %s, outside %s: %w",
				path, real, root, ErrOutsideRoot)
		}
		return "", fmt.Errorf("atomicfile: refusing to write %s: a symlinked parent directory puts it at %s, outside %s: %w",
			path, real, root, ErrOutsideRoot)
	}
	// EvalSymlinks also reports ENOENT for a dangling directory link.
	// Inspect the first missing component from its existing parent, even
	// when its name contains two consecutive dots.
	if firstMissing != "" {
		parent, err := os.OpenRoot(realDir)
		if err != nil {
			return "", err
		}
		defer parent.Close()
		if fi, err := parent.Lstat(firstMissing); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("atomicfile: refusing to write %s: %s is a symlink to a missing path", target, firstMissing)
		} else if err != nil && !os.IsNotExist(err) {
			return "", err
		}
	}
	return rel, nil
}

// resolveTarget returns the real file path that should be written. For a regular
// or non-existent path it returns the path unchanged. For a symlink it returns
// the resolved target so the link is preserved by a later rename onto the
// target (rename onto the link itself would replace the link).
func resolveTarget(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return path, nil
		}
		return "", fmt.Errorf("atomicfile: lstat %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return path, nil
	}
	// Symlink: resolve to the real target. EvalSymlinks follows the full chain
	// (including intermediate symlinked directories) when the target exists.
	if resolved, evalErr := filepath.EvalSymlinks(path); evalErr == nil {
		return resolved, nil
	} else if !os.IsNotExist(evalErr) {
		// A non-"not exist" failure (symlink loop / ELOOP, permission, ...) must
		// NOT fall through to a write that could clobber a link. Refuse instead.
		return "", fmt.Errorf("atomicfile: resolve symlink %s: %w", path, evalErr)
	}
	// Dangling chain: the chain ends at a missing leaf. Walk it hop-by-hop to
	// that leaf so the write lands past every symlink — a single Readlink would
	// stop at an intermediate link and the rename would clobber it.
	return resolveDanglingLeaf(path)
}

// resolveDanglingLeaf walks a chain of symlinks whose final target does not yet
// exist, following each hop (relative links resolved against the link's own
// directory) until it reaches a non-symlink or a missing leaf. It refuses
// symlink loops rather than clobbering a link.
func resolveDanglingLeaf(path string) (string, error) {
	const maxHops = 40
	current := path
	visited := make(map[string]bool, maxHops)
	for hop := 0; hop < maxHops; hop++ {
		info, err := os.Lstat(current)
		if err != nil {
			if os.IsNotExist(err) {
				return current, nil // missing leaf — safe to create here
			}
			return "", fmt.Errorf("atomicfile: lstat %s: %w", current, err)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			return current, nil // real non-symlink leaf
		}
		if visited[current] {
			return "", fmt.Errorf("atomicfile: symlink loop at %s", current)
		}
		visited[current] = true

		next, err := os.Readlink(current)
		if err != nil {
			return "", fmt.Errorf("atomicfile: readlink %s: %w", current, err)
		}
		if !filepath.IsAbs(next) {
			next = filepath.Join(filepath.Dir(current), next)
		}
		current = next
	}
	return "", fmt.Errorf("atomicfile: too many symlink hops resolving %s", path)
}

// writeAtomic writes data to target via a uniquely-named temp file in target's
// directory, then renames it onto target. The temp lives in the target's
// directory so the rename stays on one filesystem. When durable is set the temp
// is fsync'd before the rename and the parent directory is best-effort fsync'd
// after, so the contents and the rename survive a crash.
func writeAtomic(target string, data []byte, perm os.FileMode, durable bool) error {
	return writeTemp(target, data, tempOpts{perm: perm, durable: durable, dirPerm: 0o755})
}

// tempOpts configures writeTemp, the one temp-file + rename body shared by
// writeAtomic and writePrivate.
type tempOpts struct {
	perm    os.FileMode // set on the temp fd before any byte is written
	durable bool        // fsync the temp before the rename, the dir after
	dirPerm os.FileMode // mode for missing parent directories
	// beforeRename, if set, runs after the temp is written and closed, right
	// before the rename (a per-call test hook).
	beforeRename func(tmpPath, target string)
}

func writeTemp(target string, data []byte, o tempOpts) error {
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, o.dirPerm); err != nil {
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

	if err := writeAndClose(tmp, data, o.perm, o.durable); err != nil {
		return err
	}
	if o.beforeRename != nil {
		o.beforeRename(tmpPath, target)
	}

	if err := os.Rename(tmpPath, target); err != nil {
		return renameError(target, err)
	}
	committed = true

	if o.durable {
		// Best-effort directory fsync so the rename itself is durable. Some
		// filesystems reject directory fsync (EINVAL/ENOTSUP); the data fsync +
		// atomic rename already give the core guarantee, so ignore the error.
		if d, derr := os.Open(dir); derr == nil {
			_ = d.Sync()
			_ = d.Close()
		}
	}
	return nil
}

// writeTempWithin keeps creation, cleanup and rename on the same directory
// handle. Only project-scoped writes require opening the parent for reading.
func writeTempWithin(root *os.Root, target string, data []byte, perm os.FileMode) error {
	dir, name := filepath.Dir(target), filepath.Base(target)
	if !filepath.IsLocal(dir) || name == "." || !filepath.IsLocal(name) {
		return ErrOutsideRoot
	}
	if err := root.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("atomicfile: mkdir %s: %w", dir, err)
	}
	parent, err := root.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("atomicfile: open parent %s: %w", dir, err)
	}
	defer parent.Close()

	// Root has no CreateTemp. Match its exclusive creation and initial mode.
	tmpName := ".atomicfile-" + rand.Text()
	tmp, err := parent.OpenFile(tmpName, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("atomicfile: create temp in %s: %w", dir, err)
	}
	if err := writeAndClose(tmp, data, perm, false); err != nil {
		_ = parent.Remove(tmpName)
		return err
	}
	if err := parent.Rename(tmpName, name); err != nil {
		_ = parent.Remove(tmpName)
		return renameError(target, err)
	}
	return nil
}

func renameError(target string, err error) error {
	if errors.Is(err, syscall.EXDEV) {
		return fmt.Errorf("atomicfile: cross-filesystem symlink not supported for %s: %w", target, err)
	}
	return fmt.Errorf("atomicfile: rename to %s: %w", target, err)
}

func writeAndClose(tmp *os.File, data []byte, perm os.FileMode, durable bool) error {
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("atomicfile: chmod temp: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("atomicfile: write temp: %w", err)
	}
	if durable {
		if err := tmp.Sync(); err != nil {
			_ = tmp.Close()
			return fmt.Errorf("atomicfile: fsync temp: %w", err)
		}
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("atomicfile: close temp: %w", err)
	}
	return nil
}
