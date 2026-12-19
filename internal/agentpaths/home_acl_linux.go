//go:build linux

package agentpaths

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// A POSIX ACL (system.posix_acl_access) needs no reading here: with one,
// the group bits of the mode are the ACL mask, the most any named user or
// group entry may grant, so a named entry with write shows up as group
// write and is refused by the mode check. An entry the mask strips of
// write (mode 0700 with user:bob:rwx) grants nothing.
//
// An NFSv4 ACL is different: its entries are not folded into the mode, so
// a 0700-looking home can still let another account write. Linux exposes it
// as an extended attribute in XDR form (the NFS client, and OpenZFS with
// acltype=nfsv4); a richacl (an out-of-tree patch set) is refused unread.
const (
	xattrNFS4ACL    = "system.nfs4_acl"
	xattrNFS4ACLXDR = "system.nfs4_acl_xdr"
	xattrRichACL    = "system.richacl"
)

// aclFix is the remedy an ACL refusal names.
func aclFix(string) string {
	return "remove that ACL entry (nfs4_setfacl -x) or use a directory without one"
}

// homeGetxattr reads the extended attribute name of f when f is not nil,
// else of path without following a symlink. Tests replace it.
var homeGetxattr = getxattr

func getxattr(path string, f *os.File, name string) ([]byte, error) {
	get := func(buf []byte) (int, error) {
		if f != nil {
			return unix.Fgetxattr(int(f.Fd()), name, buf)
		}
		return unix.Lgetxattr(path, name, buf)
	}
	for range 4 {
		n, err := get(nil)
		if err != nil {
			return nil, err
		}
		buf := make([]byte, n)
		n, err = get(buf)
		if errors.Is(err, unix.ERANGE) {
			continue // it grew in between
		}
		if err != nil {
			return nil, err
		}
		return buf[:n], nil
	}
	return nil, unix.ERANGE
}

// noXattr reports whether err means the attribute is not there, or the
// filesystem keeps no such attribute.
func noXattr(err error) bool {
	return errors.Is(err, unix.ENODATA) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.ENOTSUP)
}

// aclWriteGrant reports who, other than the owner, an ACL that the mode
// bits do not show lets write the object (f when not nil, else path),
// or "" when no such ACL exists. An ACL that cannot be read or parsed is
// an error, which the caller refuses.
func aclWriteGrant(path string, f *os.File) (string, error) {
	for _, name := range []string{xattrNFS4ACL, xattrNFS4ACLXDR} {
		data, err := homeGetxattr(path, f, name)
		if noXattr(err) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("%s: %w", name, err)
		}
		who, err := nfs4WriteGrant(data)
		if err != nil {
			return "", fmt.Errorf("%s: %w", name, err)
		}
		if who != "" {
			return who, nil
		}
	}
	if _, err := homeGetxattr(path, f, xattrRichACL); !noXattr(err) {
		if err != nil {
			return "", fmt.Errorf("%s: %w", xattrRichACL, err)
		}
		return "", fmt.Errorf("%s is present and is not read", xattrRichACL)
	}
	return "", nil
}

// NFSv4 ACE fields (RFC 7530 section 6.2.1).
const (
	nfs4AceAllowed = 0
	// nfs4WriteMask: WRITE_DATA/ADD_FILE, APPEND_DATA/ADD_SUBDIRECTORY,
	// WRITE_NAMED_ATTRS, DELETE_CHILD, WRITE_ATTRIBUTES, DELETE, WRITE_ACL,
	// WRITE_OWNER.
	nfs4WriteMask = 0x2 | 0x4 | 0x10 | 0x40 | 0x100 | 0x10000 | 0x40000 | 0x80000
	nfs4Owner     = "OWNER@"
)

// nfs4WriteGrant parses an NFSv4 ACL in XDR (a count, then per entry type,
// flag, access mask and who as an opaque string) and returns the who of
// the first ALLOW entry that grants any write right to anyone but the
// owner, or "". Deny entries are ignored, and inherit-only entries count
// (on a directory they decide what a new config.toml would get), so the
// answer errs toward refusing.
func nfs4WriteGrant(data []byte) (string, error) {
	u32 := func() (uint32, error) {
		if len(data) < 4 {
			return 0, errors.New("truncated NFSv4 ACL")
		}
		v := binary.BigEndian.Uint32(data)
		data = data[4:]
		return v, nil
	}
	n, err := u32()
	if err != nil {
		return "", err
	}
	if uint64(n)*16 > uint64(len(data)) {
		return "", fmt.Errorf("NFSv4 ACL claims %d entries in %d bytes", n, len(data))
	}
	found := ""
	for range n {
		var f [3]uint32 // type, flag, access mask
		for i := range f {
			if f[i], err = u32(); err != nil {
				return "", err
			}
		}
		l, err := u32()
		if err != nil {
			return "", err
		}
		padded := (uint64(l) + 3) &^ 3
		if padded > uint64(len(data)) {
			return "", errors.New("truncated NFSv4 ACL entry")
		}
		who := string(data[:l])
		data = data[padded:]
		if found == "" && f[0] == nfs4AceAllowed && f[2]&nfs4WriteMask != 0 && who != nfs4Owner {
			found = who
			if found == "" {
				found = "an unnamed entry"
			}
		}
	}
	if len(data) != 0 {
		return "", errors.New("trailing bytes after the NFSv4 ACL")
	}
	return found, nil
}
