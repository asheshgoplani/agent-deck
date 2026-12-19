package statedb

import (
	"database/sql"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

// #3579 review (security): every opener must open exactly the file it was
// given. A file: URI built by concatenation let SQLite decode %XX in the
// path (so "%2e%2e%2f" became "../") and cut the path at '#' or '?' (which
// also dropped mode=rw, so the "existing-only" open could create a file).
func TestIssue3579OpenersUseTheLiteralPath(t *testing.T) {
	names := []string{
		"%2e%2e%2fvictim",
		"%2e%2e%2f%2e%2e%2fpwned.db#",
		"a%2fb",
		"team#2",
		"q?mode=rwc",
		"p%41",
		"100%",
	}
	openers := map[string]func(string) (*StateDB, error){
		"Open":                 Open,
		"OpenExisting":         OpenExisting,
		"OpenReadOnly":         OpenReadOnly,
		"OpenReadOnlyLive":     OpenReadOnlyLive,
		"OpenReadOnlyNoCreate": OpenReadOnlyNoCreate,
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			profiles := filepath.Join(base, "profiles")
			// An unrelated database the name would reach after %XX decoding.
			victim := filepath.Join(base, "victim", "state.db")
			if err := os.MkdirAll(filepath.Dir(victim), 0o700); err != nil {
				t.Fatal(err)
			}
			foreign, err := sql.Open("sqlite", victim)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := foreign.Exec("CREATE TABLE foreign_app (x)"); err != nil {
				t.Fatal(err)
			}
			_ = foreign.Close()

			dbPath := filepath.Join(profiles, name, "state.db")
			db, err := Open(dbPath)
			if err != nil {
				t.Fatalf("Open(%q): %v", dbPath, err)
			}
			if err := db.Migrate(); err != nil {
				t.Fatalf("Migrate: %v", err)
			}
			_ = db.Close()
			before := listFiles(t, base)

			for opener, open := range openers {
				db, err := open(dbPath)
				if err != nil {
					t.Errorf("%s(%q): %v", opener, name, err)
					continue
				}
				if db.ReadOnly() {
					_ = db.Close()
					continue
				}
				if err := db.Migrate(); err != nil {
					t.Errorf("%s: Migrate: %v", opener, err)
				}
				_ = db.Close()
			}

			if got := tablesOf(t, victim); len(got) != 1 || got[0] != "foreign_app" {
				t.Errorf("the database outside the profile was changed: tables %v", got)
			}
			for f := range listFiles(t, base) {
				if !before[f] && !isSidecarOf(f, dbPath) {
					t.Errorf("an opener created %s", f)
				}
			}
		})
	}
}

// The existing-only opener never creates the file, whatever its name.
func TestIssue3579OpenExistingCreatesNothingForURINames(t *testing.T) {
	for _, name := range []string{"x#", "x?mode=rwc", "%2e%2e%2fy#", "p%41"} {
		base := t.TempDir()
		dir := filepath.Join(base, "profiles", name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if db, err := OpenExisting(filepath.Join(dir, "state.db")); err == nil {
			_ = db.Close()
			t.Errorf("OpenExisting opened a missing database under %q", name)
		}
		files := listFiles(t, base)
		if len(files) != 0 {
			t.Errorf("OpenExisting under %q created %v", name, files)
		}
	}
}

func isSidecarOf(f, dbPath string) bool {
	return f == dbPath || f == dbPath+"-wal" || f == dbPath+"-shm"
}

func listFiles(t *testing.T, root string) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			out[p] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func tablesOf(t *testing.T, path string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.Query("SELECT name FROM sqlite_master WHERE type = 'table'")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}
