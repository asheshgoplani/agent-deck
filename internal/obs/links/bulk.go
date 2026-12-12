package links

import (
	"database/sql"
	"fmt"
	"time"
)

// AllLinks returns every stored link keyed by session id, each session's
// links oldest first: one query, for readers that show many sessions
// (`agent-deck stats` on 1,000 sessions) instead of one query per session.
func AllLinks(db *sql.DB) (map[string][]Link, error) {
	rows, err := db.Query(`SELECT session_id, kind, owner, repo, number, url, first_seen FROM obs_session_link
		ORDER BY session_id, first_seen, url`)
	if err != nil {
		return nil, fmt.Errorf("querying session links: %w", err)
	}
	defer rows.Close()
	out := map[string][]Link{}
	for rows.Next() {
		var l Link
		var kind string
		var first int64
		if err := rows.Scan(&l.SessionID, &kind, &l.Owner, &l.Repo, &l.Number, &l.URL, &first); err != nil {
			return nil, fmt.Errorf("reading link row: %w", err)
		}
		l.Kind = LinkKind(kind)
		l.FirstSeen = time.Unix(first, 0).UTC()
		out[l.SessionID] = append(out[l.SessionID], l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading session links: %w", err)
	}
	return out, nil
}

// AllErrors returns every stored error count keyed by session id, each
// session's most recent first, in one query.
func AllErrors(db *sql.DB) (map[string][]ErrorCount, error) {
	rows, err := db.Query(`SELECT session_id, kind, count, first_at, last_at FROM obs_session_error
		ORDER BY session_id, last_at DESC, kind`)
	if err != nil {
		return nil, fmt.Errorf("querying session errors: %w", err)
	}
	defer rows.Close()
	out := map[string][]ErrorCount{}
	for rows.Next() {
		var e ErrorCount
		var kind string
		var first, last int64
		if err := rows.Scan(&e.SessionID, &kind, &e.Count, &first, &last); err != nil {
			return nil, fmt.Errorf("reading error row: %w", err)
		}
		e.Kind = ErrorKind(kind)
		e.FirstAt = time.Unix(first, 0).UTC()
		e.LastAt = time.Unix(last, 0).UTC()
		out[e.SessionID] = append(out[e.SessionID], e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading session errors: %w", err)
	}
	return out, nil
}
