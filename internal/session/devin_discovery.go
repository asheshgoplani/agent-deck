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
// Two readers use it. startDevinDetection scans after spawn (bounded by the
// instance's recorded start) to capture the id this run created, and
// devinResumeTarget scans at restart when no id is recorded — the same
// self-healing shape as the muse/deepseek restart paths: a pruned session
// yields the current newest, or "" for a fresh boot.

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
	rows, err := db.Query(`SELECT id, working_directory, created_at, last_activity_at, COALESCE(title, '') FROM sessions ORDER BY created_at DESC`)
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
	var bound time.Time
	if !since.IsZero() {
		bound = since.Truncate(time.Second)
	}
	for _, s := range ListDevinSessions() {
		if s.SessionID == "" || skip[s.SessionID] {
			continue
		}
		if normalizeDevinWorkspace(s.WorkingDir) != want {
			continue
		}
		if !bound.IsZero() && s.CreatedAt.Before(bound) {
			continue
		}
		return s.SessionID
	}
	return ""
}
