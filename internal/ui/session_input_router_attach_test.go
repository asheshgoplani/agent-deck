//go:build !windows

package ui

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestSessionInputRouterAttachDuringPoll(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	next := NewSessionInputRouter(r)
	defer next.Deactivate()
	defer w.Close()
	child := newConnectingCapture()
	attached := false
	poll := func(fd int, wait time.Duration) bool {
		if !attached {
			// Attach after Read has captured the dashboard state, before
			// returning the first readable byte. No second key follows.
			attached = true
			next.Activate(child, terminalCellRect{Width: 80, Height: 24}, 0)
			if _, err := w.Write([]byte{0x1b}); err != nil {
				t.Fatal(err)
			}
		}
		return pollFdReady(fd, wait)
	}
	if _, err := next.readWithPoll(make([]byte, 32), poll); err != nil {
		t.Fatal(err)
	}
	if !attached {
		t.Fatal("dashboard never polled")
	}
	awaitConnectingBytes(t, child, "\x1b")
}

// Inspect the queued writes before installation so scheduler load cannot
// affect the distinction between an escape key and a literal paste byte.
func TestSessionInputRouterPasteEscapesDoNotPause(t *testing.T) {
	r := NewSessionInputRouter(nil)
	q := r.BeginConnecting(t.Context(), 1, terminalCellRect{Width: 80, Height: 24}, 0)
	defer r.Deactivate()
	text := bracketedPasteStart + strings.Repeat("\x1b", 128) + bracketedPasteEnd
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, b := range []byte(text) {
		r.rawBuf = append(r.rawBuf, b)
		if _, err := r.routeToQueueLocked(false); err != nil {
			t.Fatal(err)
		}
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	var got strings.Builder
	for _, chunk := range q.chunks {
		if chunk.escape {
			t.Fatal("literal paste byte scheduled an Escape delay")
		}
		got.Write(chunk.data)
	}
	if got.String() != text {
		t.Fatal("paste bytes changed")
	}
}

// Hold the poll open while the first target changes. A byte for A must
// never reach B, even when the poll originally started on the dashboard.
func TestSessionInputRouterSwitchDuringPoll(t *testing.T) {
	for _, dashboard := range []bool{false, true} {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		defer w.Close()
		next := NewSessionInputRouter(r)
		defer next.Deactivate()
		attach := func() { next.Activate(newConnectingCapture(), terminalCellRect{Width: 80, Height: 24}, 0) }
		if !dashboard {
			attach()
		}
		b := newConnectingCapture()
		switched := false
		poll := func(fd int, wait time.Duration) bool {
			if !switched {
				switched = true
				if dashboard {
					attach()
				}
				if _, err := w.Write([]byte("a")); err != nil {
					t.Fatal(err)
				}
				next.Activate(b, terminalCellRect{Width: 80, Height: 24}, 0)
				if _, err := w.Write([]byte("b")); err != nil {
					t.Fatal(err)
				}
			}
			return pollFdReady(fd, wait)
		}
		deadline := time.Now().Add(5 * time.Second)
		for b.snapshot() == "" && time.Now().Before(deadline) {
			if _, err := next.readWithPoll(make([]byte, 32), poll); err != nil {
				t.Fatal(err)
			}
		}
		if got := b.snapshot(); got != "b" {
			t.Fatalf("dashboard=%v: B received %q", dashboard, got)
		}
	}
}
