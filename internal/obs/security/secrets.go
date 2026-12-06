package security

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/mattn/go-runewidth"
)

// errSecretFilesIncomplete reports that a secret-file source exists but
// could not be read (directory listing or stat failed for a reason other
// than not existing), so the result is not a complete check. It carries no
// path: paths never leave the probe.
var errSecretFilesIncomplete = errors.New("some secret files not readable")

// secretFile is one candidate file and the class it is reported under.
type secretFile struct {
	path      string // absolute, never returned
	display   string // "~/..." or "<agent-deck>/..."
	pathClass string
}

// SecretFiles returns one signal per secret file whose mode is wider than
// 0600: group/world readable is high, only group/world writable or
// executable is warn. Checked: ~/.ssh private keys (id_*, *.pem, *.key),
// ~/.claude*/.credentials.json, ~/.codex/auth.json, the top-level files
// (and symlinks) of each agent-deck config dir and its profiles/*/state.db
// and trace.db. It stats files only; it never opens them. Paths are
// reported as "~/..." or "<agent-deck>/...", never absolute. Symlinks are
// resolved; a candidate that resolves out of home and the config dirs has
// no mode check, and is reported as a warn secret_file_link signal under
// its in-root name with the fixed note "symlink outside home". Resolving
// reads the link chain's metadata (lstat, readlink) and one stat of the
// out-of-root target tells a directory apart (a link to a directory is not
// a file and is skipped); nothing from that is kept or reported: not the
// target path, its mode or its contents, and it is never opened. Relative
// config dirs are ignored. A source that exists but
// cannot be read returns the signals it could check plus
// errSecretFilesIncomplete, so an unreadable directory never looks like a
// clean result.
func SecretFiles(env Env) ([]Signal, error) {
	if env.Home == "" {
		return nil, nil
	}
	var signals []Signal
	seen := map[string]bool{}
	candidates, oversize, incomplete := secretCandidates(env)
	for _, d := range oversize {
		if seen[string(KindSecretDirOversize)+"|"+d] {
			continue
		}
		seen[string(KindSecretDirOversize)+"|"+d] = true
		signals = append(signals, Signal{
			Kind:     KindSecretDirOversize,
			Key:      d,
			Severity: SeverityWarn,
			Meta:     Meta{Path: d, Note: NoteDirOversize},
		})
	}
	roots := secretRoots(env)
	for _, c := range candidates {
		// Resolve every symlink (the file's and its directories') and only
		// check the mode of files that stay inside home or a config dir: a
		// link out of the roots is reported as a link, never by its
		// target's path or mode.
		resolved, err := filepath.EvalSymlinks(c.path)
		if err != nil {
			if !isMissing(err) {
				incomplete = true
			}
			continue
		}
		if !underAny(roots, resolved) {
			// The target is outside: only whether it is a directory is
			// looked at (a link to a directory is not a secret file); the
			// answer decides skip or report and is not kept.
			if fi, err := os.Stat(resolved); err == nil && fi.IsDir() {
				continue
			}
			key := c.display
			if seen[string(KindSecretFileLink)+"|"+key] {
				continue
			}
			seen[string(KindSecretFileLink)+"|"+key] = true
			signals = append(signals, Signal{
				Kind:     KindSecretFileLink,
				Key:      key,
				Severity: SeverityWarn,
				Meta:     Meta{PathClass: c.pathClass, Path: c.display, Note: NoteSymlinkOutsideHome},
			})
			continue
		}
		fi, err := os.Lstat(resolved)
		if err != nil {
			if !isMissing(err) {
				incomplete = true
			}
			continue
		}
		if !fi.Mode().IsRegular() {
			continue
		}
		// A parent swapped for a link after the resolve could make the
		// Lstat describe another file: resolve again and require the same
		// path and file, else count the source as not fully checked.
		if again, err := filepath.EvalSymlinks(c.path); err != nil || again != resolved {
			incomplete = true
			continue
		}
		if fi2, err := os.Lstat(resolved); err != nil || !os.SameFile(fi, fi2) || fi2.Mode() != fi.Mode() {
			incomplete = true
			continue
		}
		perm := fi.Mode().Perm()
		if perm&0o077 == 0 {
			continue
		}
		sev := SeverityWarn
		if perm&0o044 != 0 {
			sev = SeverityHigh
		}
		mode := fmt.Sprintf("%04o", uint32(perm))
		key := c.display + "@" + mode
		if seen[key] {
			continue
		}
		seen[key] = true
		signals = append(signals, Signal{
			Kind:     KindSecretFileMode,
			Key:      key,
			Severity: sev,
			Meta:     Meta{PathClass: c.pathClass, Path: c.display, Mode: mode},
		})
	}
	if incomplete {
		return signals, errSecretFilesIncomplete
	}
	return signals, nil
}

