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

// ErrOutsideRoots is returned by Scan, before anything is read or stored,
// for a transcript path that is not absolute or whose symlink-resolved path
// is not inside one of the allowed roots for the session's tool.
var ErrOutsideRoots = errors.New("links: transcript is outside the allowed transcript roots")

// ErrNotRegular is returned by Scan for a transcript path that is not a
// regular file (a directory, FIFO, socket or device).
var ErrNotRegular = errors.New("links: transcript is not a regular file")

// Root is one directory a tool keeps its transcripts under, such as
// ~/.claude/projects or ~/.codex/sessions. Scan reads a session's transcript
// only when its real path is inside a Root of the session's tool.
type Root struct {
	Tool string
	Dir  string
}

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

// parsedLink is one link as extractLinks rebuilt it.
type parsedLink struct {
	Kind   LinkKind
	Owner  string
	Repo   string
	Number int64
	URL    string
}
