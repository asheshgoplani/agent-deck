//go:build darwin

package main

import (
	"bytes"

	"golang.org/x/sys/unix"
)

// procParent returns pid's parent and pid's own process name from the
// kern.proc.pid sysctl (no /proc on macOS). ok is false when the process
// cannot be read.
func procParent(pid int) (ppid int, comm string, ok bool) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || kp == nil || int(kp.Proc.P_pid) != pid {
		return 0, "", false
	}
	name := kp.Proc.P_comm[:]
	if i := bytes.IndexByte(name, 0); i >= 0 {
		name = name[:i]
	}
	return int(kp.Eproc.Ppid), string(name), true
}
