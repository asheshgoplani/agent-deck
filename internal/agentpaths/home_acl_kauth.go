package agentpaths

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
)

// A macOS extended ACL (chmod +a, Finder "Sharing & Permissions", File
// Sharing) is a kauth_filesec (<sys/kauth.h>), which getattrlist(2) returns
// as ATTR_CMN_EXTENDED_SECURITY: a magic number, the owner and group GUIDs,
// an entry count (kauthNoACL for none) and ACL flags, then 24-byte entries
// (the GUID the entry applies to, flags, rights). Its entries are not folded
// into the mode bits, and an inheritable entry on a parent is copied onto a
// directory or file created under it whatever the create mode, so a home
// agent-deck creates 0700 can still let another account write it. This file
// is the parser, kept free of build tags so every platform tests it; the
// syscall is in home_acl_darwin.go.
const (
	kauthFilesecMagic = 0x012cc16d
	kauthNoACL        = 0xffffffff
	kauthFilesecSize  = 4 + 16 + 16 + 4 + 4 // header before the entries
	kauthACESize      = 16 + 4 + 4
	kauthACEKindMask  = 0xf
	kauthACEPermit    = 1

	// KAUTH_VNODE_* rights that let the holder change the object or what
	// is in it, or give itself that right: WRITE_DATA (add_file),
	// DELETE, APPEND_DATA (add_subdirectory), DELETE_CHILD,
	// WRITE_ATTRIBUTES, WRITE_EXTATTRIBUTES, WRITE_SECURITY,
	// TAKE_OWNERSHIP, and the generic ALL and WRITE.
	kauthWriteRights = 1<<2 | 1<<4 | 1<<5 | 1<<6 | 1<<8 | 1<<10 | 1<<12 | 1<<13 | 1<<21 | 1<<23
)

// Well-known GUIDs macOS uses for accounts (membership(4)): "everyone",
// the builtin groups (their gid in the last 4 bytes), and the compatibility
// forms for a uid or gid with no generated UUID.
var (
	kauthEveryone    = [16]byte{0xab, 0xcd, 0xef, 0xab, 0xcd, 0xef, 0xab, 0xcd, 0xef, 0xab, 0xcd, 0xef, 0, 0, 0, 0x0c}
	kauthGroupPrefix = [12]byte{0xab, 0xcd, 0xef, 0xab, 0xcd, 0xef, 0xab, 0xcd, 0xef, 0xab, 0xcd, 0xef}
	kauthCompatUID   = [12]byte{0xff, 0xff, 0xee, 0xee, 0xdd, 0xdd, 0xcc, 0xcc, 0xbb, 0xbb, 0xaa, 0xaa}
	kauthCompatGID   = [12]byte{0xaa, 0xaa, 0xbb, 0xbb, 0xcc, 0xcc, 0xdd, 0xdd, 0xee, 0xee, 0xff, 0xff}
)

// kauthWriteGrant parses fsec, a kauth_filesec in host byte order, and
// names the account of the first PERMIT entry that grants a write right
// (kauthWriteRights) to anyone but root, or "" when there is none. Deny
// entries grant nothing; inherited and inherit-only entries count, since
// the latter are copied onto what is created inside. An entry naming the
// owner is refused too: without libc no GUID can be mapped to an account,
// and APFS returns a null owner GUID (ATTR_CMN_UUID), so nothing tells the
// owner's entry from another account's. It adds nothing the mode does not
// already give the owner, so chmod -N loses nothing. A blob that does not
// parse is an error, which the caller refuses.
func kauthWriteGrant(fsec []byte) (string, error) {
	if len(fsec) < kauthFilesecSize {
		return "", fmt.Errorf("truncated ACL (%d bytes)", len(fsec))
	}
	le := binary.LittleEndian // every macOS host is little-endian
	if m := le.Uint32(fsec); m != kauthFilesecMagic {
		return "", fmt.Errorf("unknown ACL format (magic %#x)", m)
	}
	count := le.Uint32(fsec[36:])
	if count == kauthNoACL {
		return "", nil
	}
	ents := fsec[kauthFilesecSize:]
	if uint64(count)*kauthACESize > uint64(len(ents)) {
		return "", fmt.Errorf("truncated ACL (%d entries in %d bytes)", count, len(ents))
	}
	for i := range uint64(count) {
		e := ents[i*kauthACESize:]
		var who [16]byte
		copy(who[:], e)
		flags, rights := le.Uint32(e[16:]), le.Uint32(e[20:])
		if flags&kauthACEKindMask != kauthACEPermit || rights&kauthWriteRights == 0 {
			continue
		}
		if who == kauthRoot() {
			continue
		}
		return kauthName(who), nil
	}
	return "", nil
}

func kauthRoot() [16]byte {
	var g [16]byte
	copy(g[:], kauthCompatUID[:]) // root's GeneratedUID is the uid 0 form
	return g
}

// kauthName describes the account a GUID names as well as can be done
// without libc (ls -le prints the name).
func kauthName(g [16]byte) string {
	id := strconv.FormatUint(uint64(binary.BigEndian.Uint32(g[12:])), 10)
	switch {
	case g == kauthEveryone:
		return "everyone"
	case [12]byte(g[:12]) == kauthGroupPrefix:
		return "group " + id
	case [12]byte(g[:12]) == kauthCompatUID:
		return "uid " + id
	case [12]byte(g[:12]) == kauthCompatGID:
		return "gid " + id
	}
	return fmt.Sprintf("the account %X-%X-%X-%X-%X (ls -le names it)", g[0:4], g[4:6], g[6:8], g[8:10], g[10:])
}

// The getattrlist(2) request home_acl_darwin.go makes, and the fixed part
// of its reply (FSOPT_PACK_INVAL_ATTRS keeps every requested attribute in
// place, zeroed when the filesystem has none): u_int32_t length;
// attribute_set_t returned (5 x u_int32_t, the first the common
// attributes); attrreference_t extended security {int32 offset, from the
// reference itself; u_int32_t length}. The kauth_filesec the reference
// points at follows.
const (
	attrCmnExtendedSecurity = 0x00400000

	attrReplyExtSec = 4 + 20
	attrReplyFixed  = attrReplyExtSec + 8
)

// parseAttrReply takes the getattrlist reply buf apart (see above) and
// returns the kauth_filesec, or nil when the object has no ACL.
func parseAttrReply(buf []byte) ([]byte, error) {
	le := binary.LittleEndian
	if len(buf) < attrReplyFixed {
		return nil, errors.New("short getattrlist reply")
	}
	total := uint64(le.Uint32(buf))
	if total < attrReplyFixed || total > uint64(len(buf)) {
		return nil, fmt.Errorf("getattrlist reply of %d bytes in a %d-byte buffer", total, len(buf))
	}
	if le.Uint32(buf[4:])&attrCmnExtendedSecurity == 0 {
		return nil, nil // the filesystem keeps no ACL for it
	}
	// attr_dataoffset is a signed 32-bit offset: sign-extend it by hand.
	off, n := int64(le.Uint32(buf[attrReplyExtSec:])), uint64(le.Uint32(buf[attrReplyExtSec+4:]))
	if off >= 1<<31 {
		off -= 1 << 32
	}
	if n == 0 {
		return nil, nil
	}
	start := attrReplyExtSec + off
	if start < attrReplyFixed || uint64(start)+n > total {
		return nil, fmt.Errorf("ACL at %d+%d outside the %d-byte getattrlist reply", start, n, total)
	}
	return buf[start : uint64(start)+n], nil
}
