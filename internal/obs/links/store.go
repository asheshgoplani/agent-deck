package links

import (
	"database/sql"
	"fmt"
	"time"
)

// SchemaDB is what EnsureSchema runs against: a *sql.DB, or a *sql.Tx so
// trace.db can run its migration steps and version bump in one
// transaction.
type SchemaDB interface {
	Exec(query string, args ...any) (sql.Result, error)
	Query(query string, args ...any) (*sql.Rows, error)
}

// schemaSQL is additive only (CREATE ... IF NOT EXISTS), so EnsureSchema is
// safe on every open and on a database an older binary shares. Kinds are
// validated in Go, not by CHECK constraints, so a new kind never needs a
// table rewrite. Times are unix seconds.
const schemaSQL = `
CREATE TABLE IF NOT EXISTS obs_session_link (
	session_id TEXT    NOT NULL,
	kind       TEXT    NOT NULL,
	owner      TEXT    NOT NULL,
	repo       TEXT    NOT NULL,
	number     INTEGER NOT NULL,
	url        TEXT    NOT NULL,
	first_seen INTEGER NOT NULL,
	PRIMARY KEY (session_id, url)
);
CREATE INDEX IF NOT EXISTS obs_session_link_first_seen ON obs_session_link(first_seen);
CREATE TABLE IF NOT EXISTS obs_session_error (
	session_id TEXT    NOT NULL,
	kind       TEXT    NOT NULL,
	count      INTEGER NOT NULL,
	first_at   INTEGER NOT NULL,
	last_at    INTEGER NOT NULL,
	PRIMARY KEY (session_id, kind)
);
CREATE INDEX IF NOT EXISTS obs_session_error_last_at ON obs_session_error(last_at);
CREATE TABLE IF NOT EXISTS obs_scan_cursor (
	session_id  TEXT    PRIMARY KEY,
	path        TEXT    NOT NULL,
	byte_offset INTEGER NOT NULL,
	dev         INTEGER NOT NULL DEFAULT 0,
	ino         INTEGER NOT NULL DEFAULT 0,
	size        INTEGER NOT NULL DEFAULT 0,
	mtime_ns    INTEGER NOT NULL DEFAULT 0,
	head_len    INTEGER NOT NULL DEFAULT 0,
	head_hash   INTEGER NOT NULL DEFAULT 0,
	scanned_at  INTEGER NOT NULL
);
`

// EnsureSchema creates the link, error and cursor tables in db if they do
// not exist. It never alters or drops anything.
func EnsureSchema(db SchemaDB) error {
	if _, err := db.Exec(schemaSQL); err != nil {
		return fmt.Errorf("creating session link tables: %w", err)
	}
	return nil
}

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

