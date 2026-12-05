package statedb

import (
	"errors"
	"time"
)

// StatusTransition is one row of a session's status history.
type StatusTransition struct {
	InstanceID string
	Status     string
	PrevStatus string
	At         time.Time
	Dwell      time.Duration
}

var errStatusHistoryNotImplemented = errors.New("statedb: status history not implemented")

// statusHistoryNow is the clock the history readers measure dwell against.
var statusHistoryNow = time.Now

func migrateStatusHistory(e execer) error { return nil }

func (s *StateDB) StatusHistory(id string, since time.Time) ([]StatusTransition, error) {
	return nil, errStatusHistoryNotImplemented
}

func (s *StateDB) TimeInStatus(id string, since time.Time) (map[string]time.Duration, error) {
	return nil, errStatusHistoryNotImplemented
}

func (s *StateDB) RecentTransitions(since time.Time, limit int) ([]StatusTransition, error) {
	return nil, errStatusHistoryNotImplemented
}

func (s *StateDB) PruneStatusHistory(olderThan time.Time) (int64, error) {
	return 0, errStatusHistoryNotImplemented
}
