//go:build darwin

package agentpaths

import (
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

// aclFix is the remedy an ACL refusal names: chmod -N removes every ACL
// entry of path (ls -le lists them first).
func aclFix(path string) string {
	return "chmod -N " + shellArg(path)
}

// homeGetattrlist fills buf with the getattrlist(2) reply for f when f is
// not nil, else for path without following a symlink. Tests replace it.
var homeGetattrlist = getattrlist

// The largest ACL macOS keeps is KAUTH_ACL_MAX_ENTRIES (128) entries.
const attrReplyMax = attrReplyFixed + kauthFilesecSize + 128*kauthACESize

func getattrlist(path string, f *os.File, buf []byte) error {
	al := unix.Attrlist{
		Bitmapcount: unix.ATTR_BIT_MAP_COUNT,
		Commonattr:  unix.ATTR_CMN_RETURNED_ATTRS | attrCmnExtendedSecurity,
	}
	var errno unix.Errno
	if f != nil {
		_, _, errno = unix.Syscall6(unix.SYS_FGETATTRLIST, //nolint:staticcheck // x/sys has no fgetattrlist wrapper; no cgo
			f.Fd(), uintptr(unsafe.Pointer(&al)),
			uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), unix.FSOPT_PACK_INVAL_ATTRS, 0)
	} else {
		p, err := unix.BytePtrFromString(path)
		if err != nil {
			return err
		}
		_, _, errno = unix.Syscall6(unix.SYS_GETATTRLIST, //nolint:staticcheck // x/sys has no getattrlist wrapper; no cgo
			uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&al)),
			uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), unix.FSOPT_NOFOLLOW|unix.FSOPT_PACK_INVAL_ATTRS, 0)
	}
	if errno != 0 {
		return errno
	}
	return nil
}

// aclWriteGrant reads the extended ACL of f (when not nil) or path (not
// following a symlink) with getattrlist(2), which needs no cgo, and names
// whoever an ALLOW entry lets write it, root excepted (see
// kauthWriteGrant), or "" when nobody. An ACL that cannot be read or
// parsed is an error, which the caller refuses.
func aclWriteGrant(path string, f *os.File) (string, error) {
	buf := make([]byte, attrReplyMax)
	if err := homeGetattrlist(path, f, buf); err != nil {
		return "", fmt.Errorf("getattrlist: %w", err)
	}
	fsec, err := parseAttrReply(buf)
	if err != nil {
		return "", err
	}
	if fsec == nil {
		return "", nil
	}
	return kauthWriteGrant(fsec)
}
