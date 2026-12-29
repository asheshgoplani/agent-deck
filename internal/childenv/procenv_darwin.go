//go:build darwin

package childenv

import "golang.org/x/sys/unix"

// procEnviron returns the environment pid was started with (same user only).
func procEnviron(pid int) ([]byte, bool) {
	buf, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return nil, false
	}
	return EnvironFromProcargs2(buf)
}
