package links

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// dirState is every file in dir with its size and content hash, so a test
// can prove a scan wrote, created and removed nothing there.
func dirState(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		out[p] = string(rune(info.Mode().Perm())) + info.ModTime().String() + fmt.Sprintf("%x", sha256.Sum256(data))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func assertDirUnchanged(t *testing.T, before, after map[string]string) {
	t.Helper()
	for p, v := range before {
		if after[p] != v {
			t.Errorf("scan changed or removed %s", filepath.Base(p))
		}
	}
	for p := range after {
		if _, ok := before[p]; !ok {
			t.Errorf("scan created %s in the harness's directory", filepath.Base(p))
		}
	}
}

func scanIn(t *testing.T, db *sql.DB, roots []Root, s Session) (int, int) {
	t.Helper()
	nl, ne, err := Scan(context.Background(), db, roots, s)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	return nl, ne
}

var opencodeWantLinks = []string{
	"issue https://github.com/acme/site/issues/12",
	"pr https://github.com/acme/site/pull/5",
	"pr https://github.com/acme/site/pull/6",
	"review https://github.com/acme/site/pull/5#pullrequestreview-777",
}

// opencodeStorage copies testdata/opencode into a temp storage dir.
func opencodeStorage(t *testing.T) string {
	t.Helper()
	storage := filepath.Join(t.TempDir(), "opencode", "storage")
	src := filepath.Join("testdata", "opencode")
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		dst := filepath.Join(storage, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o700)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, data, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	return storage
}

func opencodeSession(storage string) Session {
	return Session{ID: "deck-o", Tool: "opencode", TranscriptPath: filepath.Join(storage, "session", "proj1", "ses_A.json")}
}

func TestScanOpenCodeTree(t *testing.T) {
	storage := opencodeStorage(t)
	roots := []Root{{Tool: "opencode", Dir: storage}}
	db := openTestDB(t)
	before := dirState(t, storage)

	nl, ne := scanIn(t, db, roots, opencodeSession(storage))
	if nl != 4 || ne != 3 {
		t.Fatalf("first scan = (%d, %d), want (4, 3)", nl, ne)
	}
	if got := linkURLs(t, db, "deck-o"); !equalStrings(got, opencodeWantLinks) {
		t.Fatalf("links = %q, want %q", got, opencodeWantLinks)
	}
	want := map[ErrorKind]int64{ErrTool: 1, ErrAuth: 1, ErrRateLimit: 1}
	if got := errorCounts(t, db, "deck-o"); len(got) != len(want) || got[ErrTool] != 1 || got[ErrAuth] != 1 || got[ErrRateLimit] != 1 {
		t.Fatalf("errors = %v, want %v", got, want)
	}
	assertDirUnchanged(t, before, dirState(t, storage))

	if nl, ne := scanIn(t, db, roots, opencodeSession(storage)); nl != 0 || ne != 0 {
		t.Fatalf("rescan of an unchanged tree = (%d, %d), want (0, 0)", nl, ne)
	}

	// A new part: the tree is reparsed, the new link is added and the error
	// totals stay totals (not doubled).
	if err := os.WriteFile(filepath.Join(storage, "part", "msg_3", "prt_2.json"),
		[]byte(`{"id":"prt_2","sessionID":"ses_A","messageID":"msg_3","type":"text","text":"also https://github.com/acme/site/pull/7"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if nl, ne := scanIn(t, db, roots, opencodeSession(storage)); nl != 1 || ne != 0 {
		t.Fatalf("scan after a new part = (%d, %d), want (1, 0)", nl, ne)
	}
	if got := errorCounts(t, db, "deck-o"); got[ErrTool] != 1 || got[ErrAuth] != 1 || got[ErrRateLimit] != 1 {
		t.Fatalf("errors after reparse = %v, want the same totals", got)
	}
	for _, l := range linkURLs(t, db, "deck-o") {
		if strings.Contains(l, "other/repo") {
			t.Fatalf("a link of another OpenCode session was attributed: %q", l)
		}
	}
	assertNoFixtureText(t, db)
}

func TestScanOpenCodeContainment(t *testing.T) {
	t.Run("session file symlinked out of the root", func(t *testing.T) {
		outside := opencodeStorage(t)
		storage := filepath.Join(t.TempDir(), "storage")
		if err := os.MkdirAll(filepath.Join(storage, "session", "proj1"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(outside, "session", "proj1", "ses_A.json"), filepath.Join(storage, "session", "proj1", "ses_A.json")); err != nil {
			t.Fatal(err)
		}
		mustRefuse(t, openTestDB(t), []Root{{Tool: "opencode", Dir: storage}}, opencodeSession(storage), ErrOutsideRoots)
	})
	t.Run("message dir symlinked out of the root", func(t *testing.T) {
		outside := opencodeStorage(t)
		storage := opencodeStorage(t)
		msgDir := filepath.Join(storage, "message", "ses_A")
		if err := os.Rename(msgDir, msgDir+".moved"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(outside, "message", "ses_A"), msgDir); err != nil {
			t.Fatal(err)
		}
		mustRefuse(t, openTestDB(t), []Root{{Tool: "opencode", Dir: storage}}, opencodeSession(storage), ErrOutsideRoots)
	})
	t.Run("part file symlinked out of the root", func(t *testing.T) {
		outside := opencodeStorage(t)
		storage := opencodeStorage(t)
		part := filepath.Join(storage, "part", "msg_1", "prt_1.json")
		if err := os.Rename(part, part+".moved"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(outside, "part", "msg_9", "prt_1.json"), part); err != nil {
			t.Fatal(err)
		}
		mustRefuse(t, openTestDB(t), []Root{{Tool: "opencode", Dir: storage}}, opencodeSession(storage), ErrOutsideRoots)
	})
	t.Run("not a session file", func(t *testing.T) {
		storage := opencodeStorage(t)
		s := opencodeSession(storage)
		s.TranscriptPath = filepath.Join(storage, "part", "msg_1", "prt_1.json")
		mustRefuse(t, openTestDB(t), []Root{{Tool: "opencode", Dir: storage}}, s, ErrOutsideRoots)
	})
}

// assertNoFixtureText: no column of any table holds fixture prompt, tool or
// error text.
func assertNoFixtureText(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, table := range []string{"obs_session_link", "obs_session_error", "obs_scan_cursor"} {
		for _, row := range dumpTable(t, db, table) {
			for _, f := range []string{fixtureSecret, "no such file", "slow down", "key rejected", "please fix"} {
				if strings.Contains(row, f) {
					t.Errorf("table %s row %q holds transcript text %q", table, row, f)
				}
			}
		}
	}
}

// Errors from an OpenCode scan never carry the session's path.
func TestOpenCodeScanErrorsCarryNoPath(t *testing.T) {
	storage := opencodeStorage(t)
	if err := os.WriteFile(filepath.Join(storage, "session", "proj1", "ses_A.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err := Scan(context.Background(), openTestDB(t), []Root{{Tool: "opencode", Dir: storage}}, opencodeSession(storage))
	if err == nil {
		t.Fatal("Scan of a corrupt OpenCode session succeeded")
	}
	if strings.Contains(err.Error(), storage) {
		t.Fatalf("error carries a path: %v", err)
	}
	if errors.Is(err, ErrOutsideRoots) {
		t.Fatalf("a corrupt session file is not a containment refusal: %v", err)
	}
}

func TestHarnessesSupported(t *testing.T) {
	var got []string
	for _, tool := range []string{"hermes", "opencode", "gemini", "pi"} {
		if Supported(tool) {
			got = append(got, tool)
		}
	}
	sort.Strings(got)
	if !equalStrings(got, []string{"gemini", "opencode", "pi"}) {
		t.Fatalf("Supported = %v, want gemini, opencode and pi (not hermes)", got)
	}
}

// A session tree above the per-pass byte cap is refused, not read.
func TestScanOpenCodeTreeByteCap(t *testing.T) {
	old := opencodeMaxTreeBytes
	opencodeMaxTreeBytes = 1024
	t.Cleanup(func() { opencodeMaxTreeBytes = old })
	storage := opencodeStorage(t)
	if err := os.WriteFile(filepath.Join(storage, "part", "msg_1", "prt_9.json"), bytes.Repeat([]byte(" "), 2048), 0o600); err != nil {
		t.Fatal(err)
	}
	db := openTestDB(t)
	if _, _, err := Scan(context.Background(), db, []Root{{Tool: "opencode", Dir: storage}}, opencodeSession(storage)); err == nil {
		t.Fatal("Scan of a tree above the byte cap succeeded")
	}
	assertNothingStored(t, db)
}

// The OpenCode byte cap counts only files the scan would read: a file
// above the per-file limit (skipped) does not make the session too large.
func TestScanOpenCodeCapCountsReadFilesOnly(t *testing.T) {
	old := opencodeMaxTreeBytes
	opencodeMaxTreeBytes = 1 << 20
	t.Cleanup(func() { opencodeMaxTreeBytes = old })
	storage := opencodeStorage(t)
	big := filepath.Join(storage, "message", "ses_A", "msg_big.json")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxLineBytes + 1); err != nil { // sparse: nothing in memory
		t.Fatal(err)
	}
	f.Close()
	nl, _, err := Scan(context.Background(), openTestDB(t), []Root{{Tool: "opencode", Dir: storage}}, opencodeSession(storage))
	if err != nil || nl != 4 {
		t.Fatalf("Scan = (%d, %v), want (4, nil): a skipped file counted against the cap", nl, err)
	}
}

// A session tree with more entries than one pass lists is refused, and
// the listing stops at the cap.
func TestScanOpenCodeFileCountCap(t *testing.T) {
	old := opencodeMaxTreeFiles
	opencodeMaxTreeFiles = 2
	t.Cleanup(func() { opencodeMaxTreeFiles = old })
	storage := opencodeStorage(t)
	db := openTestDB(t)
	if _, _, err := Scan(context.Background(), db, []Root{{Tool: "opencode", Dir: storage}}, opencodeSession(storage)); !errors.Is(err, errOpenCodeTooMany) {
		t.Fatalf("Scan of a tree above the file cap: err=%v, want errOpenCodeTooMany", err)
	}
	assertNothingStored(t, db)
}
