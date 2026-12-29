//go:build !darwin

package childenv

import (
	"os"
	"path/filepath"
	"strconv"
)

// procEnviron returns the environment pid was started with (same user only).
func procEnviron(pid int) ([]byte, bool) {
	data, err := os.ReadFile(filepath.Join(procDir, strconv.Itoa(pid), "environ"))
	return data, err == nil
}
