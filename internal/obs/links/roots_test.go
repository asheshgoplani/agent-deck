package links

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/recall/reader"
)

// assertNothingStored fails if any table holds a row: a refused Scan must
// not leave a cursor (which would carry the path) or any link or error.
func assertNothingStored(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, table := range []string{"obs_session_link", "obs_session_error", "obs_scan_cursor"} {
		if rows := dumpTable(t, db, table); len(rows) != 0 {
			t.Fatalf("%s has %d rows after a refused scan: %q", table, len(rows), rows)
		}
	}
}

func mustRefuse(t *testing.T, db *sql.DB, roots []Root, s Session, want error) {
	t.Helper()
	nl, ne, err := Scan(context.Background(), db, roots, s)
	if !errors.Is(err, want) {
		t.Fatalf("Scan(%q) = (%d, %d, %v), want %v", s.TranscriptPath, nl, ne, err, want)
	}
	if nl != 0 || ne != 0 {
		t.Fatalf("refused Scan reported (%d, %d), want (0, 0)", nl, ne)
	}
	assertNothingStored(t, db)
}

// fixtureIn copies testdata/name into dir.
func fixtureIn(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestScanRefusesPathOutsideRoots(t *testing.T) {
	root := t.TempDir()
	outside := copyFixture(t, "claude.jsonl") // another temp dir
	roots := []Root{{Tool: "claude", Dir: root}}
	cases := []struct {
		name  string
		roots []Root
		path  string
	}{
		{"outside every root", roots, outside},
		{"no roots at all", nil, outside},
		{"root of another tool", []Root{{Tool: "codex", Dir: filepath.Dir(outside)}}, outside},
		{"relative path", []Root{{Tool: "claude", Dir: "."}}, filepath.Join("testdata", "claude.jsonl")},
		{"dot-dot out of the root", roots, filepath.Join(root, "..", filepath.Base(filepath.Dir(outside)), "claude.jsonl")},
		{"missing file outside the roots", roots, filepath.Join(filepath.Dir(outside), "gone.jsonl")},
		{"a relative root never matches", []Root{{Tool: "claude", Dir: "testdata"}}, filepath.Join(mustAbs(t, "testdata"), "claude.jsonl")},
		{"the filesystem root is never a root", []Root{{Tool: "claude", Dir: "/"}}, outside},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := openTestDB(t)
			mustRefuse(t, db, tc.roots, Session{ID: "s1", Tool: "claude", TranscriptPath: tc.path}, ErrOutsideRoots)
		})
	}
}

