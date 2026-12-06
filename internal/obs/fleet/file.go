package fleet

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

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
// to 64 characters, and an empty result is "local".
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
	if !boxNameRe.MatchString(name) {
		return "local"
	}
	return name
}

// errNotRegular is a snapshot path that is a symlink, FIFO, device or
// directory.
var errNotRegular = errors.New("not a regular file")

// WriteSnapshot writes s to path atomically: a 0600 temp file in the same
// directory (created 0700 if missing) renamed over path. A symlink at path
// is replaced, never written through, and an existing wider file ends up
// 0600.
func WriteSnapshot(path string, s *Snapshot) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding snapshot: %w", err)
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("creating snapshot dir: %w", err)
	}
	if err := atomicfile.ReplacePrivate(path, data); err != nil {
		return fmt.Errorf("writing snapshot %s: %w", path, err)
	}
	return nil
}

// ReadSnapshot reads and validates one snapshot file. The file must be a
// regular file (a symlink is refused) of at most MaxSnapshotBytes.
func ReadSnapshot(path string) (*Snapshot, error) {
	data, err := readRegular(path)
	if err != nil {
		return nil, err
	}
	return ParseSnapshot(data)
}

// readRegular reads path without following a symlink and without blocking
// on a FIFO, refusing anything but a regular file and anything larger than
// MaxSnapshotBytes.
func readRegular(path string) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return nil, errNotRegular
		}
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errNotRegular
	}
	if info.Size() > MaxSnapshotBytes {
		return nil, fmt.Errorf("larger than %d bytes", MaxSnapshotBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxSnapshotBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxSnapshotBytes {
		return nil, fmt.Errorf("larger than %d bytes", MaxSnapshotBytes)
	}
	return data, nil
}

// ParseSnapshot decodes and validates one snapshot: schema v1, a box name
// that looks like a host name, and a taken_at time. Unknown fields are
// ignored (fields may be added within v1). Every other string is then
// held to its privacy class (see sanitize): the file may come from
// another box or from anyone who can write the fleet directory.
func ParseSnapshot(data []byte) (*Snapshot, error) {
	if len(data) > MaxSnapshotBytes {
		return nil, fmt.Errorf("snapshot larger than %d bytes", MaxSnapshotBytes)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, errors.New("snapshot is not a JSON object")
	}
	var s Snapshot
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return nil, fmt.Errorf("decoding snapshot: %w", err)
	}
	if s.Schema != SnapshotSchemaV1 {
		return nil, fmt.Errorf("snapshot schema is not %s", SnapshotSchemaV1)
	}
	if !boxNameRe.MatchString(s.Box) {
		return nil, errors.New("snapshot box name is missing or not a host name")
	}
	if s.TakenAt.IsZero() {
		return nil, errors.New("snapshot has no taken_at")
	}
	sanitize(&s)
	return &s, nil
}
