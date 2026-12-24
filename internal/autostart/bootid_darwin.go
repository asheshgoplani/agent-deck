//go:build darwin

package autostart

import (
	"fmt"
	"os/exec"
	"strings"
)

// CurrentBootID returns macOS's per-boot session UUID, falling back to
// kern.boottime if kern.bootsessionuuid is unavailable.
func CurrentBootID() (string, error) {
	if id, err := readSysctl("kern.bootsessionuuid"); err == nil && id != "" {
		return id, nil
	}
	id, err := readSysctl("kern.boottime")
	if err != nil {
		return "", fmt.Errorf("read macOS boot id: %w", err)
	}
	if id == "" {
		return "", fmt.Errorf("macOS boot id is empty")
	}
	return id, nil
}

func readSysctl(key string) (string, error) {
	// #nosec G204 -- fixed sysctl binary and compile-time key names.
	out, err := exec.Command("sysctl", "-n", key).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
