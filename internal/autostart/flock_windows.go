//go:build windows

package autostart

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrLockBusy is returned when a non-blocking lock is already held by another
// process.
var ErrLockBusy = errors.New("autostart lock is already held")

// withFileLock is a best-effort fallback on Windows where flock is unavailable.
func withFileLock(path string, _ bool, fn func() error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create autostart lock dir: %w", err)
	}
	return fn()
}

// withFileLockContext checks ctx before running fn on Windows.
func withFileLockContext(ctx context.Context, path string, fn func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return withFileLock(path, false, fn)
}
