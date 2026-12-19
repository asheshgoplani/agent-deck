package issuereport

import (
	"bufio"
	"bytes"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/asheshgoplani/agent-deck/internal/shellwords"
)

// Canonicalize the complete path before deciding whether it is beneath the
// SSH directory. Never evaluate arbitrary environment variables or commands.
func sshPath(dir, raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	home := filepath.Dir(dir)
	switch {
	case raw == "~" || strings.HasPrefix(raw, "~/"):
		raw = home + raw[1:]
	case strings.HasPrefix(raw, "~"):
		return "", false
	default:
		raw = strings.NewReplacer("%d", home, "${HOME}", home).Replace(raw)
	}
	if strings.ContainsAny(raw, "%$\x00") {
		return "", false
	}
	if !filepath.IsAbs(raw) {
		raw = filepath.Join(dir, raw)
	}
	return filepath.Clean(raw), true
}

// fs.Glob silently ignores directory read errors, even when other branches
// match. Record those errors and bound directory enumeration across globs.
type sshGlobFS struct {
	fs.FS
	root    *os.Root
	entries int
	failed  bool
}

func (g *sshGlobFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if g.failed {
		return nil, fs.ErrInvalid
	}
	dir, err := g.root.OpenRoot(filepath.FromSlash(name))
	if err != nil {
		g.failed = true
		return nil, err
	}
	defer dir.Close()
	f, err := dir.Open(".")
	if err != nil {
		g.failed = true
		return nil, err
	}
	defer f.Close()
	entries, err := f.ReadDir(g.entries + 1)
	g.entries -= len(entries)
	if g.entries < 0 || (err != nil && err != io.EOF) {
		g.failed = true
		return nil, fs.ErrInvalid
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return entries, nil
}

type sshReader struct {
	*configuredNames
	glob      sshGlobFS
	seen      map[string]bool
	remaining int64
}

// Read literal identities from every block, without evaluating conditions or
// running commands. A missing main config is normal. Once a config exists,
// only a complete traversal can establish which identities to scrub.
func (c *configuredNames) readSSH(dir string) bool {
	config := filepath.Join(dir, "config")
	if _, err := os.Lstat(config); os.IsNotExist(err) {
		return true
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer root.Close()
	r := sshReader{
		configuredNames: c,
		glob:            sshGlobFS{FS: root.FS(), root: root, entries: 8192},
		seen:            make(map[string]bool),
		remaining:       1 << 20,
	}
	return r.read("config", 0)
}

func (r *sshReader) read(name string, depth int) bool {
	if r.seen[name] {
		return true // cycle or duplicate, already covered
	}
	if depth > 16 || len(r.seen) >= 128 {
		return false
	}
	r.seen[name] = true
	root := r.glob.root
	stat, open := root.Stat, root.Open
	if depth == 0 {
		// Keep supporting a symlink for the user's main SSH config.
		stat, open = os.Stat, os.Open
		name = filepath.Join(root.Name(), name)
	}
	st, err := stat(name)
	if err != nil || !st.Mode().IsRegular() || st.Size() > r.remaining {
		return false
	}
	f, err := open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, r.remaining+1))
	r.remaining -= int64(len(data))
	if err != nil || r.remaining < 0 {
		return false
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		sep := strings.IndexAny(line, " \t=")
		if sep <= 0 || strings.ContainsRune(line, '\x00') || !utf8.ValidString(line) {
			return false
		}
		key := strings.ToLower(line[:sep])
		value := strings.TrimPrefix(strings.TrimSpace(line[sep:]), "=")
		commands, ok := shellwords.Commands(value)
		if !ok || (len(commands) == 0 && key != "host") {
			return false
		}
		if (key == "include" || key == "identityfile") && len(commands) != 1 {
			return false
		}
		for _, cmd := range commands {
			args, ok := shellwords.Split(cmd)
			if !ok || len(args) == 0 {
				return false
			}
			switch key {
			case "include":
				for _, pattern := range args {
					if !r.include(pattern, depth+1) {
						return false
					}
				}
			case "identityfile":
				if len(args) != 1 || !r.identityFile(args[0]) {
					return false
				}
			default:
				r.sshNames(key, args)
			}
		}
	}
	return sc.Err() == nil
}

