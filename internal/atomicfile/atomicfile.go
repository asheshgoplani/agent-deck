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
//
// Whoever controls the tree can also change it while this runs. The check
// alone would not hold then: a directory swapped for a link after it would take
// the write along. So root is opened first and the write goes through that
// handle, which never leaves it.
func WriteFileWithin(root, path string, data []byte, perm os.FileMode) error {
	anchor, err := openAnchor(root)
	if err != nil {
		return err
	}
	defer anchor.Close()
	rel, err := targetWithin(anchor, root, path)
	if err != nil {
		return err
	}
	return writeTempWithin(anchor, rel, data, perm)
}

// CheckWithin reports the error WriteFileWithin(root, path, ...) would refuse
// with, without writing. Callers that open a file beside path first (a lock)
// check both paths before touching either.
func CheckWithin(root, path string) error {
	anchor, err := openAnchor(root)
	if err != nil {
		return err
	}
	defer anchor.Close()
	_, err = targetWithin(anchor, root, path)
	return err
}

func openAnchor(root string) (*os.Root, error) {
	if root == "" {
		return nil, fmt.Errorf("atomicfile: no root directory given: %w", ErrOutsideRoot)
	}
	anchor, err := os.OpenRoot(filepath.Clean(root))
	if err != nil {
		return nil, fmt.Errorf("atomicfile: open root %s: %w", root, err)
	}
	return anchor, nil
}

// resolveWithinTarget is resolveTarget followed by canonicalTarget, so the
// containment check and the rename see exactly the same path.
func resolveWithinTarget(path string) (string, error) {
	target, err := resolveTarget(path)
	if err != nil {
		return "", err
	}
	return canonicalTarget(target)
}

// canonicalTarget returns target with its directory resolved the way the
// kernel would resolve it: component by component, each symlink followed
// before a later ".." applies. A
// symlink target can hold "dirlink/../name"; filepath.Dir and filepath.Join
// clean that lexically to a different directory than the one os.Rename
// reaches, so the containment check would judge one file and the write would
// create another. The result is realDir/base, where realDir is resolved
// through every existing component and only plain names follow it, so
// filepath.Dir(result) and os.Rename(_, result) agree. Any resolution error,
// or a "." or ".." among the components that do not exist yet, is refused.
func canonicalTarget(target string) (string, error) {
	dir, base := splitRaw(target)
	if base == "" || base == "." || base == ".." {
		return "", fmt.Errorf("atomicfile: refusing to write %s: it does not name a file", target)
	}
	realDir, err := resolveDir(dir)
	if err != nil {
		return "", fmt.Errorf("atomicfile: resolve %s: %w", target, err)
	}
	return filepath.Join(realDir, base), nil
}

// splitRaw splits p before its last element without cleaning, so any ".." in
// the directory part is left for resolveDir to apply after symlinks.
func splitRaw(p string) (dir, base string) {
	vol := filepath.VolumeName(p)
	i := len(p) - 1
	for i >= len(vol) && !os.IsPathSeparator(p[i]) {
		i--
	}
	base = p[i+1:]
	dir = p[:i+1]
	if dir == vol {
		dir += "."
	}
	return dir, base
}