// secretCandidates lists the files to check. incomplete is true when a
// directory exists but could not be listed.
func secretCandidates(env Env) (out []secretFile, oversize []string, incomplete bool) {
	home := env.Home
	// readDir lists at most maxSecretDirEntries entries; a directory with
	// more is reported (oversize, by display path) and the source counts as
	// not fully checked.
	readDir := func(dir, display string) []os.DirEntry {
		entries, over, err := readDirCapped(dir, maxSecretDirEntries)
		if err != nil && !isMissing(err) {
			incomplete = true
		}
		if over {
			incomplete = true
			oversize = append(oversize, display)
		}
		return entries
	}
	homeFile := func(path, class string) {
		out = append(out, secretFile{path: path, display: displayPath(home, "", path), pathClass: class})
	}

	sshDir := filepath.Join(home, ".ssh")
	for _, e := range readDir(sshDir, "~/.ssh") {
		name := e.Name()
		switch {
		case strings.HasSuffix(name, ".pub"):
		case strings.HasPrefix(name, "id_"):
			homeFile(filepath.Join(sshDir, name), "~/.ssh/id_*")
		case strings.HasSuffix(name, ".pem"):
			homeFile(filepath.Join(sshDir, name), "~/.ssh/*.pem")
		case strings.HasSuffix(name, ".key"):
			homeFile(filepath.Join(sshDir, name), "~/.ssh/*.key")
		}
	}

	for _, e := range readDir(home, "~") {
		if strings.HasPrefix(e.Name(), ".claude") {
			homeFile(filepath.Join(home, e.Name(), ".credentials.json"), "~/.claude*/.credentials.json")
		}
	}
	homeFile(filepath.Join(home, ".codex", "auth.json"), "~/.codex/auth.json")

	for _, dir := range configDirs(env) {
		add := func(path, class string) {
			out = append(out, secretFile{path: path, display: displayPath(home, dir, path), pathClass: class})
		}
		for _, e := range readDir(dir, "<agent-deck>") {
			// Regular files, and symlinks (resolved and checked above, or
			// reported when they lead out of the roots).
			if t := e.Type(); t&fs.ModeType == 0 || t&fs.ModeSymlink != 0 {
				add(filepath.Join(dir, e.Name()), "<agent-deck>/*")
			}
		}
		// Listed, not globbed: Glob drops a directory it cannot read.
		for _, p := range readDir(filepath.Join(dir, "profiles"), "<agent-deck>/profiles") {
			for _, db := range []string{"state.db", "trace.db"} {
				add(filepath.Join(dir, "profiles", p.Name(), db), "<agent-deck>/profiles/*/"+db)
			}
		}
	}
	return out, oversize, incomplete
}

// maxSecretDirEntries caps one secret-file directory listing, so a huge
// directory cannot make a run's memory and work unbounded.
const maxSecretDirEntries = 4096

// readDirCapped lists at most max entries of dir, sorted by name; over
// reports that the directory has more (the rest is not listed).
func readDirCapped(dir string, max int) (entries []os.DirEntry, over bool, err error) {
	// O_DIRECTORY fails at once on anything that is not a directory, and
	// O_NONBLOCK keeps the open from waiting: a FIFO put where a directory
	// is expected (~/.ssh, a config dir's profiles) cannot stall the probe.
	// A symlink to a directory is still followed, as before.
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	entries, err = f.ReadDir(max + 1)
	if errors.Is(err, io.EOF) {
		err = nil
	}
	if len(entries) > max {
		entries, over = entries[:max], true
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	return entries, over, err
}

// maxPathWidth bounds a displayed secret-file path.
const maxPathWidth = 96

// configDirs returns env.ConfigDirs that are absolute, cleaned; relative
// or empty entries are ignored so a root never depends on the working
// directory.
func configDirs(env Env) []string {
	var out []string
	for _, dir := range env.ConfigDirs {
		if dir != "" && filepath.IsAbs(dir) {
			out = append(out, filepath.Clean(dir))
		}
	}
	return out
}

// secretRoots are the directories a checked file must resolve into: home
// and the config dirs, as given and with their own symlinks resolved.
func secretRoots(env Env) []string {
	roots := append([]string{filepath.Clean(env.Home)}, configDirs(env)...)
	for _, r := range roots {
		if real, err := filepath.EvalSymlinks(r); err == nil && real != r {
			roots = append(roots, real)
		}
	}
	return roots
}

func underAny(roots []string, path string) bool {
	for _, r := range roots {
		if _, ok := under(r, path); ok {
			return true
		}
	}
	return false
}

// isMissing reports a candidate that does not exist, including one whose
// parent is a file (~/.claude.json matched by the ~/.claude* glob).
func isMissing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// displayPath renders path relative to home ("~/...") when it is under
// home, else relative to the agent-deck dir ("<agent-deck>/..."), else
// only its base name under "<other>/" so no absolute path leaks. File
// names are not trusted: control and bidi runes are replaced and the
// width bounded, so a name cannot drive the terminal a table is printed on.
func displayPath(home, adDir, path string) string {
	return runewidth.Truncate(printable(rawDisplayPath(home, adDir, path)), maxPathWidth, "...")
}

func rawDisplayPath(home, adDir, path string) string {
	if rel, ok := under(home, path); ok {
		return "~/" + rel
	}
	if adDir != "" {
		if rel, ok := under(adDir, path); ok {
			return "<agent-deck>/" + rel
		}
	}
	return "<other>/" + filepath.Base(path)
}

func under(dir, path string) (string, bool) {
	rel, err := filepath.Rel(dir, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}
