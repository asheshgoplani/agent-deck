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

var (
	installFlipMu sync.Mutex
	lastFlip      InstallFlip
	hasFlip       bool
)

// recordInstallFlip notes that the new binary now sits at path.
func recordInstallFlip(path string, at time.Time) {
	installFlipMu.Lock()
	defer installFlipMu.Unlock()
	lastFlip, hasFlip = InstallFlip{Path: path, At: at}, true
}

// TakeInstallFlip returns the last flip this process made and clears it;
// ok is false when no install has flipped a binary since the last take.
func TakeInstallFlip() (flip InstallFlip, ok bool) {
	installFlipMu.Lock()
	defer installFlipMu.Unlock()
	flip, ok = lastFlip, hasFlip
	lastFlip, hasFlip = InstallFlip{}, false
	return flip, ok
}
