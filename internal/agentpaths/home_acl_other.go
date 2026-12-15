//go:build unix && !linux && !darwin

package agentpaths

import "os"

// aclFix is the remedy an ACL refusal names (never given here).
func aclFix(string) string { return "remove that ACL entry" }

// aclWriteGrant reads no ACL here (FreeBSD, OpenBSD, NetBSD and the other
// unix builds; Linux and macOS have their own). A POSIX.1e ACL shows in the
// mode bits as the mask and is refused there. A FreeBSD NFSv4 ACL (ZFS, UFS
// with nfsv4acls) does not, and is out of scope: these systems are not
// release targets, and there is no machine to test the raw __acl_get_link
// call on, so an inheritable entry on a parent can make a home agent-deck
// creates writable by another account without the check seeing it. The
// docs say so.
func aclWriteGrant(string, *os.File) (string, error) {
	return "", nil
}
