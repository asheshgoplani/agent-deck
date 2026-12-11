//go:build !unix

package main

import (
	"fmt"
	"os"
)

func openBundleFileNoBlock(root *os.Root, name string) (*os.File, error) {
	if info, err := root.Lstat(name); err == nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("bundle refuses non-regular file: %s", name)
	}
	return root.Open(name)
}
