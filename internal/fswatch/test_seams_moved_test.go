package fswatch

import "time"

// Moved from internal/fswatch/watcher.go.
func newPollingWatcher(interval time.Duration) *Watcher {
	return newPollingWatcherWith(interval, Options{}, nil)
}
