//go:build unix

package main

import (
	"os"
	"syscall"
)

// openBundleFileNoBlock opens a bundle file inside root without blocking if the
// path was swapped for a FIFO between inventory and read.
func openBundleFileNoBlock(root *os.Root, name string) (*os.File, error) {
	return root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}
