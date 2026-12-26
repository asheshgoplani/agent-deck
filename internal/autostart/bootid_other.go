//go:build !linux && !darwin

package autostart

import (
	"fmt"
	"runtime"
)

// CurrentBootID reports that per-boot identification is unsupported on this OS.
func CurrentBootID() (string, error) {
	return "", fmt.Errorf("boot id is not supported on %s", runtime.GOOS)
}
