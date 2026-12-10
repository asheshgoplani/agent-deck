package remotechat

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ClearCaches drops the cached rows of the chats with remote under
// profileDir (every profile and session there, or only session when it is
// not empty) and returns how many caches it dropped. Drafts and outboxes
// stay. A chat that is open in a running TUI reads its history again from
// scratch on its next sync.
//
// Only real directories are walked: a symlink among the chats is skipped,
// never followed. A chat that cannot be cleared does not stop the others:
// the errors are joined, and the count covers the caches dropped.
func ClearCaches(profileDir, remote, session string) (int, error) {
	probe := Key{Remote: remote, Profile: "default", Session: "x"}
	if session != "" {
		probe.Session = session
	}
	if err := probe.Validate(); err != nil {
		return 0, err
	}
	base := filepath.Join(profileDir, DirName, remote)
	if fi, err := os.Lstat(base); errors.Is(err, os.ErrNotExist) {
		return 0, nil
	} else if err != nil {
		return 0, fmt.Errorf("remotechat: read the chats of %q: %w", remote, err)
	} else if !fi.IsDir() {
		return 0, fmt.Errorf("remotechat: %s is not a directory", base)
	}
	profiles, err := os.ReadDir(base)
	if err != nil {
		return 0, fmt.Errorf("remotechat: read the chats of %q: %w", remote, err)
	}
	n := 0
	var errs []error
	for _, p := range profiles {
		if !p.IsDir() || p.Type()&os.ModeSymlink != 0 {
			continue
		}
		var sessions []string
		if session != "" {
			sessions = []string{session}
		} else {
			entries, err := os.ReadDir(filepath.Join(base, p.Name()))
			if err != nil {
				errs = append(errs, fmt.Errorf("remotechat: read the chats of %s/%s: %w", remote, p.Name(), err))
				continue
			}
			for _, e := range entries {
				if e.IsDir() && e.Type()&os.ModeSymlink == 0 {
					sessions = append(sessions, e.Name())
				}
			}
		}
		for _, id := range sessions {
			k := Key{Remote: remote, Profile: p.Name(), Session: id}
			if k.Validate() != nil {
				continue
			}
			fi, err := os.Lstat(filepath.Join(base, p.Name(), id))
			if err != nil || !fi.IsDir() {
				continue // no such chat here (or not a plain directory)
			}
			s, err := Open(profileDir, k)
			if err != nil {
				errs = append(errs, fmt.Errorf("remotechat: open the chat %s/%s/%s: %w", remote, p.Name(), id, err))
				continue
			}
			had := s.hasCache()
			if err := s.ClearCache(); err != nil {
				errs = append(errs, fmt.Errorf("remotechat: clear the cache of %s/%s/%s: %w", remote, p.Name(), id, err))
				continue
			}
			if had {
				n++
			}
		}
	}
	return n, errors.Join(errs...)
}
