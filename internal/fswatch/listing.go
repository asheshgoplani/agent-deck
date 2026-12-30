package fswatch

import (
	"os"
	"sync"
	"time"
)

// Listing caches the immediate entries of one directory. The zero value
// is ready to use. It retains no descriptors and starts no watcher.
type Listing struct {
	mu      sync.Mutex
	path    string
	info    os.FileInfo
	readAt  time.Time
	entries []os.DirEntry
}

// Invalidate forces the next ReadDir to reload even if directory timestamps
// did not change between two watcher notifications.
func (l *Listing) Invalidate() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.info = nil
	l.entries = nil
}

// ReadDir returns a shared, read-only listing. Only membership is cached.
// Read file contents separately to see in-place writes.
func (l *Listing) ReadDir(path string) ([]os.DirEntry, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	// Sample before listing so a concurrent change invalidates the next read.
	readAt := time.Now()
	info, err := os.Stat(path)
	if err != nil {
		l.info = nil
		return nil, err
	}
	if path == l.path && l.info != nil && sameListing(l.info, info, l.readAt, false) {
		return l.entries, nil
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		l.info = nil
		return nil, err
	}
	l.path, l.info, l.readAt, l.entries = path, info, readAt, entries
	return entries, nil
}
