//go:build darwin

package agentpaths

import (
	"os"
	"testing"
)

// onACLRead runs fn before every ACL read of the home check.
func onACLRead(t *testing.T, fn func()) {
	prev := homeGetattrlist
	t.Cleanup(func() { homeGetattrlist = prev })
	homeGetattrlist = func(path string, f *os.File, buf []byte) error {
		fn()
		return prev(path, f, buf)
	}
}
