package statedb

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

// #3579 review 3: a relative path opens the file it names, relative to the
// working directory, as on main. file://<relative> made SQLite read the
// first element as the URI authority: "rel/..." failed and "localhost/<abs>"
// opened the absolute <abs> instead of the relative file that was checked.
func TestIssue3579RelativePathsOpenTheRelativeFile(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)

	// The absolute file a "localhost/<cwd>/v/state.db" URI authority would reach.
	victim := filepath.Join(cwd, "v", "state.db")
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

	openers := map[string]func(string) (*StateDB, error){
		"OpenExisting":         OpenExisting,
		"OpenReadOnly":         OpenReadOnly,
		"OpenReadOnlyLive":     OpenReadOnlyLive,
		"OpenReadOnlyNoCreate": OpenReadOnlyNoCreate,
	}
	for _, rel := range []string{
		filepath.Join("rel", "state.db"),
		"./dot/state.db",
		filepath.Join("localhost", filepath.Dir(victim), "state.db"),
	} {
		t.Run(rel, func(t *testing.T) {
			db, err := Open(rel)
			if err != nil {
				t.Fatalf("Open(%q): %v", rel, err)
			}
			if err := db.Migrate(); err != nil {
				t.Fatalf("Migrate(%q): %v", rel, err)
			}
			_ = db.Close()
			if got := tablesOf(t, filepath.Join(cwd, rel)); len(got) < 2 {
				t.Errorf("the relative file %s was not migrated: tables %v", rel, got)
			}
			for name, open := range openers {
				db, err := open(rel)
				if err != nil {
					t.Errorf("%s(%q): %v", name, rel, err)
					continue
				}
				_ = db.Close()
			}
			if got := tablesOf(t, victim); len(got) != 1 || got[0] != "foreign_app" {
				t.Errorf("%q opened the absolute %s: tables %v", rel, victim, got)
			}
		})
	}
}
