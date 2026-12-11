// Package devinstore opens the Devin CLI's own session store,
// ~/.local/share/devin/cli/sessions.db, for reading. Session discovery
// (internal/session) and the conversation rows reader (internal/recall/query)
// share this opener so both read the store the same way: read-only, query
// only, with a short busy timeout so a scan never blocks the devin process
// that owns the writer side and never writes into the tool's database.
package devinstore

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"

	_ "modernc.org/sqlite"
)

// Open opens the store at path read-only. A store that does not exist is an
// error wrapping fs.ErrNotExist, so callers can tell "no Devin sessions on
// this machine" from a store they could not read.
func Open(path string) (*sql.DB, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("devin session store: %w", err)
	}
	// The path goes into a URI, so it is escaped: a '?' or '#' in a data
	// directory must not end the path and open another file.
	uri := url.URL{Scheme: "file", Path: path}
	db, err := sql.Open("sqlite", uri.String()+"?mode=ro&_pragma=busy_timeout(2000)&_pragma=query_only(1)")
	if err != nil {
		return nil, fmt.Errorf("opening devin session store %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	return db, nil
}
