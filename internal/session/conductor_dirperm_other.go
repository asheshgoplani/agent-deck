//go:build !unix

package session

import (
	"fmt"
	"os"
)

// tightenPrivateDir is a no-op where Unix permission bits do not apply.
func tightenPrivateDir(string) error { return nil }

// openPrivateLogFile refuses a symlinked log; without O_NOFOLLOW the check
// and the open are separate steps.
func openPrivateLogFile(path string) (*os.File, error) {
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%s is a symlink", path)
	}
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
}