// Prune deletes error counts last seen before olderThan and links first
// seen before it whose session has not been scanned since, and returns how
// many link and error rows went. Cursors not touched by a scan since
// olderThan go too (their session is gone or idle; a later scan starts
// over and re-reads only what is still on disk). A live session's cursor
// stays, so a pruned row is not re-added by the next scan of an unchanged
// transcript; for the same reason its links stay: a scan reads only new
// data and could never add them back.
func Prune(db *sql.DB, olderThan time.Time) (int64, error) {
	cut := olderThan.Unix()
	tx, err := db.Begin()
	if err != nil {
		return 0, fmt.Errorf("starting link prune: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	var total int64
	for _, q := range []string{
		`DELETE FROM obs_session_link WHERE first_seen < ?1
			AND session_id NOT IN (SELECT session_id FROM obs_scan_cursor WHERE scanned_at >= ?1)`,
		`DELETE FROM obs_session_error WHERE last_at < ?1`,
	} {
		res, err := tx.Exec(q, cut)
		if err != nil {
			return 0, fmt.Errorf("pruning session links: %w", err)
		}
		n, _ := res.RowsAffected()
		total += n
	}
	if _, err := tx.Exec(`DELETE FROM obs_scan_cursor WHERE scanned_at < ?`, cut); err != nil {
		return 0, fmt.Errorf("pruning scan cursors: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("committing link prune: %w", err)
	}
	return total, nil
}

// cursor is one obs_scan_cursor row.
type cursor struct {
	path     string
	offset   int64
	dev, ino uint64
	size     int64
	mtimeNS  int64
	headLen  int64
	headHash uint64
}

func loadCursor(db *sql.DB, sessionID string) (cursor, bool, error) {
	var c cursor
	var dev, ino, hash int64
	err := db.QueryRow(`SELECT path, byte_offset, dev, ino, size, mtime_ns, head_len, head_hash
		FROM obs_scan_cursor WHERE session_id = ?`, sessionID).
		Scan(&c.path, &c.offset, &dev, &ino, &c.size, &c.mtimeNS, &c.headLen, &hash)
	if err == sql.ErrNoRows {
		return cursor{}, false, nil
	}
	if err != nil {
		return cursor{}, false, fmt.Errorf("reading scan cursor of session %q: %w", sessionID, err)
	}
	c.dev, c.ino, c.headHash = uint64(dev), uint64(ino), uint64(hash) //nolint:gosec // opaque identifier bits round-tripped through int64
	return c, true, nil
}

// touchCursor records that sessionID was scanned at now although its
// transcript had not changed, so Prune keeps the cursor of a live session
// whose transcript stopped growing (and does not re-add pruned rows).
func touchCursor(db *sql.DB, sessionID string, now time.Time) error {
	if _, err := db.Exec(`UPDATE obs_scan_cursor SET scanned_at = ? WHERE session_id = ?`, now.Unix(), sessionID); err != nil {
		return fmt.Errorf("updating scan cursor of session %q: %w", sessionID, err)
	}
	return nil
}

// result is what one pass found, before it is written.
type result struct {
	links  map[string]linkSeen
	errors map[ErrorKind]*errorAgg
}

type linkSeen struct {
	parsedLink
	at time.Time
}

type errorAgg struct {
	count       int64
	first, last time.Time
}

func newResult() *result {
	return &result{links: map[string]linkSeen{}, errors: map[ErrorKind]*errorAgg{}}
}

func (r *result) addLink(l parsedLink, at time.Time) {
	if old, ok := r.links[l.URL]; ok && !at.Before(old.at) {
		return
	}
	r.links[l.URL] = linkSeen{parsedLink: l, at: at}
}

func (r *result) addError(e errorEvent) {
	a := r.errors[e.kind]
	if a == nil {
		r.errors[e.kind] = &errorAgg{count: 1, first: e.at, last: e.at}
		return
	}
	a.count++
	if e.at.Before(a.first) {
		a.first = e.at
	}
	if e.at.After(a.last) {
		a.last = e.at
	}
}

// errorMode is how a pass's error counts meet the stored ones.
type errorMode int

const (
	// addErrors: an incremental JSONL pass; its counts are new events.
	addErrors errorMode = iota
	// maxErrors: a JSONL pass restarted from 0 because the cursor no longer
	// described the file (new path or inode, truncated, rewritten). The
	// file usually repeats history already counted (resume or fork copying
	// it, an atomic rewrite), so its totals raise the stored counts but are
	// never added to them.
	maxErrors
	// replaceErrors: a whole document (Gemini) reparsed from 0; its counts
	// are the totals, and a kind no longer in it is dropped.
	replaceErrors
)

// commit writes r and the new cursor in one transaction, so a crash never
// leaves rows counted without the cursor that covers them (or the reverse).
// The cursor is written first, and only if it is still prev (nil: no row):
// a Scan that raced another Scan of the same session and lost writes
// nothing and returns (0, 0, nil), so no pass is counted twice. It returns
// how many links and error events were new.
func commit(db *sql.DB, sessionID string, r *result, prev *cursor, c cursor, mode errorMode, now time.Time) (int, int, error) {
	tx, err := db.Begin()
	if err != nil {
		return 0, 0, fmt.Errorf("starting link scan write: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	won, err := swapCursor(tx, sessionID, prev, c, now)
	if err != nil {
		return 0, 0, err
	}
	if !won {
		return 0, 0, nil
	}
	newLinks := 0
	for _, l := range r.links {
		res, err := tx.Exec(`INSERT INTO obs_session_link (session_id, kind, owner, repo, number, url, first_seen)
			VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT(session_id, url) DO NOTHING`,
			sessionID, string(l.Kind), l.Owner, l.Repo, l.Number, l.URL, orNow(l.at, now).Unix())
		if err != nil {
			return 0, 0, fmt.Errorf("writing session link: %w", err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			newLinks++
		}
	}
	newErrors := 0
	for kind, a := range r.errors {
		first, last := orNow(a.first, now).Unix(), orNow(a.last, now).Unix()
		if mode == addErrors {
			newErrors += int(a.count)
			if _, err := tx.Exec(`INSERT INTO obs_session_error (session_id, kind, count, first_at, last_at)
				VALUES (?, ?, ?, ?, ?) ON CONFLICT(session_id, kind) DO UPDATE SET
				count = count + excluded.count,
				first_at = min(first_at, excluded.first_at),
				last_at = max(last_at, excluded.last_at)`,
				sessionID, string(kind), a.count, first, last); err != nil {
				return 0, 0, fmt.Errorf("writing session error count: %w", err)
			}
			continue
		}
		var prevCount int64
		err := tx.QueryRow(`SELECT count FROM obs_session_error WHERE session_id = ? AND kind = ?`, sessionID, string(kind)).Scan(&prevCount)
		if err != nil && err != sql.ErrNoRows {
			return 0, 0, fmt.Errorf("reading session error count: %w", err)
		}
		if a.count > prevCount {
			newErrors += int(a.count - prevCount)
		}
		count := a.count // replaceErrors: the document's total
		if mode == maxErrors {
			count = max(a.count, prevCount)
		}
		if _, err := tx.Exec(`INSERT INTO obs_session_error (session_id, kind, count, first_at, last_at)
			VALUES (?, ?, ?, ?, ?) ON CONFLICT(session_id, kind) DO UPDATE SET
			count = excluded.count,
			first_at = min(first_at, excluded.first_at),
			last_at = max(last_at, excluded.last_at)`,
			sessionID, string(kind), count, first, last); err != nil {
			return 0, 0, fmt.Errorf("writing session error count: %w", err)
		}
	}
	if mode == replaceErrors {
		if err := dropOtherKinds(tx, sessionID, r.errors); err != nil {
			return 0, 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, fmt.Errorf("committing link scan: %w", err)
	}
	return newLinks, newErrors, nil
}

// swapCursor writes c as sessionID's cursor if the stored one is still
// prev (nil: none stored), and reports whether it did. Taking the write
// lock first serialises racing Scans of one session.
func swapCursor(tx *sql.Tx, sessionID string, prev *cursor, c cursor, now time.Time) (bool, error) {
	dev, ino, hash := int64(c.dev), int64(c.ino), int64(c.headHash) //nolint:gosec // opaque identifier bits stored as int64 for SQLite
	var res sql.Result
	var err error
	if prev == nil {
		res, err = tx.Exec(`INSERT INTO obs_scan_cursor
			(session_id, path, byte_offset, dev, ino, size, mtime_ns, head_len, head_hash, scanned_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(session_id) DO NOTHING`,
			sessionID, c.path, c.offset, dev, ino, c.size, c.mtimeNS, c.headLen, hash, now.Unix())
	} else {
		pdev, pino, phash := int64(prev.dev), int64(prev.ino), int64(prev.headHash) //nolint:gosec // as above
		res, err = tx.Exec(`UPDATE obs_scan_cursor SET path = ?, byte_offset = ?, dev = ?, ino = ?, size = ?,
			mtime_ns = ?, head_len = ?, head_hash = ?, scanned_at = ?
			WHERE session_id = ? AND path = ? AND byte_offset = ? AND dev = ? AND ino = ? AND size = ?
			AND mtime_ns = ? AND head_len = ? AND head_hash = ?`,
			c.path, c.offset, dev, ino, c.size, c.mtimeNS, c.headLen, hash, now.Unix(),
			sessionID, prev.path, prev.offset, pdev, pino, prev.size, prev.mtimeNS, prev.headLen, phash)
	}
	if err != nil {
		return false, fmt.Errorf("writing scan cursor: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("writing scan cursor: %w", err)
	}
	return n > 0, nil
}

// dropOtherKinds deletes sessionID's error rows whose kind is not in keep.
// The queries are fixed strings: the stored kinds are read, then each
// stale one is deleted by parameter.
func dropOtherKinds(tx *sql.Tx, sessionID string, keep map[ErrorKind]*errorAgg) error {
	rows, err := tx.Query(`SELECT kind FROM obs_session_error WHERE session_id = ?`, sessionID)
	if err != nil {
		return fmt.Errorf("reading session error kinds: %w", err)
	}
	var stale []string
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			rows.Close()
			return fmt.Errorf("reading session error kinds: %w", err)
		}
		if _, ok := keep[ErrorKind(kind)]; !ok {
			stale = append(stale, kind)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("reading session error kinds: %w", err)
	}
	rows.Close()
	for _, kind := range stale {
		if _, err := tx.Exec(`DELETE FROM obs_session_error WHERE session_id = ? AND kind = ?`, sessionID, kind); err != nil {
			return fmt.Errorf("dropping stale session error counts: %w", err)
		}
	}
	return nil
}

// orNow returns t, or now when t is zero or in the future (a record with a
// bad clock must not outlive retention).
func orNow(t, now time.Time) time.Time {
	if t.IsZero() || t.After(now) {
		return now
	}
	return t
}
