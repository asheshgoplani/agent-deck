package issuereport

import (
	"bufio"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/shellwords"
)

// Read literal identities from every block, without evaluating conditions or
// running commands. Include paths are relative to ~/.ssh, even in subfiles.
// Restrict includes to regular files beneath that directory and bound cycles,
// depth and total input. Keep supporting a symlink for the main config.
func (c *configuredNames) readSSH(dir string) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return
	}
	defer root.Close()
	seen := map[string]bool{}
	remaining := int64(1 << 20)
	var read func(string, int)
	read = func(name string, depth int) {
		if depth > 16 || seen[name] || len(seen) >= 128 || remaining <= 0 {
			return
		}
		seen[name] = true
		var f *os.File
		var err error
		if depth == 0 {
			st, e := os.Stat(filepath.Join(dir, name))
			if e != nil || !st.Mode().IsRegular() {
				return
			}
			f, err = os.Open(filepath.Join(dir, name)) // #nosec G304 -- user's main SSH config
		} else {
			st, e := root.Stat(name)
			if e != nil || !st.Mode().IsRegular() {
				return
			}
			f, err = root.Open(name)
		}
		if err != nil {
			return
		}
		defer f.Close()
		sc := bufio.NewScanner(io.LimitReader(f, remaining))
		for remaining > 0 && sc.Scan() {
			remaining -= int64(len(sc.Bytes()) + 1)
			line := strings.TrimSpace(sc.Text())
			sep := strings.IndexAny(line, " \t=")
			if sep < 0 || strings.HasPrefix(line, "#") {
				continue
			}
			key := strings.ToLower(line[:sep])
			value := strings.TrimPrefix(strings.TrimSpace(line[sep:]), "=")
			commands, _ := shellwords.Commands(value)
			for _, cmd := range commands {
				args, ok := shellwords.Split(cmd)
				if !ok || len(args) == 0 {
					continue
				}
				if key != "include" {
					c.sshNames(key, args)
					continue
				}
				for _, pattern := range args {
					pattern = strings.TrimPrefix(pattern, "~/.ssh/")
					if filepath.IsAbs(pattern) {
						pattern, _ = filepath.Rel(dir, pattern)
					}
					if !filepath.IsLocal(pattern) || len(seen) >= 128 {
						continue
					}
					// fs.FS paths cannot contain empty or dot components.
					pattern = filepath.ToSlash(filepath.Clean(pattern))
					matches, _ := fs.Glob(root.FS(), pattern)
					for _, match := range matches {
						read(match, depth+1)
					}
				}
			}
		}
	}
	read("config", 0)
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
	case "identityfile", "certificatefile", "identityagent", "controlpath", "userknownhostsfile", "revokedhostkeys":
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