// resolveDir resolves dir with filepath.EvalSymlinks, which works component
// by component like the kernel. Components that do not exist yet are kept as
// written after the deepest existing ancestor (writeTemp creates them); a "."
// or ".." among them has no kernel meaning yet and is refused.
func resolveDir(dir string) (string, error) {
	var missing []string
	for {
		resolved, err := filepath.EvalSymlinks(dir)
		if err == nil {
			return filepath.Join(append([]string{resolved}, missing...)...), nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		trimmed := dir
		for len(trimmed) > 1 && os.IsPathSeparator(trimmed[len(trimmed)-1]) {
			trimmed = trimmed[:len(trimmed)-1]
		}
		parent, name := splitRaw(trimmed)
		switch {
		case name == "" || parent == dir:
			return "", err
		case name == "." || name == "..":
			return "", fmt.Errorf("%q follows a missing directory in %s: %w", name, dir, err)
		}
		missing = append([]string{name}, missing...)
		dir = parent
	}
}

// ErrOutsideRoot is wrapped by the errors WriteFileWithin and CheckWithin
// return when the real file lies outside root, so callers can add advice.
var ErrOutsideRoot = errors.New("resolves outside the allowed directory")

// targetWithin returns the real file path names, relative to root, for use
// through anchor (root, opened). It is an error unless that file, with every
// existing ancestor resolved through symlinks, lies under root (also resolved).
// Components that do not exist yet are kept as written; writeTempWithin creates
// them as real directories.
func targetWithin(anchor *os.Root, root, path string) (string, error) {
	target, err := resolveWithinTarget(path)
	if err != nil {
		return "", err
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("atomicfile: resolve %s: %w", root, err)
	}
	existing := filepath.Dir(target)
	missing := filepath.Base(target)
	firstMissing := ""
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
	real := filepath.Join(realDir, missing)
	rel, err := filepath.Rel(realRoot, real)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		if filepath.Clean(path) != filepath.Clean(target) {
			return "", fmt.Errorf("atomicfile: refusing to write %s: it is a symlink to %s, outside %s: %w",
				path, real, root, ErrOutsideRoot)
		}
		return "", fmt.Errorf("atomicfile: refusing to write %s: a symlinked parent directory puts it at %s, outside %s: %w",
			path, real, root, ErrOutsideRoot)
	}
	if firstMissing != "" {
		// A dangling symlink also resolves as "does not exist". It is not a
		// missing directory: following it could create directories wherever it
		// points, so refuse it.
		link, err := filepath.Rel(realRoot, filepath.Join(realDir, firstMissing))
		if err != nil {
			return "", fmt.Errorf("atomicfile: resolve %s: %w", target, err)
		}
		fi, err := anchor.Lstat(link)
		if err != nil && !os.IsNotExist(err) {
			return "", fmt.Errorf("atomicfile: lstat %s: %w", link, err)
		}
		if err == nil && fi.Mode()&os.ModeSymlink != 0 {
			dest, _ := anchor.Readlink(link)
			return "", fmt.Errorf("atomicfile: refusing to write %s: %s is a symlink to the missing path %s",
				target, filepath.Join(root, link), dest)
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
	// stop at an intermediate link and the rename would clobber it. The leaf
	// may hold a raw "dirlink/.."; canonicalTarget resolves it so the temp
	// file and the rename land in the same, real directory.
	leaf, err := resolveDanglingLeaf(path)
	if err != nil {
		return "", err
	}
	return canonicalTarget(leaf)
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
		// Resolve the link's directory from the raw string: filepath.Dir would
		// clean a "dirlink/.." left by an earlier hop before dirlink is followed.
		rawDir, base := splitRaw(current)
		dir, err := filepath.EvalSymlinks(rawDir)
		if err != nil {
			return "", fmt.Errorf("atomicfile: resolve parent of %s: %w", current, err)
		}
		canonical := filepath.Join(dir, base)
		if visited[canonical] {
			return "", fmt.Errorf("atomicfile: symlink loop at %s", current)
		}
		visited[canonical] = true

		next, err := os.Readlink(current)
		if err != nil {
			return "", fmt.Errorf("atomicfile: readlink %s: %w", current, err)
		}
		if !filepath.IsAbs(next) {
			// Join the raw strings, not filepath.Join: cleaning would collapse
			// "dirlink/.." in the link's target before the kernel follows
			// dirlink. The next hop and the final canonicalTarget resolve it.
			if !os.IsPathSeparator(dir[len(dir)-1]) {
				dir += string(filepath.Separator)
			}
			next = dir + next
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

	if err := fillAndClose(tmp, data, o.perm, o.durable); err != nil {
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

// writeTempWithin is writeTemp for rel below the open root. Creating the
// parents, the temp file, the rename and the cleanup all go through directory
// handles, so nothing that changes in the tree meanwhile can lead them out of
// root.
func writeTempWithin(root *os.Root, rel string, data []byte, perm os.FileMode) error {
	dir, name := filepath.Dir(rel), filepath.Base(rel)
	if err := root.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("atomicfile: mkdir %s: %w", dir, err)
	}
	parent, err := root.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("atomicfile: open parent %s: %w", dir, err)
	}
	defer parent.Close()

	// os.Root has no CreateTemp; this matches its exclusive creation and mode.
	tmpName := ".atomicfile-" + rand.Text()
	tmp, err := parent.OpenFile(tmpName, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("atomicfile: create temp in %s: %w", dir, err)
	}
	if err := fillAndClose(tmp, data, perm, false); err != nil {
		_ = parent.Remove(tmpName)
		return err
	}
	if err := parent.Rename(tmpName, name); err != nil {
		_ = parent.Remove(tmpName)
		return renameError(rel, err)
	}
	return nil
}

// fillAndClose sets perm on the open temp file before any byte is written,
// writes data, fsyncs it when durable is set, and closes it.
func fillAndClose(tmp *os.File, data []byte, perm os.FileMode, durable bool) error {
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

func renameError(target string, err error) error {
	if errors.Is(err, syscall.EXDEV) {
		return fmt.Errorf("atomicfile: cross-filesystem symlink not supported for %s: %w", target, err)
	}
	return fmt.Errorf("atomicfile: rename to %s: %w", target, err)
}
