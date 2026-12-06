package fleet

import "errors"

var errNotImplemented = errors.New("fleet: not implemented")

// WriteSnapshot writes s to path atomically with mode 0600.
func WriteSnapshot(path string, s *Snapshot) error { return errNotImplemented }

// ReadSnapshot reads and validates one snapshot file.
func ReadSnapshot(path string) (*Snapshot, error) { return nil, errNotImplemented }

// ParseSnapshot decodes and validates one snapshot.
func ParseSnapshot(data []byte) (*Snapshot, error) { return nil, errNotImplemented }

// MaxSnapshotBytes caps one snapshot file.
const MaxSnapshotBytes = 16 << 20
