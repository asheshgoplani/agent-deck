//go:build darwin

package tmux

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// processStartFingerprintOS reads the kernel's start time of the process
// holding pid with sysctl(kern.proc.pid): no exec, and microsecond
// resolution, so a pid that changed hands reads differently. ok=false when
// the process is gone or the read fails.
func processStartFingerprintOS(pid int) (string, bool) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || kp == nil || int(kp.Proc.P_pid) != pid {
		return "", false
	}
	tv := kp.Proc.P_starttime
	if tv.Sec == 0 && tv.Usec == 0 {
		return "", false
	}
	return fmt.Sprintf("%d.%06d", tv.Sec, tv.Usec), true
}
