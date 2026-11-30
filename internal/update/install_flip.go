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

// flipCapture collects the flip made during one CaptureInstallFlip call.
type flipCapture struct {
	flip InstallFlip
	ok   bool
}

var (
	// attemptMu is held for the whole of a CaptureInstallFlip call, so one
	// captured install runs at a time and a flip can only belong to the
	// attempt that is running.
	attemptMu sync.Mutex

	flipMu     sync.Mutex   // guards activeFlip
	activeFlip *flipCapture // the running capture; nil outside one
)

// recordInstallFlip notes that the new binary now sits at path. It is kept
// only by the running CaptureInstallFlip; with none running, it is dropped,
// so no later attempt can report it as its own.
func recordInstallFlip(path string, at time.Time) {
	flipMu.Lock()
	defer flipMu.Unlock()
	if activeFlip != nil {
		activeFlip.flip, activeFlip.ok = InstallFlip{Path: path, At: at}, true
	}
}

// CaptureInstallFlip runs install and returns the flip it made, if any,
// with install's error: ok is false when install never renamed a new
// binary into place (it failed before the rename, or someone else, such as
// Homebrew, replaced the binary).
//
// Captures are serialized: a second concurrent call waits until the first
// returns, so each flip is reported by the attempt that made it and by no
// other. install must not call CaptureInstallFlip itself.
func CaptureInstallFlip(install func() error) (flip InstallFlip, ok bool, err error) {
	attemptMu.Lock()
	defer attemptMu.Unlock()

	c := &flipCapture{}
	flipMu.Lock()
	activeFlip = c
	flipMu.Unlock()
	defer func() {
		flipMu.Lock()
		activeFlip = nil
		flipMu.Unlock()
	}()

	err = install()

	flipMu.Lock()
	flip, ok = c.flip, c.ok
	flipMu.Unlock()
	return flip, ok, err
}
