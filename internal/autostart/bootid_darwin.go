//go:build darwin

package autostart

import (
	"fmt"
	"os/exec"
	"strings"
)

// CurrentBootID returns macOS's per-boot session UUID. It intentionally uses a
// single stable identifier representation and fails closed on lookup error
// rather than substituting a different format (such as kern.boottime), which
// would look like a reboot to the once-per-boot ledger.
func CurrentBootID() (string, error) {
	// #nosec G204 -- fixed sysctl binary and compile-time key name.
	out, err := exec.Command("sysctl", "-n", "kern.bootsessionuuid").Output()
	if err != nil {
		return "", fmt.Errorf("read macOS boot id (kern.bootsessionuuid): %w", err)
	}
	id := strings.TrimSpace(string(out))
	if id == "" {
		return "", fmt.Errorf("macOS boot id (kern.bootsessionuuid) is empty")
	}
	return id, nil
}
