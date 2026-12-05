// Package links records, per agent-deck session, the GitHub pull request,
// issue and review links a harness transcript mentions and the kinds of
// errors it hit (API errors, rate or usage limits, auth failures, tool
// errors).
//
// It reads transcripts read-only and incrementally: a byte-offset cursor per
// session means a pass reads only the bytes appended since the last one, and
// a truncated or rotated file starts over from zero. Only metadata is kept:
// a link is rebuilt from its parsed owner, repo and number (never copied from
// the transcript), and an error is an enum kind with a count and two
// timestamps, never its message.
//
// The tables live in a caller-provided *sql.DB (the per-profile trace.db);
// EnsureSchema creates them.
package links

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// LinkKind is what a GitHub link points at.
type LinkKind string

const (
	KindPR     LinkKind = "pr"
	KindIssue  LinkKind = "issue"
	KindReview LinkKind = "review"
)

// ErrorKind is the class of one error a transcript recorded.
type ErrorKind string

const (
	// ErrAPI is an API error that is not a limit or auth failure
	// (overloaded, 5xx, stream disconnects).
	ErrAPI ErrorKind = "api_error"
	// ErrRateLimit is a rate limit or plan usage limit (HTTP 429).
	ErrRateLimit ErrorKind = "rate_limit"
	// ErrAuth is an authentication or authorization failure (HTTP 401/403).
	ErrAuth ErrorKind = "auth"
	// ErrTool is a tool call that reported failure.
	ErrTool ErrorKind = "tool_error"
)

// DefaultRetention is how long rows are kept (MASTER-PLAN section 8).
const DefaultRetention = 90 * 24 * time.Hour

// ErrUnsupportedTool is returned by Scan for a tool whose transcript format
// this package does not read.
var ErrUnsupportedTool = errors.New("links: unsupported tool")

// Session identifies one agent-deck session and its transcript.
type Session struct {
	ID             string
	Tool           string
	TranscriptPath string
}

// Link is one GitHub link seen in a session's transcript.
type Link struct {
	SessionID string
	Kind      LinkKind
	Owner     string
	Repo      string
	Number    int64
	URL       string
	FirstSeen time.Time
}

// ErrorCount is how often one error kind occurred in a session.
type ErrorCount struct {
	SessionID string
	Kind      ErrorKind
	Count     int64
	FirstAt   time.Time
	LastAt    time.Time
}

var errNotImplemented = errors.New("links: not implemented")

// EnsureSchema creates the tables in db.
func EnsureSchema(db *sql.DB) error { return errNotImplemented }

// Scan reads the part of s's transcript not seen before.
func Scan(ctx context.Context, db *sql.DB, s Session) (newLinks, newErrors int, err error) {
	return 0, 0, errNotImplemented
}

// Links returns the links recorded for sessionID.
func Links(db *sql.DB, sessionID string) ([]Link, error) { return nil, errNotImplemented }

// Errors returns the error counts recorded for sessionID.
func Errors(db *sql.DB, sessionID string) ([]ErrorCount, error) { return nil, errNotImplemented }

// Prune deletes rows last seen before olderThan.
func Prune(db *sql.DB, olderThan time.Time) (int64, error) { return 0, errNotImplemented }

// extractLinks returns the canonical GitHub links in b.
func extractLinks(b []byte) []parsedLink { return nil }

type parsedLink struct {
	Kind   LinkKind
	Owner  string
	Repo   string
	Number int64
	URL    string
}
