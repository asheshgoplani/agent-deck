//go:build linux

package agentpaths

import (
	"os"
	"testing"
)

// onACLRead runs fn before every ACL read of the home check.
func onACLRead(t *testing.T, fn func()) {
	prev := homeGetxattr
	t.Cleanup(func() { homeGetxattr = prev })
	homeGetxattr = func(path string, f *os.File, name string) ([]byte, error) {
		fn()
		return prev(path, f, name)
	}
}
