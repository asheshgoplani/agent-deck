package git

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/charmbracelet/x/ansi"
	ignore "github.com/sabhiram/go-gitignore"
	"golang.org/x/sys/unix"
)

// ProcessWorktreeInclude copies gitignored files matching patterns in
// .worktreeinclude from repoDir into worktreePath.
// Returns nil if no .worktreeinclude exists.
//
// Matches Claude Code Desktop behavior:
// https://code.claude.com/docs/en/worktrees#copy-gitignored-files-into-worktrees
//
// The walk starts at the static directory prefix of each pattern, not at the
// repository root. A narrow pattern such as ".claude/rules/personal/" therefore
// costs one subtree walk. Repositories with large build output hold millions of
// ignored entries, and a full walk there takes about a minute.
func ProcessWorktreeInclude(repoDir, worktreePath string, stderr io.Writer) error {
	includePath := filepath.Join(repoDir, ".worktreeinclude")
	f, err := os.Open(includePath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open .worktreeinclude: %w", err)
	}
	defer f.Close()

	patterns, err := parseWorktreeInclude(f)
	if err != nil {
		return fmt.Errorf("parse .worktreeinclude: %w", err)
	}
	if len(patterns) == 0 {
		return nil
	}

	// Pin the repository boundary once, even when called through an alias.
	repoDir, err = canonicalRepoRoot(repoDir)
	if err != nil {
		return err
	}
	patterns = anchorPatterns(patterns)
	matcher := ignore.CompileIgnoreLines(patterns...)

	candidates, err := findCandidates(repoDir, patterns, matcher)
	if err != nil {
		return err
	}

	gitignored, err := filterGitignored(repoDir, candidates)
	if err != nil {
		return err
	}

	// Every write goes through an os.Root on the worktree, so no destination can
	// resolve outside it. The worktree's own branch decides what already exists
	// there, so a destination that is a symbolic link is skipped, not followed.
	root, err := os.OpenRoot(worktreePath)
	if err != nil {
		return fmt.Errorf("open worktree: %w", err)
	}
	defer root.Close()

	if stderr == nil {
		stderr = io.Discard
	}
	for _, rel := range gitignored {
		if err := copyEntry(root, repoDir, rel, stderr); err != nil {
			var linkErr *destLinkError
			if errors.As(err, &linkErr) {
				warnSymlinkDest(stderr, rel, linkErr.path)
				continue
			}
			fmt.Fprintf(stderr, "worktreeinclude: failed to copy %s: %v\n", rel, err)
		}
	}

	return nil
}

func parseWorktreeInclude(r io.Reader) ([]string, error) {
	var patterns []string
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		patterns = append(patterns, line)
	}
	return patterns, scanner.Err()
}

// anchorPatterns applies the gitignore anchor rule to every pattern. A pattern
// with a separator in the middle is relative to the repository root, so it gets
// a leading "/", which the matcher treats as an anchor. Without this step the
// matcher also accepts the same relative path under any parent, and whether
// such a nested file is copied would depend on whether another pattern forced a
// full walk.
func anchorPatterns(patterns []string) []string {
	anchored := make([]string, 0, len(patterns))
	for _, pattern := range patterns {
		anchored = append(anchored, anchorPattern(pattern))
	}
	return anchored
}

// anchorPattern returns pattern with a leading "/" when gitignore anchors it at
// the repository root. Bare names, names with only a trailing separator and a
// leading "**/" keep matching at any depth.
func anchorPattern(pattern string) string {
	negate := strings.HasPrefix(pattern, "!")
	body := strings.TrimPrefix(pattern, "!")
	if strings.HasPrefix(body, "/") || strings.HasPrefix(body, "**/") {
		return pattern
	}
	if !strings.Contains(strings.TrimSuffix(body, "/"), "/") {
		return pattern
	}
	if negate {
		return "!/" + body
	}
	return "/" + body
}

// findCandidates returns the repository-relative paths that match patterns.
func findCandidates(repoDir string, patterns []string, matcher *ignore.GitIgnore) ([]string, error) {
	return walkIncludeRoots(os.DirFS(repoDir), walkRoots(patterns), matcher)
}

