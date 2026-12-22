package issuereport

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// Only aggregate data can cross the SSH reader boundary. Never collect
// directive values, expand arguments, or follow Include targets.
type sshSummary struct {
	unavailable                 bool
	configured                  bool
	hosts, includes, identities int
}

func (s sshSummary) restricted() bool { return s.unavailable || s.configured }

func (s sshSummary) String() string {
	if s.unavailable {
		return "SSH config: unavailable"
	}
	return fmt.Sprintf("SSH config: present, Host lines: %d, Include lines: %d, IdentityFile lines: %d",
		s.hosts, s.includes, s.identities)
}

// Inspect only the main file. Pin the directory and reject symlinks at
// both opens. A missing file is normal. On other errors discard partial
// counts and assume the configuration could contain private values.
func readSSHSummary() sshSummary {
	unknown := sshSummary{unavailable: true}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return unknown
	}
	const flags = unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
	dir, err := unix.Open(filepath.Join(home, ".ssh"), flags|unix.O_DIRECTORY, 0)
	if err == unix.ENOENT {
		return sshSummary{}
	}
	if err != nil {
		return unknown
	}
	defer unix.Close(dir)
	fd, err := unix.Openat(dir, "config", flags|unix.O_NOCTTY, 0)
	if err == unix.ENOENT {
		return sshSummary{}
	}
	if err != nil {
		return unknown
	}
	f := os.NewFile(uintptr(fd), "config")
	defer f.Close()
	const limit = 1 << 20
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > limit {
		return unknown
	}

	var s sshSummary
	r := &io.LimitedReader{R: f, N: limit + 1}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 || line[0] == '#' {
			continue
		}
		s.configured = true
		sep := bytes.IndexAny(line, " \t=")
		if sep <= 0 {
			continue
		}
		key := line[:sep]
		switch {
		case bytes.EqualFold(key, []byte("Host")):
			s.hosts++
		case bytes.EqualFold(key, []byte("Include")):
			s.includes++
		case bytes.EqualFold(key, []byte("IdentityFile")):
			s.identities++
		}
	}
	if sc.Err() != nil || r.N == 0 {
		return unknown
	}
	return s
}
