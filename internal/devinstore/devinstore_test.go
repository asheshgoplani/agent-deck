package devinstore

import (
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

// A data directory with URI metacharacters in its name ('?', '#', '%') still
// opens the store under it, not a file named by the path cut at the '?'.
func TestOpenEscapesPath(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data?mode=rwc#x%41")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "sessions.db")
	w, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path}).String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Exec(`CREATE TABLE sessions (id TEXT); INSERT INTO sessions VALUES ('s1')`); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()

	db, err := Open(path)
	if err != nil {
		t.Fatalf("Open(%q): %v", path, err)
	}
	defer db.Close()
	var id string
	if err := db.QueryRow(`SELECT id FROM sessions`).Scan(&id); err != nil || id != "s1" {
		t.Fatalf("reading the store under %q: id=%q err=%v", dir, id, err)
	}
}
