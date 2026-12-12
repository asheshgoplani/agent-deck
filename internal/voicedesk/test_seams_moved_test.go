package voicedesk

import "time"

// Moved from internal/voicedesk/pending.go.
//
// MemStore is a Store in memory (tests).
type MemStore struct {
	m         map[string]Pending
	used      map[string]string
	restarted map[string]time.Time
}

// Moved from internal/voicedesk/pending.go.
func NewMemStore() *MemStore { return &MemStore{m: map[string]Pending{}, used: map[string]string{}} }

// Moved from internal/voicedesk/pending.go.
//
// UsedAction: see FileStore.UsedAction.
func (s *MemStore) UsedAction(token string) string { return s.used[token] }

// Moved from internal/voicedesk/pending.go.
func (s *MemStore) Put(p Pending) error { s.m[p.Token] = p; return nil }

// Moved from internal/voicedesk/pending.go.
func (s *MemStore) Sweep() {}

// Moved from internal/voicedesk/pending.go.
func (s *MemStore) Take(token string) (Pending, error) {
	p, ok := s.m[token]
	if !ok {
		return Pending{}, ErrNoPending
	}
	delete(s.m, token)
	if s.used != nil {
		s.used[token] = p.Action
	}
	return p, nil
}

// Moved from internal/voicedesk/pending.go.
func (s *MemStore) Peek(token string) (Pending, error) {
	p, ok := s.m[token]
	if !ok {
		return Pending{}, ErrNoPending
	}
	return p, nil
}

// Moved from internal/voicedesk/pending.go.
//
// Len is the number of stored questions (tests).
func (s *MemStore) Len() int { return len(s.m) }

// Moved from internal/voicedesk/pending.go.
//
// MarkRestarted: see FileStore.MarkRestarted.
func (s *MemStore) MarkRestarted(ss []Session, at time.Time) {
	if s.restarted == nil {
		s.restarted = map[string]time.Time{}
	}
	for _, x := range ss {
		s.restarted[restartKey(x.Host, x.ID)] = at
	}
}

// Moved from internal/voicedesk/pending.go.
//
// RestartedSince: see FileStore.RestartedSince.
func (s *MemStore) RestartedSince(since time.Time) map[string]bool {
	out := map[string]bool{}
	for k, at := range s.restarted {
		if !at.Before(since) {
			out[k] = true
		}
	}
	return out
}
