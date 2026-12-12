//go:build unix

package forkstderr

import "golang.org/x/sys/unix"

// dupCloexec duplicates fd onto the lowest free fd >= 3, close-on-exec so
// children never inherit it.
func dupCloexec(fd int) (int, error) {
	return unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 3) // #nosec G115 -- fd is 2
}

func dup2(from, to int) error { return unix.Dup2(from, to) }
