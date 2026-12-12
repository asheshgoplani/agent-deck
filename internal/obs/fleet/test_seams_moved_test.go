package fleet

import "golang.org/x/sys/unix"

// Moved from internal/obs/fleet/file.go.
//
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
