//go:build unix

package main

import (
	"fmt"
	"os"
	"syscall"
)

// openBundleFileNoBlock refuses non-regular files via pre-open Lstat (so
// device open-time side effects never run) and opens with O_NONBLOCK|O_NOCTTY
// so a FIFO swapped in between Lstat and OpenFile cannot block.
func openBundleFileNoBlock(root *os.Root, name string) (*os.File, error) {
	if info, err := root.Lstat(name); err == nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("bundle refuses non-regular file: %s", name)
	}
	return root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
}