func (r *sshReader) include(raw string, depth int) bool {
	dir := r.glob.root.Name()
	full, ok := sshPath(dir, raw)
	if !ok {
		return false
	}
	rel, err := filepath.Rel(dir, full)
	if err != nil || !filepath.IsLocal(rel) {
		return false
	}
	if !strings.ContainsAny(rel, "*?[\\") {
		return r.read(rel, depth)
	}
	matches, err := fs.Glob(&r.glob, filepath.ToSlash(rel))
	if err != nil || r.glob.failed || len(matches) == 0 {
		return false
	}
	for _, match := range matches {
		if !r.read(filepath.FromSlash(match), depth) {
			return false
		}
	}
	return true
}

// Identity files are never opened. Scrub the literal spelling, the resolved
// path and distinctive filenames that may be quoted alone in prose.
func (r *sshReader) identityFile(raw string) bool {
	if strings.EqualFold(raw, "none") {
		return true
	}
	dir := r.glob.root.Name()
	full, ok := sshPath(dir, raw)
	if !ok || filepath.Dir(full) == full {
		return false
	}
	r.paths = append(r.paths, full)
	if strings.Contains(raw, "/") && len(raw) > 1 && raw != full {
		r.paths = append(r.paths, raw)
	}
	if base := filepath.Base(full); distinctiveName(base) {
		r.paths = append(r.paths, base)
	}
	return true
}

func (c *configuredNames) sshNames(key string, args []string) {
	switch key {
	case "host", "hostname", "hostkeyalias":
		for _, name := range args {
			if !strings.ContainsAny(name, "*?!%") {
				c.hosts = append(c.hosts, name)
			}
		}
	case "user":
		if !strings.Contains(args[0], "%") {
			c.users = append(c.users, args[0])
		}
	case "match":
		for i := 0; i+1 < len(args); i++ {
			switch strings.ToLower(strings.TrimPrefix(args[i], "!")) {
			case "host", "originalhost":
				c.sshNames("host", strings.Split(args[i+1], ","))
			case "user", "localuser":
				for _, u := range strings.Split(args[i+1], ",") {
					if !strings.ContainsAny(u, "*?!%") {
						c.users = append(c.users, u)
					}
				}
			}
		}
	case "certificatefile", "identityagent", "controlpath", "userknownhostsfile", "revokedhostkeys":
		for _, path := range args {
			if len(path) <= 1 || strings.EqualFold(path, "none") {
				continue
			}
			// A bare filename must be distinctive enough to scrub in prose.
			// IdentityAgent can also name an environment variable.
			agentVar := key == "identityagent" && (path == "SSH_AUTH_SOCK" || strings.HasPrefix(path, "$"))
			if !strings.Contains(path, "/") && (agentVar || !distinctiveName(path)) {
				continue
			}
			c.paths = append(c.paths, path)
		}
	case "proxyjump", "proxycommand", "localforward", "remoteforward", "dynamicforward":
		if key == "proxycommand" && len(args) == 1 {
			args, _ = shellwords.Split(args[0])
		}
		if key == "proxycommand" && len(args) > 0 {
			args = args[1:] // skip executable
		}
		for i := 0; i < len(args); i++ {
			arg := args[i]
			if arg == "-l" && i+1 < len(args) {
				i++
				c.sshNames("user", args[i:i+1])
				continue
			}
			if strings.HasPrefix(arg, "-") {
				continue
			}
			for _, target := range strings.Split(arg, ",") {
				target = strings.TrimPrefix(target, "ssh://")
				if u, h, ok := strings.Cut(target, "@"); ok {
					c.sshNames("user", []string{u})
					target = h
				}
				if h, _, err := net.SplitHostPort(target); err == nil {
					target = h
				}
				if len(target) > 1 && strings.Contains(target, "/") {
					c.paths = append(c.paths, target)
					continue
				}
				if target != "none" && strings.Trim(target, "0123456789") != "" {
					c.sshNames("host", []string{target})
				}
			}
		}
	}
}
