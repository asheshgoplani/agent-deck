package links

import (
	"database/sql"
	"fmt"
	"time"
)

// Moved from internal/obs/links/store.go.
//
// Links returns the links recorded for sessionID, oldest first.
func Links(db *sql.DB, sessionID string) ([]Link, error) {
	rows, err := db.Query(`SELECT kind, owner, repo, number, url, first_seen FROM obs_session_link
		WHERE session_id = ? ORDER BY first_seen, url`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("querying links of session %q: %w", sessionID, err)
	}
	defer rows.Close()
	var out []Link
	for rows.Next() {
		l := Link{SessionID: sessionID}
		var kind string
		var first int64
		if err := rows.Scan(&kind, &l.Owner, &l.Repo, &l.Number, &l.URL, &first); err != nil {
			return nil, fmt.Errorf("reading link row: %w", err)
		}
		l.Kind = LinkKind(kind)
		l.FirstSeen = time.Unix(first, 0).UTC()
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading links of session %q: %w", sessionID, err)
	}
	return out, nil
}

// Moved from internal/obs/links/store.go.
//
// Errors returns the error counts recorded for sessionID, most recent
// first.
func Errors(db *sql.DB, sessionID string) ([]ErrorCount, error) {
	rows, err := db.Query(`SELECT kind, count, first_at, last_at FROM obs_session_error
		WHERE session_id = ? ORDER BY last_at DESC, kind`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("querying errors of session %q: %w", sessionID, err)
	}
	defer rows.Close()
	var out []ErrorCount
	for rows.Next() {
		e := ErrorCount{SessionID: sessionID}
		var kind string
		var first, last int64
		if err := rows.Scan(&kind, &e.Count, &first, &last); err != nil {
			return nil, fmt.Errorf("reading error row: %w", err)
		}
		e.Kind = ErrorKind(kind)
		e.FirstAt = time.Unix(first, 0).UTC()
		e.LastAt = time.Unix(last, 0).UTC()
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading errors of session %q: %w", sessionID, err)
	}
	return out, nil
}