func mustAbs(t *testing.T, p string) string {
	t.Helper()
	abs, err := filepath.Abs(p)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

func TestScanRefusesSymlinkOutOfRoot(t *testing.T) {
	root := t.TempDir()
	roots := []Root{{Tool: "claude", Dir: root}}
	outside := copyFixture(t, "claude.jsonl")

	t.Run("file symlink pointing outside", func(t *testing.T) {
		db := openTestDB(t)
		link := filepath.Join(root, "link.jsonl")
		if err := os.Symlink(outside, link); err != nil {
			t.Fatal(err)
		}
		mustRefuse(t, db, roots, Session{ID: "s1", Tool: "claude", TranscriptPath: link}, ErrOutsideRoots)
	})
	t.Run("symlinked parent dir pointing outside", func(t *testing.T) {
		db := openTestDB(t)
		dir := filepath.Join(root, "proj")
		if err := os.Symlink(filepath.Dir(outside), dir); err != nil {
			t.Fatal(err)
		}
		mustRefuse(t, db, roots, Session{ID: "s1", Tool: "claude", TranscriptPath: filepath.Join(dir, "claude.jsonl")}, ErrOutsideRoots)
	})
	t.Run("dangling symlink", func(t *testing.T) {
		db := openTestDB(t)
		link := filepath.Join(root, "dangling.jsonl")
		if err := os.Symlink(filepath.Join(filepath.Dir(outside), "nothing-here.jsonl"), link); err != nil {
			t.Fatal(err)
		}
		mustRefuse(t, db, roots, Session{ID: "s1", Tool: "claude", TranscriptPath: link}, ErrOutsideRoots)
	})
}

func TestScanReadsTranscriptInsideRoot(t *testing.T) {
	root := t.TempDir()
	path := fixtureIn(t, filepath.Join(root, "-home-u-proj"), "claude.jsonl")
	const wantLinks = 3 // testdata/claude.jsonl: one pr, one review, one issue

	t.Run("plain path", func(t *testing.T) {
		db := openTestDB(t)
		mustScanIn(t, db, []Root{{Tool: "claude", Dir: root}}, Session{ID: "s1", Tool: "claude", TranscriptPath: path})
		assertLinkCount(t, db, "s1", wantLinks)
	})
	t.Run("root reached through a symlink", func(t *testing.T) {
		// Worker-scratch homes symlink projects/ back into a config dir.
		db := openTestDB(t)
		alias := filepath.Join(t.TempDir(), "projects")
		if err := os.Symlink(root, alias); err != nil {
			t.Fatal(err)
		}
		mustScanIn(t, db, []Root{{Tool: "claude", Dir: alias}}, Session{ID: "s1", Tool: "claude", TranscriptPath: filepath.Join(alias, "-home-u-proj", "claude.jsonl")})
		assertLinkCount(t, db, "s1", wantLinks)
	})
	t.Run("symlink that stays inside the root", func(t *testing.T) {
		db := openTestDB(t)
		link := filepath.Join(root, "inside-link.jsonl")
		if err := os.Symlink(path, link); err != nil {
			t.Fatal(err)
		}
		mustScanIn(t, db, []Root{{Tool: "claude", Dir: root}}, Session{ID: "s1", Tool: "claude", TranscriptPath: link})
		assertLinkCount(t, db, "s1", wantLinks)
	})
	t.Run("missing file inside the root", func(t *testing.T) {
		db := openTestDB(t)
		nl, ne, err := Scan(context.Background(), db, []Root{{Tool: "claude", Dir: root}},
			Session{ID: "s1", Tool: "claude", TranscriptPath: filepath.Join(root, "-home-u-proj", "gone.jsonl")})
		if err != nil || nl != 0 || ne != 0 {
			t.Fatalf("Scan(missing in root) = (%d, %d, %v), want (0, 0, nil)", nl, ne, err)
		}
		assertNothingStored(t, db)
	})
}

func mustScanIn(t *testing.T, db *sql.DB, roots []Root, s Session) {
	t.Helper()
	if _, _, err := Scan(context.Background(), db, roots, s); err != nil {
		t.Fatalf("Scan(%q): %v", s.TranscriptPath, err)
	}
}

func assertLinkCount(t *testing.T, db *sql.DB, id string, n int) {
	t.Helper()
	if got := linkURLs(t, db, id); len(got) != n {
		t.Fatalf("links = %q, want %d", got, n)
	}
}

func TestScanRefusesNonRegularTranscript(t *testing.T) {
	root := t.TempDir()
	roots := []Root{{Tool: "claude", Dir: root}}
	t.Run("directory", func(t *testing.T) {
		db := openTestDB(t)
		dir := filepath.Join(root, "adir.jsonl")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		mustRefuse(t, db, roots, Session{ID: "s1", Tool: "claude", TranscriptPath: dir}, ErrNotRegular)
	})
	t.Run("fifo does not block", func(t *testing.T) {
		db := openTestDB(t)
		fifo := filepath.Join(root, "pipe.jsonl")
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Skipf("mkfifo: %v", err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			mustRefuse(t, db, roots, Session{ID: "s1", Tool: "claude", TranscriptPath: fifo}, ErrNotRegular)
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("Scan blocked on a FIFO")
		}
	})
}

// TestScanRefusesSwapAfterResolve: the path is resolved inside the root,
// then the file or its parent dir is swapped for a symlink to outside
// before the open. The open must not follow it.
func TestScanRefusesSwapAfterResolve(t *testing.T) {
	outside := copyFixture(t, "claude.jsonl")
	t.Cleanup(func() { afterResolve = nil })

	t.Run("file swapped for a symlink", func(t *testing.T) {
		db := openTestDB(t)
		root := t.TempDir()
		path := fixtureIn(t, root, "claude.jsonl")
		afterResolve = func() {
			afterResolve = nil
			if err := os.Rename(path, path+".moved"); err != nil {
				t.Error(err)
			}
			if err := os.Symlink(outside, path); err != nil {
				t.Error(err)
			}
		}
		_, _, err := Scan(context.Background(), db, []Root{{Tool: "claude", Dir: root}}, Session{ID: "s1", Tool: "claude", TranscriptPath: path})
		if !errors.Is(err, ErrOutsideRoots) {
			t.Fatalf("Scan after swap: err = %v, want ErrOutsideRoots", err)
		}
		assertNothingStored(t, db)
	})
	t.Run("parent dir swapped for a symlink", func(t *testing.T) {
		db := openTestDB(t)
		root := t.TempDir()
		dir := filepath.Join(root, "proj")
		path := fixtureIn(t, dir, "claude.jsonl")
		afterResolve = func() {
			afterResolve = nil
			if err := os.Rename(dir, dir+".moved"); err != nil {
				t.Error(err)
			}
			if err := os.Symlink(filepath.Dir(outside), dir); err != nil {
				t.Error(err)
			}
		}
		_, _, err := Scan(context.Background(), db, []Root{{Tool: "claude", Dir: root}}, Session{ID: "s1", Tool: "claude", TranscriptPath: path})
		if !errors.Is(err, ErrOutsideRoots) {
			t.Fatalf("Scan after swap: err = %v, want ErrOutsideRoots", err)
		}
		assertNothingStored(t, db)
	})
}

// TestScanRefusesRootSwapAfterResolve: the root directory itself is
// swapped for a symlink to an outside directory holding a file of the same
// name after the path was resolved. The open must not follow it.
func TestScanRefusesRootSwapAfterResolve(t *testing.T) {
	t.Cleanup(func() { afterResolve = nil })
	db := openTestDB(t)
	parent := t.TempDir()
	root := filepath.Join(parent, "projects")
	path := fixtureIn(t, root, "claude.jsonl")
	outsideDir := filepath.Dir(copyFixture(t, "claude.jsonl"))
	afterResolve = func() {
		afterResolve = nil
		if err := os.Rename(root, root+".moved"); err != nil {
			t.Error(err)
		}
		if err := os.Symlink(outsideDir, root); err != nil {
			t.Error(err)
		}
	}
	_, _, err := Scan(context.Background(), db, []Root{{Tool: "claude", Dir: root}}, Session{ID: "s1", Tool: "claude", TranscriptPath: path})
	if !errors.Is(err, ErrOutsideRoots) {
		t.Fatalf("Scan after root swap: err = %v, want ErrOutsideRoots", err)
	}
	assertNothingStored(t, db)
}

// TestScanRefusesDirRenamedOutOfRoot: a parent directory, already opened
// by the walk, is renamed out of the root before the file is opened and
// checked. The file now lives outside the roots and must not be read.
func TestScanRefusesDirRenamedOutOfRoot(t *testing.T) {
	t.Cleanup(func() { afterWalk = nil })
	for _, which := range []string{"parent", "root"} {
		t.Run(which, func(t *testing.T) {
			db := openTestDB(t)
			root := filepath.Join(t.TempDir(), "projects")
			dir := filepath.Join(root, "proj")
			path := fixtureIn(t, dir, "claude.jsonl")
			moved := dir
			if which == "root" {
				moved = root
			}
			outside := filepath.Join(t.TempDir(), "elsewhere")
			afterWalk = func() {
				afterWalk = nil
				if err := os.Rename(moved, outside); err != nil {
					t.Error(err)
				}
			}
			_, _, err := Scan(context.Background(), db, []Root{{Tool: "claude", Dir: root}}, Session{ID: "s1", Tool: "claude", TranscriptPath: path})
			if !errors.Is(err, ErrOutsideRoots) {
				t.Fatalf("Scan after rename out of root: err = %v, want ErrOutsideRoots", err)
			}
			assertNothingStored(t, db)
		})
	}
}

// TestScanRefusesDirRenamedOutDuringRead: the transcript's directory is
// moved out of the root after it was opened and read but before the pass
// is written. Nothing read from it is stored.
func TestScanRefusesDirRenamedOutDuringRead(t *testing.T) {
	t.Cleanup(func() { beforeCommit = nil })
	db := openTestDB(t)
	root := filepath.Join(t.TempDir(), "projects")
	dir := filepath.Join(root, "proj")
	path := fixtureIn(t, dir, "claude.jsonl")
	beforeCommit = func() {
		beforeCommit = nil
		if err := os.Rename(dir, filepath.Join(t.TempDir(), "elsewhere")); err != nil {
			t.Error(err)
		}
	}
	_, _, err := Scan(context.Background(), db, []Root{{Tool: "claude", Dir: root}}, Session{ID: "s1", Tool: "claude", TranscriptPath: path})
	if !errors.Is(err, ErrOutsideRoots) {
		t.Fatalf("Scan with dir moved out during the read: err = %v, want ErrOutsideRoots", err)
	}
	assertNothingStored(t, db)
}

// recordFS wraps lstat and readlink to record every path the resolution
// touches.
func recordFS(t *testing.T) *[]string {
	t.Helper()
	var seen []string
	oldL, oldR := lstat, readlink
	lstat = func(p string) (os.FileInfo, error) { seen = append(seen, p); return oldL(p) }
	readlink = func(p string) (string, error) { seen = append(seen, p); return oldR(p) }
	t.Cleanup(func() { lstat, readlink = oldL, oldR })
	return &seen
}

// TestScanNeverProbesOutsideRoots: resolving a path whose parent is a
// symlink out of the root must not look at anything outside the root
// (filepath.EvalSymlinks would stat the target, telling an existing
// outside path from a missing one). The resolution goes one component at a
// time through lstat and readlink, and every path it touches is inside the
// root.
func TestScanNeverProbesOutsideRoots(t *testing.T) {
	outsideDir := filepath.Dir(copyFixture(t, "claude.jsonl"))
	for _, target := range []string{outsideDir, filepath.Join(outsideDir, "missing")} {
		t.Run(filepath.Base(target), func(t *testing.T) {
			db := openTestDB(t)
			root := t.TempDir()
			realRoot, err := filepath.EvalSymlinks(root)
			if err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(root, "proj")
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			seen := recordFS(t)
			mustRefuse(t, db, []Root{{Tool: "claude", Dir: root}}, Session{ID: "s1", Tool: "claude", TranscriptPath: filepath.Join(link, "claude.jsonl")}, ErrOutsideRoots)
			if len(*seen) == 0 {
				t.Fatal("resolution made no lstat/readlink call: it resolved through a path-following call")
			}
			for _, p := range *seen {
				if !lexicallyWithin(realRoot, p) {
					t.Fatalf("resolution touched %q outside the root %q", p, realRoot)
				}
			}
		})
	}
}

// TestScanUnchangedTranscriptMovedOutIsRefused: on a pass that finds
// nothing new (the early returns), a transcript moved out of the root after
// it was opened is refused too, and the cursor is not touched.
func TestScanUnchangedTranscriptMovedOutIsRefused(t *testing.T) {
	t.Cleanup(func() { afterOpen = nil })
	for _, tc := range []struct{ tool, fixture string }{{"claude", "claude.jsonl"}, {"gemini", "gemini.json"}} {
		t.Run(tc.tool, func(t *testing.T) {
			db := openTestDB(t)
			root := filepath.Join(t.TempDir(), "root")
			dir := filepath.Join(root, "proj")
			path := fixtureIn(t, dir, tc.fixture)
			roots := []Root{{Tool: tc.tool, Dir: root}}
			s := Session{ID: "s1", Tool: tc.tool, TranscriptPath: path}
			mustScanIn(t, db, roots, s)
			before := dumpTable(t, db, "obs_scan_cursor")
			now = func() time.Time { return time.Now().Add(time.Hour) }
			t.Cleanup(func() { now = time.Now })
			afterOpen = func() {
				afterOpen = nil
				if err := os.Rename(dir, filepath.Join(t.TempDir(), "elsewhere")); err != nil {
					t.Error(err)
				}
			}
			_, _, err := Scan(context.Background(), db, roots, s)
			if !errors.Is(err, ErrOutsideRoots) {
				t.Fatalf("unchanged scan after move out: err = %v, want ErrOutsideRoots", err)
			}
			if after := dumpTable(t, db, "obs_scan_cursor"); !equalStrings(before, after) {
				t.Fatalf("cursor changed by a refused scan:\n before %q\n after  %q", before, after)
			}
		})
	}
}

// TestScanResolvesSymlinksInsideRoots: relative and chained symlinks that
// stay inside the roots are followed; a loop and a relative link climbing
// out are refused.
func TestScanResolvesSymlinksInsideRoots(t *testing.T) {
	root := t.TempDir()
	roots := []Root{{Tool: "claude", Dir: root}}
	fixtureIn(t, filepath.Join(root, "real"), "claude.jsonl")
	mk := func(target, link string) string {
		t.Helper()
		p := filepath.Join(root, link)
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	mk("real", "rel-dir")
	mk("rel-dir", "chain")
	mk("loop-b", "loop-a")
	mk("loop-a", "loop-b")
	mk(filepath.Join("..", filepath.Base(root)+"-x"), "climb")

	for _, p := range []string{filepath.Join(root, "rel-dir", "claude.jsonl"), filepath.Join(root, "chain", "claude.jsonl")} {
		db := openTestDB(t)
		mustScanIn(t, db, roots, Session{ID: "s1", Tool: "claude", TranscriptPath: p})
		assertLinkCount(t, db, "s1", 3)
	}
	for _, p := range []string{filepath.Join(root, "loop-a", "claude.jsonl"), filepath.Join(root, "climb", "claude.jsonl")} {
		mustRefuse(t, openTestDB(t), roots, Session{ID: "s1", Tool: "claude", TranscriptPath: p}, ErrOutsideRoots)
	}
}

func TestTranscriptRoots(t *testing.T) {
	got := TranscriptRoots([]reader.Root{
		{Harness: reader.HarnessClaude, Dir: "/h/.claude"},
		{Harness: reader.HarnessCodex, Dir: "/h/.codex"},
		{Harness: reader.HarnessGemini, Dir: "/h/.gemini"},
		{Harness: reader.HarnessPi, Dir: "/h/.pi"},
		{Harness: reader.HarnessHermes, Dir: "/h/.hermes"},
		{Harness: reader.HarnessOpenCode, Dir: "/h/.local/share/opencode/storage"},
	})
	want := []Root{
		{Tool: "claude", Dir: "/h/.claude/projects"},
		{Tool: "codex", Dir: "/h/.codex/sessions"},
		{Tool: "codex", Dir: "/h/.codex/archived_sessions"},
		{Tool: "gemini", Dir: "/h/.gemini/tmp"},
		{Tool: "pi", Dir: "/h/.pi/agent/sessions"},
		{Tool: "pi", Dir: "/h/.pi/agent-deck"},
		{Tool: "opencode", Dir: "/h/.local/share/opencode/storage"},
	}
	if len(got) != len(want) {
		t.Fatalf("TranscriptRoots = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("TranscriptRoots[%d] = %v, want %v", i, got[i], want[i])
		}
	}
}
