package ui

import (
	"context"
	"io"
	"os"
	"testing"
	"time"
)

func TestSessionInputRouterDelayedSequence(t *testing.T) {
	for name, tail := range map[string]string{"arrow": "[A", "ss3": "OC", "modified": "[1;5D", "paste": "[200~text\x1b[201~"} {
		t.Run(name, func(t *testing.T) {
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			next := NewSessionInputRouter(r)
			child := &chunkCapture{connectingCapture: newConnectingCapture()}
			next.Activate(child, terminalCellRect{Width: 80, Height: 24}, 0)
			defer next.Deactivate()
			done := make(chan struct{})
			go func() {
				defer close(done)
				var b [32]byte
				for {
					if _, err := next.Read(b[:]); err != nil {
						return
					}
				}
			}()
			defer func() { _ = w.Close(); <-done }()
			if _, err = io.WriteString(w, "\x1b"); err != nil {
				t.Fatal(err)
			}
			time.Sleep(25 * time.Millisecond)
			if _, err = io.WriteString(w, tail); err != nil {
				t.Fatal(err)
			}
			awaitConnectingBytes(t, child.connectingCapture, "\x1b"+tail)
			if got := child.firstChunk(); got == "\x1b" {
				t.Fatalf("split %q after Escape", tail)
			}
		})
	}
}

func TestSessionInputRouterEscapeBeforeInstall(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		q := newSessionInputQueue(context.Background(), 1)
		for _, key := range []string{"\x1b", "b"} {
			if _, err := io.WriteString(q, key); err != nil {
				t.Fatal(err)
			}
		}
		child := &chunkCapture{connectingCapture: newConnectingCapture()}
		if cancel {
			q.stop()
			if q.install(child) || child.firstChunk() != "" {
				t.Fatal("cancelled generation forwarded input")
			}
			continue
		}
		if !q.install(child) {
			t.Fatal("writer unavailable")
		}
		t.Cleanup(q.stop)
		awaitConnectingBytes(t, child.connectingCapture, "\x1bb")
		if got := child.firstChunk(); got != "\x1b" {
			t.Fatalf("queued Escape merged into %q", got)
		}
	}
}

func TestSessionInputRouterDelayedPrefix(t *testing.T) {
	for _, tail := range []string{"O", "["} {
		t.Run(tail, func(t *testing.T) {
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			next := NewSessionInputRouter(r)
			child := &chunkCapture{connectingCapture: newConnectingCapture()}
			next.Activate(child, terminalCellRect{Width: 80, Height: 24}, 0)
			defer next.Deactivate()
			done := make(chan struct{})
			go func() {
				defer close(done)
				var b [32]byte
				for {
					if _, err := next.Read(b[:]); err != nil {
						return
					}
				}
			}()
			defer func() { _ = w.Close(); <-done }()
			if _, err = io.WriteString(w, "\x1b"); err != nil {
				t.Fatal(err)
			}
			time.Sleep(25 * time.Millisecond)
			if _, err = io.WriteString(w, tail); err != nil {
				t.Fatal(err)
			}
			awaitConnectingBytes(t, child.connectingCapture, "\x1b"+tail)
			if got := child.firstChunk(); got != "\x1b" {
				t.Fatalf("Escape merged with %q", tail)
			}
		})
	}
}
