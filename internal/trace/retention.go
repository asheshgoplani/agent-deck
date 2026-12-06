package trace

import (
	"errors"
	"time"
)

// PruneResult counts the rows PruneOlderThan deleted.
type PruneResult struct {
	Traces int64
	Spans  int64
	Events int64
}

// PruneOlderThan deletes spans and events older than cutoff, and traces
// left with neither. (red stub)
func (s *Store) PruneOlderThan(cutoff time.Time) (PruneResult, error) {
	return PruneResult{}, nil
}

// OpenReadOnly opens an existing trace.db read-only. (red stub)
func OpenReadOnly(path string) (*Store, error) {
	return nil, errors.New("trace: read-only open not implemented")
}