// walkRoots returns the repository-relative directories that hold a possible
// match. It returns ["."] when any pattern can match at any depth, such as a
// bare name like ".env" or a pattern whose first segment contains a glob.
func walkRoots(patterns []string) []string {
	var roots []string
	for _, pattern := range patterns {
		if strings.HasPrefix(pattern, "!") {
			// A negation cannot add a match, so it cannot widen the walk.
			continue
		}
		root, ok := staticWalkRoot(pattern)
		if !ok {
			return []string{"."}
		}
		roots = append(roots, root)
	}
	return pruneNestedRoots(roots)
}

// staticWalkRoot returns the deepest directory of a pattern that holds no glob
// metacharacter. A directory-only pattern returns the directory itself; a file
// pattern returns the directory that holds the file.
//
// A pattern with a separator in the middle is anchored at the repository root,
// which is the gitignore rule. anchorPatterns applies the same rule to the
// matcher, so the walk and the matcher agree and the narrow walk is valid.
//
// ok is false when the pattern can match at any depth: a bare name, a negation,
// or one whose first path segment contains a glob.
func staticWalkRoot(pattern string) (string, bool) {
	if strings.HasPrefix(pattern, "!") {
		return "", false
	}
	anchored := strings.HasPrefix(pattern, "/")
	trimmed := strings.TrimSuffix(strings.TrimPrefix(pattern, "/"), "/")
	if trimmed == "" {
		return "", false
	}
	segments := strings.Split(trimmed, "/")
	globAt := -1
	for i, segment := range segments {
		if strings.ContainsAny(segment, "*?[\\") {
			globAt = i
			break
		}
	}
	switch {
	case globAt == 0:
		return "", false
	case globAt > 0:
		return strings.Join(segments[:globAt], "/"), true
	case len(segments) == 1 && !anchored:
		// A bare name matches at any depth.
		return "", false
	case len(segments) == 1:
		return ".", true
	default:
		return strings.Join(segments[:len(segments)-1], "/"), true
	}
}

// pruneNestedRoots removes duplicates and drops any root that sits inside
// another root.
func pruneNestedRoots(roots []string) []string {
	if len(roots) == 0 {
		return nil
	}
	sort.Strings(roots)
	if slices.Contains(roots, ".") {
		// A full walk already covers every other root. Check the whole list:
		// names that start below "." in byte order (for example "-dash") sort
		// before it.
		return []string{"."}
	}
	var kept []string
	for _, root := range roots {
		nested := false
		for _, ancestor := range kept {
			if root == ancestor || strings.HasPrefix(root, ancestor+"/") {
				nested = true
				break
			}
		}
		if !nested {
			kept = append(kept, root)
		}
	}
	return kept
}

// insideNestedRepo reports whether root or one of its parents, up to but
// excluding the repository root, holds a .git entry. Such a root lives in a
// nested worktree or submodule, which the walk must not read.
func insideNestedRepo(rootFS fs.FS, root string) bool {
	for dir := root; dir != "." && dir != "/" && dir != ""; dir = path.Dir(dir) {
		if _, err := fs.Stat(rootFS, path.Join(dir, ".git")); err == nil {
			return true
		}
	}
	return false
}

// isGitDirectoryRoot reports whether root is the repository's .git directory or
// a path inside it. The previous repository-wide walk never read .git, and a
// copy under it would land on the new worktree's .git file.
func isGitDirectoryRoot(root string) bool {
	return root == ".git" || strings.HasPrefix(root, ".git/")
}

// pathCrossesSymlink reports whether root or one of its parents is a symbolic
// link. The previous repository-wide walk never descended into a link, and
// git check-ignore refuses a path whose leading components cross one, so such a
// root cannot produce a candidate that the copy stage can use.
func pathCrossesSymlink(rootFS fs.FS, root string) bool {
	parent := "."
	for _, segment := range strings.Split(root, "/") {
		if segment == "" || segment == "." {
			continue
		}
		entries, err := fs.ReadDir(rootFS, parent)
		if err != nil {
			return true
		}
		found := false
		for _, entry := range entries {
			if entry.Name() != segment {
				continue
			}
			found = true
			if entry.Type()&fs.ModeSymlink != 0 {
				return true
			}
			break
		}
		if !found {
			return true
		}
		parent = path.Join(parent, segment)
	}
	return false
}

