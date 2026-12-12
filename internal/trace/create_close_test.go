package trace

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// createPrivate must report a failed close of the new trace.db handle on
// every path: a lost close error on a writable file can hide data loss.
func TestCreatePrivateReportsCloseError(t *testing.T) {
	closeErr := errors.New("close failed")
	origChmod, origClose := privateChmod, privateClose
	t.Cleanup(func() { privateChmod, privateClose = origChmod, origClose })
	privateClose = func(f *os.File) error { _ = f.Close(); return closeErr }

	// Success path: the close error is the result.
	if err := createPrivate(filepath.Join(t.TempDir(), "trace.db")); !errors.Is(err, closeErr) {
		t.Fatalf("createPrivate with a failing close = %v, want the close error", err)
	}

	// Chmod failure: both errors are reported.
	chmodErr := errors.New("chmod failed")
	privateChmod = func(*os.File) error { return chmodErr }
	err := createPrivate(filepath.Join(t.TempDir(), "trace.db"))
	if !errors.Is(err, chmodErr) || !errors.Is(err, closeErr) {
		t.Fatalf("createPrivate with failing chmod and close = %v, want both errors", err)
	}
}
