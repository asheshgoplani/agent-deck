//go:build darwin

package main

import (
	"bytes"
	"encoding/binary"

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

// procEnviron returns the environment pid was started with, from the
// kern.procargs2 sysctl (same user only): argc, the exec path, padding, argc
// argument strings, then the environment strings, each NUL-terminated. ok is
// false when it cannot be read.
func procEnviron(pid int) (env []byte, ok bool) {
	buf, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil || len(buf) < 4 {
		return nil, false
	}
	argc := int(binary.LittleEndian.Uint32(buf[:4]))
	rest := buf[4:]
	// The exec path, then NUL padding.
	i := bytes.IndexByte(rest, 0)
	if i < 0 {
		return nil, false
	}
	rest = rest[i:]
	for len(rest) > 0 && rest[0] == 0 {
		rest = rest[1:]
	}
	for ; argc > 0; argc-- {
		i := bytes.IndexByte(rest, 0)
		if i < 0 {
			return nil, false
		}
		rest = rest[i+1:]
	}
	// The environment ends at the first empty string.
	if end := bytes.Index(rest, []byte{0, 0}); end >= 0 {
		rest = rest[:end+1]
	}
	if len(rest) > maxProcEnvironBytes {
		rest = rest[:maxProcEnvironBytes]
	}
	return rest, true
}
