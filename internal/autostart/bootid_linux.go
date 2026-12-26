//go:build linux

package autostart

import (
	"fmt"
	"os"
	"strings"
)

const linuxBootIDPath = "/proc/sys/kernel/random/boot_id"

// CurrentBootID returns the kernel's unique identifier for the current boot.
func CurrentBootID() (string, error) {
	return readBootIDFile(linuxBootIDPath)
}

func readBootIDFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read boot id from %s: %w", path, err)
	}
	id := strings.TrimSpace(string(data))
	if id == "" {
		return "", fmt.Errorf("boot id file %s is empty", path)
	}
	return id, nil
}
