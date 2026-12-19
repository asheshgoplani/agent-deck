package trace

import (
	"os"
	"path/filepath"
	"testing"
)

// #3579 review 3: trace.Open built its SQLite name by concatenation, so the
// driver cut the path at the first '?': the trace store of a profile named
// "a?b" went to a plain file "a" beside it. It now uses the same escaped
// file: URI as statedb, so the file opened is the one named.
func TestIssue3579TraceOpenUsesTheLiteralPath(t *testing.T) {
	for _, name := range []string{"a?b", "x?mode=rwc", "team#2", "p%41"} {
		t.Run(name, func(t *testing.T) {
			profiles := t.TempDir()
			path := filepath.Join(profiles, name, "trace.db")
			s, err := Open(path)
			if err != nil {
				t.Fatalf("Open(%q): %v", path, err)
			}
			_ = s.Close()
			if fi, err := os.Stat(path); err != nil || fi.Size() == 0 {
				t.Errorf("trace.db at the literal path missing or empty: %v", err)
			}
			entries, err := os.ReadDir(profiles)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if e.Name() != name {
					t.Errorf("Open(%q) created %s in the profiles dir", path, e.Name())
				}
			}
			ro, err := OpenReadOnly(path)
			if err != nil {
				t.Fatalf("OpenReadOnly(%q): %v", path, err)
			}
			_ = ro.Close()
		})
	}
}

// A relative trace path opens relative to the working directory, for the
// writer and the read-only opener alike.
func TestIssue3579TraceRelativePath(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	rel := filepath.Join("rel", "trace.db")
	s, err := Open(rel)
	if err != nil {
		t.Fatalf("Open(%q): %v", rel, err)
	}
	_ = s.Close()
	ro, err := OpenReadOnly(rel)
	if err != nil {
		t.Fatalf("OpenReadOnly(%q): %v", rel, err)
	}
	_ = ro.Close()
	if _, err := os.Stat(filepath.Join(cwd, rel)); err != nil {
		t.Errorf("relative trace.db not under the working directory: %v", err)
	}
}