// walkIncludeRoots collects the paths under roots that match matcher. It stops
// at repository boundaries and never leaves the given roots.
func walkIncludeRoots(rootFS fs.FS, roots []string, matcher *ignore.GitIgnore) ([]string, error) {
	var candidates []string
	for _, root := range roots {
		if isGitDirectoryRoot(root) {
			continue
		}
		if _, err := fs.Stat(rootFS, root); err != nil {
			continue
		}
		if insideNestedRepo(rootFS, root) || pathCrossesSymlink(rootFS, root) {
			continue
		}
		err := fs.WalkDir(rootFS, root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if p == "." {
				return nil
			}
			if d.IsDir() {
				if d.Name() == ".git" {
					return fs.SkipDir
				}
				// Don't descend into nested worktrees or submodules — each has
				// its own .git entry. Otherwise the walk recurses into
				// agent-deck's own worktree output dir (e.g. .worktrees/) and
				// copies an ever-growing nested forest of every other
				// worktree's files into the new one.
				if _, statErr := fs.Stat(rootFS, path.Join(p, ".git")); statErr == nil {
					return fs.SkipDir
				}
			}
			if matcher.MatchesPath(p) {
				candidates = append(candidates, p)
				if d.IsDir() {
					return fs.SkipDir
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return candidates, nil
}

func filterGitignored(repoDir string, candidates []string) ([]string, error) {
	if len(candidates) == 0 {
		return nil, nil
	}

	cmd := exec.Command("git", "check-ignore", "-z", "--stdin")
	cmd.Dir = repoDir
	cmd.Stdin = strings.NewReader(strings.Join(candidates, "\x00"))
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return nil, nil
		}
		return nil, fmt.Errorf("git check-ignore: %w", err)
	}

	var result []string
	for _, entry := range strings.Split(strings.TrimRight(string(out), "\x00"), "\x00") {
		if entry != "" {
			result = append(result, entry)
		}
	}
	return result, nil
}

// destLinkError reports a destination component that is a symbolic link in
// the worktree. path is that component, relative to the worktree.
type destLinkError struct{ path string }

func (e *destLinkError) Error() string {
	return e.path + " is a symlink in the worktree"
}

// WorktreeOutput collects copy advisories separately from ordinary diagnostics
// and hook output. Pass the same pointer for stdout and stderr when both write
// to one buffer, so os/exec serializes the hook's writes.
type WorktreeOutput struct {
	io.Writer
	Warnings       []string
	StreamWarnings bool // Also print advisories immediately on the CLI.
}

// Write forwards to the underlying writer, or discards when nil.
func (w *WorktreeOutput) Write(p []byte) (int, error) {
	if w == nil || w.Writer == nil {
		return len(p), nil
	}
	return w.Writer.Write(p)
}

// warnOutsideSource takes the resolved path used for the copy. Never look the
// source name up again after copying it.
func warnOutsideSource(stderr io.Writer, operation, root, rel, target string) {
	if stderr == nil || target == "" {
		return
	}
	relative, err := filepath.Rel(root, target)
	if err == nil && filepath.IsLocal(relative) {
		return
	}
	// Quote the entry so a newline or control sequence cannot split a record.
	entry := ansi.Truncate(strconv.Quote(rel), 80, `…"`)
	warning := fmt.Sprintf("%s: warning: %s resolves outside the repository", operation, entry)
	if out, ok := stderr.(*WorktreeOutput); ok {
		if out == nil {
			return
		}
		out.Warnings = append(out.Warnings, warning)
		if !out.StreamWarnings {
			return
		}
	}
	fmt.Fprintln(stderr, warning)
}

func warnSymlinkDest(stderr io.Writer, rel, link string) {
	fmt.Fprintf(stderr, "worktreeinclude: skipped %s: %s is a symlink in the worktree\n", rel, link)
}

func warnSymlinkInDir(stderr io.Writer, rel string) {
	fmt.Fprintf(stderr, "worktreeinclude: skipped %s: it is a symlink in the worktree\n", rel)
}

// testHookBeforeOpenDir, when a test sets it, runs after a destination
// directory has been checked and before it is opened.
var testHookBeforeOpenDir func(rel string)

// openDestDir opens the directory name inside parent, creating it with perm
// when it is missing. rel is its path relative to the worktree, for messages.
// A symbolic link is refused, also one that resolves inside the worktree. The
// directory that was opened is compared with the one that was checked, so an
// entry replaced between the check and the open is refused too. Every later
// operation goes through the returned handle, not through the name.
func openDestDir(parent *os.Root, name, rel string, perm fs.FileMode) (*os.Root, error) {
	info, err := parent.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		if err = parent.Mkdir(name, perm); err == nil || errors.Is(err, fs.ErrExist) {
			info, err = parent.Lstat(name)
		}
	}
	if err != nil {
		return nil, err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return nil, &destLinkError{path: rel}
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", rel)
	}
	if testHookBeforeOpenDir != nil {
		testHookBeforeOpenDir(rel)
	}
	dir, err := parent.OpenRoot(name)
	if err != nil {
		if now, lerr := parent.Lstat(name); lerr == nil && now.Mode()&fs.ModeSymlink != 0 {
			return nil, &destLinkError{path: rel}
		}
		return nil, err
	}
	opened, err := dir.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		dir.Close()
		return nil, &destLinkError{path: rel}
	}
	return dir, nil
}

