package recall

import (
	"os"
	"path/filepath"
	"testing"
)

func TestQueue_EnqueueDrainNewestFirstDeduped(t *testing.T) {
	q := filepath.Join(t.TempDir(), "recall", "queue.jsonl")
	if got, err := Drain(q); err != nil || got != nil {
		t.Fatalf("empty drain: %v %v", got, err)
	}
	for i, p := range []string{"/a.jsonl", "/b.jsonl", "/a.jsonl"} {
		if err := Enqueue(q, QueueEntry{TS: int64(i + 1), Harness: "claude", Path: p, Event: "Stop"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := Enqueue(q, QueueEntry{Path: ""}); err == nil {
		t.Fatal("empty path must be refused")
	}
	if n := QueueLen(q); n != 3 {
		t.Fatalf("len %d", n)
	}
	// A torn trailing line is skipped, not fatal.
	f, _ := os.OpenFile(q, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(`{"ts":9,"path":"/c.js`)
	f.Close()
	got, err := Drain(q)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Path != "/a.jsonl" || got[0].TS != 3 || got[1].Path != "/b.jsonl" {
		t.Fatalf("drained %+v", got)
	}
	if _, err := os.Stat(q); !os.IsNotExist(err) {
		t.Fatal("queue must be gone after a drain")
	}
	if _, err := os.Stat(q + ".draining"); !os.IsNotExist(err) {
		t.Fatal("draining file must be removed")
	}
}

func TestQueue_TightensExistingQueue(t *testing.T) {
	dir := filepath.Join(t.TempDir(), DirName)
	path := filepath.Join(dir, queueName)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Enqueue(path, QueueEntry{Path: "test.jsonl"}); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]os.FileMode{dir: 0o700, path: 0o600} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s mode = %04o, want %04o", filepath.Base(p), got, want)
		}
	}
}

func TestQueue_DrainPreservesQueueWhenDirectoryIsRejected(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, queueName)
	if err := Enqueue(path, QueueEntry{Path: "test.jsonl"}); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), DirName)
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Drain(filepath.Join(link, queueName)); err == nil {
		t.Error("drain through an unexpected directory link succeeded")
	}
	if QueueLen(path) != 1 {
		t.Error("failed drain lost a queued entry")
	}
}
