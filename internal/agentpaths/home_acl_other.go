//go:build unix && !linux

package agentpaths

import "os"

// aclFix is the remedy an ACL refusal names (never given here).
const aclFix = "remove that ACL entry"

// aclWriteGrant reads no ACL off Linux. A POSIX-style ACL shows in the mode
// bits as the mask and is refused there. macOS and BSD extended ACLs
// (chmod +a, NFSv4 ACLs on ZFS/UFS) do not, and are out of scope: reading
// them needs libc (acl_get_link_np) and this build uses no cgo. Only the
// owner or root can put an entry on the user's own home or config.toml, or
// an inheritable one on a directory the user or root owns (every directory
// on the way must be), so the entry is the user's or root's own choice, as
// a chmod would be. The docs say so.
func aclWriteGrant(string, *os.File) (string, error) {
	return "", nil
}