// openDestDirs opens the directory rel, a slash-separated path relative to
// root, one component at a time through openDestDir. Missing parents are
// created with 0755 and the last component with lastPerm. The caller closes
// the result.
func openDestDirs(root *os.Root, rel string, lastPerm fs.FileMode) (*os.Root, error) {
	var segments []string
	for _, segment := range strings.Split(filepath.ToSlash(rel), "/") {
		if segment != "" && segment != "." {
			segments = append(segments, segment)
		}
	}
	dir, err := root.OpenRoot(".")
	if err != nil {
		return nil, err
	}
	cur := ""
	for i, segment := range segments {
		perm := fs.FileMode(0o755)
		if i == len(segments)-1 {
			perm = lastPerm
		}
		cur = path.Join(cur, segment)
		next, err := openDestDir(dir, segment, cur, perm)
		dir.Close()
		if err != nil {
			return nil, err
		}
		dir = next
	}
	return dir, nil
}

// copyEntry copies rel from repoDir into root. No component of rel that is a
// symbolic link in the worktree is followed; that case returns a
// *destLinkError. An existing file at rel is kept.
func copyEntry(root *os.Root, repoDir, rel string, stderr io.Writer) error {
	src := filepath.Join(repoDir, rel)
	info, err := os.Lstat(src)
	if err != nil {
		return nil
	}
	if info.IsDir() {
		return copyDir(root, repoDir, rel, stderr)
	}
	if !info.Mode().IsRegular() && info.Mode()&fs.ModeSymlink == 0 {
		return nil
	}

	parentRel, name := path.Split(path.Clean(filepath.ToSlash(rel)))
	parent, err := openDestDirs(root, parentRel, 0o755)
	if err != nil {
		return err
	}
	defer parent.Close()

	existing, err := parent.Lstat(name)
	if err == nil {
		if existing.Mode()&fs.ModeSymlink != 0 {
			return &destLinkError{path: path.Clean(filepath.ToSlash(rel))}
		}
		return nil
	}
	return copyIncludeFile(parent, repoDir, rel, name, stderr)
}

