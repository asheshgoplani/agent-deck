package session

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Devin session discovery.
//
// Devin records every local CLI session in one SQLite database:
//
//	$XDG_DATA_HOME/devin/cli/sessions.db   (XDG_DATA_HOME set)
//	~/.local/share/devin/cli/sessions.db   (otherwise)
//
// Table `sessions` carries, among other columns:
//
//	id                 TEXT PRIMARY KEY
//	working_directory  TEXT NOT NULL
//	created_at         INTEGER   -- unix seconds
//	last_activity_at   INTEGER   -- unix seconds
//	title              TEXT
//
// The store is opened read-only (mode=ro&query_only) with a short busy
// timeout: the pane's own devin process holds the writer side and a resume
// scan must never block it, nor write into the tool's database.
//
// Readers: id capture after spawn (PostStartSync and the status pass) and
// devinResumeTarget at restart when no id is recorded. A live local
// instance binds the row its pane's devin process holds (devinOwnedSession
// in devin.go); the time-bounded newest-row scan here is the fallback when
// that cannot be checked.

// devinSessionsDBOverride redirects the store path in tests (mirrors
// museSessionsRootOverride). Production code uses the real resolution.
var devinSessionsDBOverride string

// The scan's lower bound is the launch second: created_at has whole-second
// precision, and a reloaded instance's LastStartedAt does too (DevinStartedAt,
// the in-process millisecond stamp, is unset after a reload). Comparing
// created_at against since truncated to its second keeps a row from the
// launch second and drops every earlier one; a wider tolerance let a
// conversation created shortly before the launch qualify as this run's.
// Known limit: a conversation created earlier in the same second as the
// launch is indistinguishable from this run's and still qualifies.

// DevinSessionInfo is one discovered devin session row.
type DevinSessionInfo struct {
	SessionID      string
	WorkingDir     string
	CreatedAt      time.Time
	LastActivityAt time.Time
	Title          string
}

// GetDevinSessionsDBPath returns the devin session store path, or "" when it
// cannot be resolved.
func GetDevinSessionsDBPath() string {
	if devinSessionsDBOverride != "" {
		return devinSessionsDBOverride
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" {
		if abs, err := filepath.Abs(xdg); err == nil {
			return filepath.Join(abs, "devin", "cli", "sessions.db")
		}
		return filepath.Join(xdg, "devin", "cli", "sessions.db")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local", "share", "devin", "cli", "sessions.db")
}

// normalizeDevinWorkspace absolutizes and symlink-resolves a workspace path
// for comparison: devin records the resolved working directory, while
// callers may hold the unresolved one.
func normalizeDevinWorkspace(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	return filepath.Clean(abs)
}

// ListDevinSessions reads the session store, newest created_at first.
// Returns nil on any failure (missing store, schema drift, transient busy)
// — discovery is opportunistic and callers treat nil as "no sessions".
func ListDevinSessions() []DevinSessionInfo {
	return queryDevinSessions("")
}

// queryDevinSessions lists the sessions rows matching where (an SQL
// condition on the sessions table, "" for all), newest first. Discovery
// narrows the read: the fallback to rows created since its bound, the owner
// check to the ids its pane holds.
func queryDevinSessions(where string, args ...any) []DevinSessionInfo {
	dbPath := GetDevinSessionsDBPath()
	if dbPath == "" {
		return nil
	}
	if _, err := os.Stat(dbPath); err != nil {
		return nil
	}
	db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro&_pragma=busy_timeout(2000)&_pragma=query_only(1)")
	if err != nil {
		return nil
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	// title is NULL until devin names the conversation, which is exactly
	// when post-spawn detection runs; scanning NULL into a string would fail
	// the whole listing.
	query := `SELECT id, working_directory, created_at, last_activity_at, COALESCE(title, '') FROM sessions`
	if where != "" {
		query += " WHERE " + where
	}
	rows, err := db.Query(query+" ORDER BY created_at DESC", args...)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var out []DevinSessionInfo
	for rows.Next() {
		var (
			id, dir, title            string
			createdAt, lastActivityAt int64
		)
		if err := rows.Scan(&id, &dir, &createdAt, &lastActivityAt, &title); err != nil {
			return nil
		}
		out = append(out, DevinSessionInfo{
			SessionID:      id,
			WorkingDir:     dir,
			CreatedAt:      time.Unix(createdAt, 0),
			LastActivityAt: time.Unix(lastActivityAt, 0),
			Title:          title,
		})
	}
	if err := rows.Err(); err != nil {
		return nil
	}
	return out
}

// FindLatestDevinSession returns the newest session id bound to workspace.
// since bounds the scan when non-zero (created_at must be newer than
// since minus skew); zero since scans unbound. Returns "" when nothing
// matches.
func FindLatestDevinSession(workspace string, since time.Time) string {
	return findLatestDevinSession(workspace, since, nil)
}

// findLatestDevinSession is FindLatestDevinSession skipping the ids in skip.
func findLatestDevinSession(workspace string, since time.Time, skip map[string]bool) string {
	want := normalizeDevinWorkspace(workspace)
	if want == "" {
		return ""
	}
	where, args := "", []any(nil)
	if !since.IsZero() {
		where, args = "created_at >= ?", []any{since.Truncate(time.Second).Unix()}
	}
	sessions := queryDevinSessions(where, args...)
	for _, s := range sessions {
		if s.SessionID == "" || skip[s.SessionID] {
			continue
		}
		if normalizeDevinWorkspace(s.WorkingDir) != want {
			continue
		}
		return s.SessionID
	}
	return ""
}
