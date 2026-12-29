package tmux

import "golang.org/x/sys/unix"

// processIgnores is the mask of signals pid ignores, signal n at bit n-1.
func processIgnores(pid int) (uint64, error) {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return 0, err
	}
	return uint64(info.Proc.P_sigignore), nil
}
