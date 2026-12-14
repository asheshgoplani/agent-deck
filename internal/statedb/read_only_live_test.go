package statedb

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestOpenReadOnlyLiveSeesUncheckpointedWAL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	writer, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	writer.SetMaxOpenConns(1)
	for _, query := range []string{"PRAGMA journal_mode=WAL", "PRAGMA wal_autocheckpoint=0", "CREATE TABLE evidence (value TEXT)", "PRAGMA wal_checkpoint(TRUNCATE)", "INSERT INTO evidence VALUES ('committed in WAL')"} {
		if _, err := writer.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	immutable, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err := immutable.DB().QueryRow("SELECT COUNT(*) FROM evidence").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("fixture unexpectedly checkpointed: %d", count)
	}
	if err := immutable.Close(); err != nil {
		t.Fatal(err)
	}
	live, err := OpenReadOnlyLive(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := live.DB().QueryRow("SELECT COUNT(*) FROM evidence").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("live reader missed WAL: %d", count)
	}
	if _, err := live.DB().Exec("DELETE FROM evidence"); err == nil {
		t.Fatal("read-only connection accepted write")
	}
	if err := live.Close(); err != nil {
		t.Fatal(err)
	}
	if err := writer.QueryRow("SELECT COUNT(*) FROM evidence").Scan(&count); err != nil || count != 1 {
		t.Fatalf("reader changed rows: count=%d err=%v", count, err)
	}
}

func TestReadOnlyLiteralPaths(t *testing.T) {
	for _, name := range []string{"team?one", "team#two", "team%20three"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			// Build a rollback-journal fixture before moving it to the literal path.
			src := filepath.Join(root, "fixture.db")
			db, err := sql.Open("sqlite", src)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec("CREATE TABLE evidence AS SELECT 'intended' AS value"); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(root, name)
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "state.db")
			if err := os.Rename(src, path); err != nil {
				t.Fatal(err)
			}
			for _, open := range []func(string) (*StateDB, error){OpenReadOnly, OpenReadOnlyLive, OpenReadOnlyNoCreate} {
				reader, err := open(path)
				if err != nil {
					t.Errorf("open literal path: %v", err)
					continue
				}
				var got string
				if err := reader.DB().QueryRow("SELECT value FROM evidence").Scan(&got); err != nil || got != "intended" {
					t.Errorf("literal file read = %q, err = %v", got, err)
				}
				if err := reader.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if entries, err := os.ReadDir(root); err != nil || len(entries) != 1 || entries[0].Name() != name {
				t.Errorf("unexpected sibling after read: %v, err = %v", entries, err)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != "state.db" {
				t.Errorf("unexpected files in profile: %v, err = %v", entries, err)
			}
			// Exercise the driver itself, without the public Stat preflight.
			missing := filepath.Join(dir, "missing.db")
			if reader, err := openReadOnlyDatabase(missing, false); err == nil {
				reader.Close()
				t.Error("driver opened a missing database")
			}
			if _, err := os.Stat(missing); !os.IsNotExist(err) {
				t.Errorf("missing database was created: %v", err)
			}
		})
	}
}

func TestOpenLiteralPath(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "team?one#two%20", "state.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reader, err := OpenReadOnlyLive(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if _, err := reader.InstanceCount(); err != nil {
		t.Errorf("missing schema at literal path: %v", err)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 1 {
		t.Errorf("unexpected siblings: %v, %v", entries, err)
	}
}

// A WAL can survive an exited writer without a shared-memory index. Copy
// a quiet fixture to model that layout without touching the writer's locks.
func TestReadOnlyNoCreateWALWithoutSHM(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	writer, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := writer.DB().Exec("CREATE TABLE evidence AS SELECT 'committed' AS value"); err != nil {
		t.Fatal(err)
	}
	copyPath := filepath.Join(t.TempDir(), "state.db")
	for _, suffix := range []string{"", "-wal"} {
		data, err := os.ReadFile(path + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(copyPath+suffix, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	reader, err := OpenReadOnlyNoCreate(copyPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var value string
	if err := reader.DB().QueryRow("SELECT value FROM evidence").Scan(&value); err != nil || value != "committed" {
		t.Errorf("WAL without SHM: %q, err = %v", value, err)
	}
	if _, err := reader.DB().Exec("DELETE FROM evidence"); err == nil {
		t.Error("read-only connection accepted a write")
	}
}

func TestOpenDoubleSlash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x", "state.db")
	db, err := Open("/" + path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Size() == 0 {
		t.Errorf("missing database at %q: %v", path, err)
	}
}