// copyIncludeFile uses the same canonical source for direct and nested entries.
// Resolve even a previously regular entry: it or a parent may now be a link.
func copyIncludeFile(dir *os.Root, repoDir, rel, name string, stderr io.Writer) error {
	target, err := filepath.EvalSymlinks(filepath.Join(repoDir, rel))
	if err != nil {
		return nil // Broken links and loops are skipped.
	}
	info, err := os.Lstat(target)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	if err := copyFile(dir, target, name, info.Mode()); err != nil {
		return err
	}
	warnOutsideSource(stderr, "worktreeinclude", repoDir, rel, target)
	return nil
}

// openCopySource walks an absolute, resolved path from / without following
// any new symlinks. Each open pins the parent for the next component. A FIFO
// swapped in at the leaf cannot block the open. Inspect the handle that will
// supply the bytes, including its current permissions.
func openCopySource(resolved string) (*os.File, os.FileInfo, error) {
	if !filepath.IsAbs(resolved) {
		return nil, nil, errors.New("expected absolute copy source")
	}
	const flags = unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	dir, err := unix.Open("/", flags|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, nil, err
	}
	parent, name := filepath.Split(resolved)
	for part := range strings.SplitSeq(parent, "/") {
		if part == "" {
			continue
		}
		next, err := unix.Openat(dir, part, flags|unix.O_DIRECTORY, 0)
		_ = unix.Close(dir)
		if err != nil {
			return nil, nil, err
		}
		dir = next
	}
	fd, err := unix.Openat(dir, name, flags|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
	_ = unix.Close(dir)
	if err != nil {
		return nil, nil, err
	}
	in := os.NewFile(uintptr(fd), resolved)
	info, err := in.Stat()
	if err != nil || !info.Mode().IsRegular() {
		in.Close()
		if err == nil {
			err = errors.New("copy source is no longer a regular file")
		}
		return nil, nil, err
	}
	return in, info, nil
}

// copyFile creates rel exclusively, limiting its mode to the permissions
// common to the inspected and opened source. Remove failed partial copies.
func copyFile(root *os.Root, src, rel string, mode os.FileMode) (err error) {
	in, opened, err := openCopySource(src)
	if err != nil {
		return err
	}
	defer in.Close()
	mode &= opened.Mode()
	name := filepath.FromSlash(rel)
	out, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode.Perm())
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = root.Remove(name)
	}
	return err
}

// copyDir copies the tree at rel from repoDir into root. Existing files are kept,
// and an entry whose destination is a symbolic link is skipped with a warning.
// A source that is itself a link to a directory copies nothing, as before.
func copyDir(root *os.Root, repoDir, rel string, stderr io.Writer) error {
	src := filepath.Join(repoDir, rel)
	srcInfo, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if !srcInfo.IsDir() {
		return nil
	}
	dir, err := openDestDirs(root, rel, srcInfo.Mode().Perm())
	if err != nil {
		return err
	}
	defer dir.Close()
	return copyDirInto(dir, repoDir, path.Clean(filepath.ToSlash(rel)), stderr)
}

// copyDirInto copies entries from repoDir at rel into dir inside the
// worktree. Subdirectories are opened through openDestDir, so a link at any
// level is skipped, not followed.
func copyDirInto(dir *os.Root, repoDir, rel string, stderr io.Writer) error {
	src := filepath.Join(repoDir, rel)
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		p := filepath.Join(src, name)
		target := path.Join(rel, name)

		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		existing, lerr := dir.Lstat(name)
		if lerr == nil && existing.Mode()&fs.ModeSymlink != 0 {
			warnSymlinkInDir(stderr, target)
			continue
		}

		if info.IsDir() {
			child, err := openDestDir(dir, name, target, info.Mode().Perm())
			var linkErr *destLinkError
			if errors.As(err, &linkErr) {
				warnSymlinkInDir(stderr, target)
				continue
			}
			if err != nil {
				return err
			}
			err = copyDirInto(child, repoDir, target, stderr)
			child.Close()
			if err != nil {
				return err
			}
			continue
		}
		if lerr == nil {
			continue
		}
		if !info.Mode().IsRegular() && info.Mode()&fs.ModeSymlink == 0 {
			continue
		}
		if err := copyIncludeFile(dir, repoDir, target, name, stderr); err != nil {
			return err
		}
	}
	return nil
}
