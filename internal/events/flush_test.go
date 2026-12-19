package events

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// flushPromptBound is far under the writer's one-second sync tick (which
// Flush used to wait for) and far over one append plus fsync.
const flushPromptBound = 500 * time.Millisecond

// Flush must not wait for the one-second sync tick: it asks the writer to
// append and fsync now. Durability is unchanged: when Flush returns true
// every published frame is written and synced to the active segment.
func TestFlushSyncsWithoutWaitingForTheTick(t *testing.T) {
	dir := t.TempDir()
	b, err := OpenAt(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	for i := 1; i <= 3; i++ {
		b.Publish("probe", "s", map[string]any{"n": i})
		start := time.Now()
		if !b.Flush(2 * time.Second) {
			t.Fatalf("flush %d timed out", i)
		}
		if d := time.Since(start); d > flushPromptBound {
			t.Fatalf("flush %d took %v, want < %v (it waited for the sync tick)", i, d, flushPromptBound)
		}
		if w, s := b.written.Load(), b.synced.Load(); w != uint64(i) || s != uint64(i) {
			t.Fatalf("after flush %d: written=%d synced=%d", i, w, s)
		}
		if got := len(readLines(t, filepath.Join(dir, activeSegmentName))); got != i {
			t.Fatalf("after flush %d: %d lines on disk", i, got)
		}
		if b.Cursor() != Cursor(i) {
			t.Fatalf("after flush %d: cursor %d", i, b.Cursor())
		}
	}
}

// Flush racing Publish and Close stays race-free and never reports a frame
// durable that is not: a true Flush means synced covers what was enqueued.
// Concurrent flushers are each served promptly (40 durable flushes well
// inside the time two sync ticks would take), and Close lands mid-stream.
func TestFlushConcurrentWithPublishAndClose(t *testing.T) {
	b, err := OpenAt(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	const wantOK = 40
	var ok atomic.Int64
	reached := make(chan struct{})
	var once sync.Once
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				b.Publish("probe", "s", map[string]any{"i": i})
				target := b.enqueued.Load()
				if !b.Flush(2 * time.Second) {
					continue // closed under us
				}
				if s := b.synced.Load(); s < target {
					t.Errorf("flush true with synced=%d < enqueued=%d", s, target)
					return
				}
				if ok.Add(1) >= wantOK {
					once.Do(func() { close(reached) })
				}
			}
		}()
	}
	select {
	case <-reached:
	case <-time.After(1500 * time.Millisecond):
		t.Errorf("only %d of %d concurrent flushes completed in 1.5s", ok.Load(), wantOK)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if b.Flush(time.Second) {
		t.Fatal("flush on a closed bus reported success")
	}
}

func TestReadOnlyBusCloseDoesNotWriteDropsFile(t *testing.T) {
	dir := t.TempDir()
	w, err := OpenAt(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Commit("probe", "s", map[string]any{"n": 1}); err != nil {
		_ = w.Close()
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	dropsPath := filepath.Join(dir, dropsFileName)
	if _, err := os.Stat(dropsPath); !os.IsNotExist(err) {
		t.Fatalf("setup: expected no %s, got err=%v", dropsFileName, err)
	}

	ro, err := OpenAt(dir, Options{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	ro.Publish("probe", "s", map[string]any{"n": 2})
	if id := ro.PublishWithID("probe", "s", map[string]any{"n": 3}); id != "" {
		t.Fatalf("PublishWithID on read-only bus returned %q, want empty", id)
	}
	if err := ro.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dropsPath); !os.IsNotExist(err) {
		t.Fatalf("read-only Close created %s (err=%v)", dropsFileName, err)
	}
}

// A reader should not close its files before an already-started Ends call
// using the reader's disk lock has finished.
func TestReadOnlyBusCloseWaitsForInFlightEnds(t *testing.T) {
	dir := t.TempDir()
	writer, err := OpenAt(dir, Options{Private: true, KeepCorrupt: true})
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := writer.Commit("probe", "session", nil); err != nil {
		t.Fatal(err)
	}
	reader, err := OpenAt(dir, Options{ReadOnly: true, KeepCorrupt: true})
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()

	// Hold the disk lock so Ends blocks in flock while holding reader.ioMu.
	if err := writer.lockDisk(); err != nil {
		t.Fatal(err)
	}
	locked := true
	defer func() {
		if locked {
			writer.unlockDisk()
		}
	}()
	endDone := make(chan error, 1)
	go func() {
		_, _, err := reader.Ends()
		endDone <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for reader.ioMu.TryLock() {
		reader.ioMu.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("Ends did not enter the disk operation")
		}
		time.Sleep(time.Millisecond)
	}

	closeDone := make(chan error, 1)
	go func() { closeDone <- reader.Close() }()
	closedEarly := false
	select {
	case err := <-closeDone:
		if err != nil {
			t.Errorf("Close: %v", err)
		}
		closedEarly = true
	case <-time.After(200 * time.Millisecond):
	}
	writer.unlockDisk()
	locked = false
	select {
	case err := <-endDone:
		if err != nil {
			t.Errorf("in-flight Ends: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Ends did not return after writer released the lock")
	}
	if !closedEarly {
		select {
		case err := <-closeDone:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Close did not return after Ends finished")
		}
	} else {
		// Ensure this test releases any file that Ends opened after Close.
		reader.mu.Lock()
		if reader.activeFile != nil {
			_ = reader.activeFile.Close()
		}
		reader.mu.Unlock()
		t.Fatal("read-only Close returned before the in-flight Ends completed")
	}
}

func TestFlushReturnsImmediatelyOnFailedBus(t *testing.T) {
	b, err := OpenAt(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	b.enqueued.Store(1)
	b.fail(errors.New("injected disk failure"))

	start := time.Now()
	if b.Flush(2 * time.Second) {
		t.Fatal("Flush on a failed bus reported success")
	}
	if d := time.Since(start); d > 250*time.Millisecond {
		t.Fatalf("Flush on a failed bus waited %v, want fast return", d)
	}
}

// BenchmarkBusPublishFlush is one Publish followed by Flush, the shape of
// `agent-deck events publish`.
func BenchmarkBusPublishFlush(b *testing.B) {
	bus, err := OpenAt(b.TempDir(), Options{})
	if err != nil {
		b.Fatal(err)
	}
	defer bus.Close()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		bus.Publish("probe", "s", map[string]any{"i": i})
		if !bus.Flush(2 * time.Second) {
			b.Fatal("flush timed out")
		}
	}
}
