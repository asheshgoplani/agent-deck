//go:build unix

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// PR 2987 follow-up: swapping a referenced file for a FIFO after inventory must
// not hang readBundleFile; it must fail promptly.
func TestReadBundleFileRejectsFIFO(t *testing.T) {
	folder := t.TempDir()
	p := filepath.Join(folder, "index.html")
	if err := os.WriteFile(p, []byte("<html>ok</html>"), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(folder)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	entries, err := collectBundleEntries(root)
	if err != nil || len(entries) != 1 {
		t.Fatalf("collectBundleEntries = %v, %v", entries, err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(p, 0600); err != nil {
		t.Fatal(err)
	}

	errCh := make(chan error, 1)
	go func() {
		_, rerr := readBundleFile(root, entries[0])
		errCh <- rerr
	}()
	select {
	case rerr := <-errCh:
		if rerr == nil {
			t.Fatal("readBundleFile accepted a FIFO, want error")
		}
	case <-time.After(2 * time.Second):
		// Unblock the stuck reader by opening the write side so the test cleans up.
		if w, oerr := os.OpenFile(p, os.O_WRONLY|syscall.O_NONBLOCK, 0); oerr == nil {
			_ = w.Close()
		}
		t.Fatal("readBundleFile hung on FIFO")
	}
}

// Rework B1: openBundleFileNoBlock must reject a non-regular file (e.g. FIFO)
// via pre-open root.Lstat before open(2) runs, matching internal/filelinks.
func TestOpenBundleFileNoBlockRejectsNonRegularBeforeOpen(t *testing.T) {
	folder := t.TempDir()
	p := filepath.Join(folder, "pipe.html")
	if err := syscall.Mkfifo(p, 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(folder)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	f, err := openBundleFileNoBlock(root, "pipe.html")
	if err == nil {
		_ = f.Close()
		t.Fatal("openBundleFileNoBlock opened a FIFO instead of rejecting it via pre-open Lstat")
	}
}
