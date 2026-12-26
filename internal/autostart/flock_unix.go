//go:build !windows

package autostart

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// ErrLockBusy is returned when a non-blocking lock is already held by another
// process.
var ErrLockBusy = errors.New("autostart lock is already held")

const lockPollInterval = 25 * time.Millisecond

// withFileLock acquires an exclusive advisory flock on path for the duration of
// fn. When nonblocking is true and another process holds the lock, ErrLockBusy
// is returned without running fn.
func withFileLock(path string, nonblocking bool, fn func() error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create autostart lock dir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open autostart lock %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	how := syscall.LOCK_EX
	if nonblocking {
		how |= syscall.LOCK_NB
	}
	for {
		// #nosec G115 -- OS file descriptors fit in int on Unix platforms.
		err = syscall.Flock(int(f.Fd()), how)
		if err == nil {
			break
		}
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if nonblocking && errors.Is(err, syscall.EWOULDBLOCK) {
			return ErrLockBusy
		}
		return fmt.Errorf("acquire autostart lock %s: %w", path, err)
	}
	// #nosec G115 -- OS file descriptors fit in int on Unix platforms.
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()

	return fn()
}

// withFileLockContext acquires an exclusive advisory flock on path while
// honoring ctx cancellation if another process holds the lock.
func withFileLockContext(ctx context.Context, path string, fn func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create autostart lock dir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open autostart lock %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	for {
		// #nosec G115 -- OS file descriptors fit in int on Unix platforms.
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return fmt.Errorf("acquire autostart lock %s: %w", path, err)
		}
		timer := time.NewTimer(lockPollInterval)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return ctx.Err()
		case <-timer.C:
		}
	}
	// #nosec G115 -- OS file descriptors fit in int on Unix platforms.
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()

	return fn()
}
