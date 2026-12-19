//go:build unix && !linux && !darwin

package agentpaths

import "testing"

// onACLRead: this system has no ACL read to hook.
func onACLRead(t *testing.T, fn func()) {
	t.Skip("no ACL read seam on this system")
}
