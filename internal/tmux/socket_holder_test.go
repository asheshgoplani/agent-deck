package tmux

import (
	"net"
	"path/filepath"
	"testing"
	"time"
)

// socketFileHeld tells a socket some process still has bound (a live server,
// possibly too busy to accept: #3634) from the file an exited server leaves
// behind, through the kernel's table on Linux and, where there is none,
// through connects.
func TestSocketFileHeld(t *testing.T) {
	dir := t.TempDir()
	refusing := filepath.Join(dir, "refusing")
	refusingSocketFile(t, refusing)
	recordRefusingOwnerIfNeeded(t, refusing)
	stale := filepath.Join(dir, "stale")
	leaveStaleSocketFile(t, stale) // nothing bound
	listening := filepath.Join(dir, "listening")
	l, err := net.Listen("unix", listening)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	missing := filepath.Join(dir, "missing")

	for _, tc := range []struct {
		path string
		want bool
	}{{refusing, true}, {listening, true}, {stale, false}, {missing, false}} {
		resetSocketHeldCacheForTest()
		if got := socketFileHeld(tc.path); got != tc.want {
			t.Errorf("socketFileHeld(%s) = %v, want %v", filepath.Base(tc.path), got, tc.want)
		}
	}
	resetSocketHeldCacheForTest()
}

// The connect fallback (no kernel table) reads a socket that accepts as
// held and one that refuses every connect as not held.
func TestSocketAcceptsWithin(t *testing.T) {
	dir := t.TempDir()
	stale := filepath.Join(dir, "stale")
	leaveStaleSocketFile(t, stale)
	listening := filepath.Join(dir, "listening")
	l, err := net.Listen("unix", listening)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })

	if !socketAcceptsWithin(listening, 3, 30*time.Millisecond) {
		t.Error("a listening socket read as not accepting")
	}
	start := time.Now()
	if socketAcceptsWithin(stale, 3, 30*time.Millisecond) {
		t.Error("a stale socket file read as accepting")
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("refused connects took %s, want about the window", d)
	}
}
