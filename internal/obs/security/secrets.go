package security

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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
// ~/.claude*/.credentials.json, ~/.codex/auth.json, the top-level files of
// each agent-deck config dir and its profiles/*/state.db and trace.db. It
// stats files only; it never opens them. Paths are reported as "~/..." or
// "<agent-deck>/...", never absolute. A source that exists but cannot be
// read returns the signals it could check plus errSecretFilesIncomplete,
// so an unreadable directory never looks like a clean result.
func SecretFiles(env Env) ([]Signal, error) {
	if env.Home == "" {
		return nil, nil
	}
	var signals []Signal
	seen := map[string]bool{}
	candidates, incomplete := secretCandidates(env)
	for _, c := range candidates {
		fi, err := os.Stat(c.path)
		if err != nil {
			// ENOTDIR: a parent is a file (~/.claude.json matched as a
			// ~/.claude* dir, a file named like a profile): nothing to check.
			if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
				incomplete = true
			}
			continue
		}
		if !fi.Mode().IsRegular() {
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
func secretCandidates(env Env) (out []secretFile, incomplete bool) {
	home := env.Home
	readDir := func(dir string) []os.DirEntry {
		entries, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			incomplete = true
		}
		return entries
	}
	homeFile := func(path, class string) {
		out = append(out, secretFile{path: path, display: displayPath(home, "", path), pathClass: class})
	}

	sshDir := filepath.Join(home, ".ssh")
	for _, e := range readDir(sshDir) {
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

	for _, e := range readDir(home) {
		if strings.HasPrefix(e.Name(), ".claude") {
			homeFile(filepath.Join(home, e.Name(), ".credentials.json"), "~/.claude*/.credentials.json")
		}
	}
	homeFile(filepath.Join(home, ".codex", "auth.json"), "~/.codex/auth.json")

	for _, dir := range env.ConfigDirs {
		if dir == "" {
			continue
		}
		add := func(path, class string) {
			out = append(out, secretFile{path: path, display: displayPath(home, dir, path), pathClass: class})
		}
		for _, e := range readDir(dir) {
			if e.Type()&fs.ModeType == 0 { // regular files only
				add(filepath.Join(dir, e.Name()), "<agent-deck>/*")
			}
		}
		// Listed, not globbed: Glob drops a directory it cannot read.
		for _, p := range readDir(filepath.Join(dir, "profiles")) {
			for _, db := range []string{"state.db", "trace.db"} {
				add(filepath.Join(dir, "profiles", p.Name(), db), "<agent-deck>/profiles/*/"+db)
			}
		}
	}
	return out, incomplete
}

// maxPathWidth bounds a displayed secret-file path.
const maxPathWidth = 96

// displayPath renders path relative to home ("~/...") when it is under
// home, else relative to the agent-deck dir ("<agent-deck>/..."), else
// only its base name under "<other>/" so no absolute path leaks. File
// names are not trusted: control runes are replaced and the width bounded.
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
