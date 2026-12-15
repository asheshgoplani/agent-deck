//go:build unix

package agentpaths

import (
	"fmt"
	"os"
	"syscall"
)

func checkHomeOwner(dir string, info os.FileInfo) error {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%s %s: owner unknown", HomeEnv, dir)
	}
	if int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s %s is owned by uid %d, not %d", HomeEnv, dir, st.Uid, os.Getuid())
	}
	return nil
}
