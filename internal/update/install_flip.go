package update

import (
	"sync"
	"time"
)

// InstallFlip is one replacement of the agent-deck binary by the
// self-update: the path the new binary was renamed onto and when. The
// caller that knows the versions (recordUpdateAttempt) writes it to the
// update log, so the log says when and where a binary was flipped instead
// of leaving it to be guessed from the file's mtime.
type InstallFlip struct {
	Path string
	At   time.Time
}

// FlipRecorder receives the flip of one update attempt. The attempt makes
// one and hands it to PerformVerifiedUpdate, which hands it to the rename;
// nothing is shared between attempts, so an install can only ever be
// reported by the attempt that passed in its recorder. A nil recorder
// records nothing.
type FlipRecorder struct {
	mu   sync.Mutex
	flip InstallFlip
	ok   bool
}

// Record notes that the new binary now sits at path, as of at. The
// installer calls it right after the rename succeeds.
func (r *FlipRecorder) Record(path string, at time.Time) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.flip, r.ok = InstallFlip{Path: path, At: at}, true
}

// Flip returns the recorded flip; ok is false when the install never
// renamed a new binary into place (it failed before the rename, or someone
// else, such as Homebrew, replaced the binary).
func (r *FlipRecorder) Flip() (flip InstallFlip, ok bool) {
	if r == nil {
		return InstallFlip{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.flip, r.ok
}
