package events

import "sync"

// Moved from internal/events/default.go.
//
// resetDefaultForTest lets tests re-run openDefault() under a fresh
// HOME/XDG sandbox (testutil.IsolateHome pattern). Test-only.
func resetDefaultForTest() {
	_ = CloseDefault()
	defaultMu.Lock()
	defaultBus = nil
	profileBuses = nil
	busSnapshot.Store([]*Bus(nil))
	defaultClosed = false
	defaultMu.Unlock()
	tapMu.Lock()
	tapQueue = nil
	tapDone = nil
	tapClosed = false
	tapDropped.Store(0)
	tapAbandoned.Store(false)
	timeoutOnce = sync.Once{}
	closeDone = nil
	closeErr = nil
	tapMu.Unlock()
}
