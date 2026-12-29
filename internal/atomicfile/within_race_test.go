package atomicfile_test

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
)

// The tree belongs to someone else, who can change it while the write runs. A
// directory swapped for a link that leaves the root, after the containment
// check and before the file is created, must not take the write along.
func TestWriteFileWithin_ParentSwappedDuringWrite(t *testing.T) {
	proj, outside := withinFixture(t, func(_, deep string) string { return deep })
	dir, parked, link := filepath.Join(proj, "d"), filepath.Join(proj, "d.parked"), filepath.Join(proj, "sdir")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	escaped := func() []string {
		var found []string
		_ = filepath.WalkDir(outside, func(p string, _ os.DirEntry, err error) error {
			if err == nil && p != outside && p != filepath.Join(outside, "deep") {
				found = append(found, p)
			}
			return nil
		})
		return found
	}

	var stop atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		for !stop.Load() {
			// d is the real directory, then the link out, then real again.
			_ = os.Rename(dir, parked)
			_ = os.Rename(link, dir)
			_ = os.Rename(dir, link)
			_ = os.Rename(parked, dir)
		}
	}()

	wrote := 0
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && len(escaped()) == 0 {
		for range 50 {
			if atomicfile.WriteFileWithin(proj, filepath.Join(dir, "sub", "f.json"), []byte("x"), 0o600) == nil {
				wrote++
			}
		}
	}
	stop.Store(true)
	<-done
	if got := escaped(); len(got) != 0 {
		t.Fatalf("written outside the root: %v", got)
	}
	if wrote == 0 {
		t.Fatal("no write succeeded, the test proved nothing")
	}
}

// A dangling directory link is refused whatever its name holds, and the root
// itself is not a file inside the root.
func TestWriteFileWithin_RefusesDottedDanglingLinkAndRoot(t *testing.T) {
	proj, outside := withinFixture(t, func(_, deep string) string { return deep })
	link := filepath.Join(proj, "v1..v2")
	if err := os.Symlink(filepath.Join(outside, "missing"), link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(link, "f.json"), filepath.Join(link, "sub", "f.json"), proj} {
		if err := atomicfile.CheckWithin(proj, path); err == nil {
			t.Errorf("CheckWithin accepted %s", path)
		}
		if err := atomicfile.WriteFileWithin(proj, path, []byte("x"), 0o600); err == nil {
			t.Errorf("WriteFileWithin accepted %s", path)
		}
	}
	if _, err := os.Lstat(filepath.Join(outside, "missing")); !os.IsNotExist(err) {
		t.Errorf("link destination created (err %v)", err)
	}
}

// An absolute link to a directory inside the root keeps working: os.Root
// itself refuses absolute links, so they are resolved before it is used.
func TestWriteFileWithin_AbsoluteDirectoryLinkInsideRoot(t *testing.T) {
	proj, _ := withinFixture(t, func(_, deep string) string { return deep })
	real := filepath.Join(proj, "real")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(proj, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if err := atomicfile.WriteFileWithin(proj, filepath.Join(link, "sub", "f.json"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(real, "sub", "f.json")); err != nil || string(got) != "new" {
		t.Fatalf("local target holds %q, %v", got, err)
	}
}
