package fleet

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
)

// MaxSnapshotBytes caps one snapshot file (a 1,000-session box is well
// under 2 MiB).
const MaxSnapshotBytes = 16 << 20

// boxNameRe is what a box name may look like: a short host name.
var boxNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// BoxName turns a host name into a box name ParseSnapshot accepts: a
// character outside [A-Za-z0-9._-] becomes "-", leading punctuation is
// dropped, a name over 64 characters is cut to its first DNS label and then
// to 64 characters, and an empty or secret-shaped result is "local".
func BoxName(host string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(host) {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	name := strings.TrimLeft(b.String(), "._-")
	if len(name) > 64 {
		name, _, _ = strings.Cut(name, ".")
		if len(name) > 64 {
			name = name[:64]
		}
	}
	if !validBox(name) {
		return "local"
	}
	return name
}

// WriteSnapshot validates s (Validate) and writes it to path atomically
// through a 0600 temp file renamed over path: a symlink at path is
// replaced, never written through. The parent (the obs dir) is made a
// private directory first: created 0700 when missing; when it exists it
// must be a real directory (not a symlink) owned by this user, and is
// chmod 0700. Errors are RejectErrors with a fixed reason.
func WriteSnapshot(path string, s *Snapshot) error {
	if err := Validate(s); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return reject(ReasonInvalidField)
	}
	data = append(data, '\n')
	if err := ensurePrivateDir(filepath.Dir(path)); err != nil {
		return err
	}
	if err := atomicfile.ReplacePrivate(path, data); err != nil {
		return reject(ReasonWriteFailed)
	}
	return nil
}

// ensurePrivateDir makes dir a 0700 directory of this user: created when
// missing (its parents 0700 too); refused when it is a symlink, not a
// directory, or owned by another user; tightened to 0700 otherwise.
func ensurePrivateDir(dir string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return reject(ReasonWriteFailed)
		}
		info, err = os.Lstat(dir)
	}
	if err != nil {
		return reject(ReasonUnreadable)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return reject(ReasonSymlink)
	}
	if !info.IsDir() {
		return reject(ReasonNotRegular)
	}
	if !ownedByMe(info) {
		return reject(ReasonWrongOwner)
	}
	if info.Mode().Perm() != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return reject(ReasonBadPermissions)
		}
	}
	return nil
}

// ownedByMe reports whether info's owner is this process's effective user.
func ownedByMe(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Geteuid()
}

// ReadSnapshot reads and validates one snapshot file. The file must be a
// regular file (a symlink is refused) of this user, not readable or
// writable by group or others, of at most MaxSnapshotBytes.
func ReadSnapshot(path string) (*Snapshot, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, openReject(err)
	}
	data, err := readPrivateFD(fd, path)
	if err != nil {
		return nil, err
	}
	return ParseSnapshot(data)
}

// openReject maps an open error to its reason: a symlink (ELOOP from
// O_NOFOLLOW) or anything else unreadable.
func openReject(err error) error {
	if errors.Is(err, unix.ELOOP) {
		return reject(ReasonSymlink)
	}
	return reject(ReasonUnreadable)
}

// readPrivateFD reads an open fd (closing it), refusing anything but a
// regular file of this user with no group or other permission bits, and
// anything larger than MaxSnapshotBytes.
func readPrivateFD(fd int, name string) ([]byte, error) {
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, reject(ReasonUnreadable)
	}
	if !info.Mode().IsRegular() {
		return nil, reject(ReasonNotRegular)
	}
	if !ownedByMe(info) {
		return nil, reject(ReasonWrongOwner)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, reject(ReasonBadPermissions)
	}
	if info.Size() > MaxSnapshotBytes {
		return nil, reject(ReasonTooLarge)
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxSnapshotBytes+1))
	if err != nil {
		return nil, reject(ReasonUnreadable)
	}
	if len(data) > MaxSnapshotBytes {
		return nil, reject(ReasonTooLarge)
	}
	return data, nil
}

// ParseSnapshot decodes one snapshot and holds it to Validate. Unknown
// fields are ignored (fields may be added within v1) and never carried.
// Any failure is a RejectError with a fixed reason: the file may come from
// another box or from anyone who can write the fleet directory, so its
// content is never echoed, not even in a decode error.
func ParseSnapshot(data []byte) (*Snapshot, error) {
	if len(data) > MaxSnapshotBytes {
		return nil, reject(ReasonTooLarge)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, reject(ReasonNotJSON)
	}
	var s Snapshot
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return nil, reject(ReasonNotJSON)
	}
	if err := Validate(&s); err != nil {
		return nil, err
	}
	return &s, nil
}
