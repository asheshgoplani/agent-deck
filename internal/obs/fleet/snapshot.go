// Package fleet is the cross-box part of the observability layer
// (MASTER-PLAN sections 6 and 7): the scrubbed per-box snapshot that
// `agent-deck stats collect` writes to <profile>/obs/snapshot.json, and the
// fleet view `agent-deck stats --fleet` builds from a directory of such
// snapshots (one per box) without any network or SSH.
//
// Privacy: a snapshot leaves the box. Its shape is a fixed allow-list of
// typed fields; every leaf field carries a `privacy:"<class>"` tag and
// TestSnapshotPrivacyClasses fails when a field is added without one or
// without updating the reviewed golden list. Only numbers and metadata are
// ever copied out of a stats.Report: never prompt text, tool input or
// output, transcript lines or paths, file contents, env values or key
// material. Descriptions and "working on" are never copied (they may hold
// text an auto-namer took from a prompt). Titles, groups and branches are
// owner_redacted: they are left empty unless the owner opts in ([observability]
// snapshot_titles = true), and even then pass the trace scrubber.
package fleet

import (
	"time"
)

// SnapshotSchemaV1 is the value of Snapshot.Schema for this layout. Fields
// may be added within v1 (readers ignore unknown fields); a rename, removal
// or change of meaning moves it to v2.
const SnapshotSchemaV1 = "agent-deck.snapshot/v1"

// Privacy classes of snapshot fields (the `privacy` struct tag).
const (
	// ClassMetadata: an enum, id, name or flag agent-deck itself sets
	// (session id, tool, status, account slot, signal kind).
	ClassMetadata = "metadata"
	// ClassNumber: a count, token number or cost.
	ClassNumber = "number"
	// ClassTime: a timestamp.
	ClassTime = "time"
	// ClassPathClass: a path reduced to "~/<last two segments>" form, so no
	// user name or full tree leaves the box.
	ClassPathClass = "path_class"
	// ClassOwnerRedacted: user-written free text (titles, groups,
	// branches). Empty unless the owner opted in; always scrubbed.
	ClassOwnerRedacted = "owner_redacted"
	// ClassContainer: a struct, pointer or slice whose own fields carry
	// the classes.
	ClassContainer = "container"
)

// Snapshot is the scrubbed record of one profile on one box.
type Snapshot struct {
	Schema  string    `json:"schema" privacy:"metadata"`
	Box     string    `json:"box" privacy:"metadata"`
	Profile string    `json:"profile" privacy:"metadata"`
	TakenAt time.Time `json:"taken_at" privacy:"time"`
	// TitlesIncluded says whether the owner_redacted fields were filled
	// ([observability] snapshot_titles).
	TitlesIncluded bool              `json:"titles_included" privacy:"metadata"`
	Collect        *CollectRun       `json:"collect,omitempty" privacy:"container"`
	Sessions       []SnapshotSession `json:"sessions" privacy:"container"`
	Totals         SnapshotTotals    `json:"totals" privacy:"container"`
	// Security is nil when the box has no stored security signals.
	Security *SnapshotSecurity `json:"security,omitempty" privacy:"container"`
}

// CollectRun is what the `stats collect` run that wrote the snapshot did.
type CollectRun struct {
	DurationMS int64 `json:"duration_ms" privacy:"number"`
	// SecurityProbed: the security probes ran and stored their result.
	SecurityProbed bool `json:"security_probed" privacy:"metadata"`
	// TranscriptsScanned counts the live sessions whose transcript was
	// scanned for links and error kinds; ScanErrors the scans that failed.
	TranscriptsScanned int `json:"transcripts_scanned" privacy:"number"`
	ScanErrors         int `json:"scan_errors" privacy:"number"`
	// Pruned counts the rows the retention prune deleted.
	Pruned int64 `json:"pruned" privacy:"number"`
	// Problems are short fixed step names that failed ("security",
	// "links", "retention"), never an error message.
	Problems []string `json:"problems,omitempty" privacy:"metadata"`
}

// SnapshotSession is one session, numbers and metadata only.
type SnapshotSession struct {
	ID          string     `json:"id" privacy:"metadata"`
	Tool        string     `json:"tool" privacy:"metadata"`
	Status      string     `json:"status" privacy:"metadata"`
	StatusSince *time.Time `json:"status_since,omitempty" privacy:"time"`
	Substate    string     `json:"substate,omitempty" privacy:"metadata"`
	Account     string     `json:"account,omitempty" privacy:"metadata"`
	// Project is the project path as "~/<a>/<b>" (see ProjectClass).
	Project      string     `json:"project" privacy:"path_class"`
	Archived     bool       `json:"archived" privacy:"metadata"`
	LastActivity *time.Time `json:"last_activity,omitempty" privacy:"time"`
	Billing      string     `json:"billing" privacy:"metadata"`
	Usage        Usage      `json:"usage" privacy:"container"`
	Limit        *Limit     `json:"limit,omitempty" privacy:"container"`
	Links        []Link     `json:"links,omitempty" privacy:"container"`
	Errors       []Error    `json:"errors,omitempty" privacy:"container"`
	// Owner-redacted: empty unless Snapshot.TitlesIncluded.
	// There is no "working on" or description field: both may hold text
	// an auto-namer took from a prompt, which the scrubber does not remove.
	Title  string `json:"title,omitempty" privacy:"owner_redacted"`
	Group  string `json:"group,omitempty" privacy:"owner_redacted"`
	Branch string `json:"branch,omitempty" privacy:"owner_redacted"`
}

// Usage is a session's token use in two windows; Known false means no
// usage events at all (shown n/a, never 0).
type Usage struct {
	Known bool    `json:"known" privacy:"metadata"`
	Today *Tokens `json:"today" privacy:"container"`
	Last7 *Tokens `json:"last_7d" privacy:"container"`
}

// Tokens sums usage events of one window.
type Tokens struct {
	Input            int64 `json:"input" privacy:"number"`
	Output           int64 `json:"output" privacy:"number"`
	CacheRead        int64 `json:"cache_read" privacy:"number"`
	CacheWrite       int64 `json:"cache_write" privacy:"number"`
	Events           int64 `json:"events" privacy:"number"`
	CostMicrodollars int64 `json:"cost_microdollars" privacy:"number"`
}

// Limit is an account's plan usage.
type Limit struct {
	FiveHourPct *float64 `json:"five_hour_pct" privacy:"number"`
	SevenDayPct *float64 `json:"seven_day_pct" privacy:"number"`
	Stale       bool     `json:"stale" privacy:"metadata"`
}

// Link is one GitHub link, kept as repo and number (no URL).
type Link struct {
	Kind   string `json:"kind" privacy:"metadata"`
	Repo   string `json:"repo" privacy:"metadata"`
	Number int64  `json:"number" privacy:"number"`
}

// Error is how often one error kind occurred.
type Error struct {
	Kind   string    `json:"kind" privacy:"metadata"`
	Count  int64     `json:"count" privacy:"number"`
	LastAt time.Time `json:"last_at" privacy:"time"`
}

// SnapshotTotals sums the box's sessions.
type SnapshotTotals struct {
	Sessions     int   `json:"sessions" privacy:"number"`
	Archived     int   `json:"archived" privacy:"number"`
	WithUsage    int   `json:"with_usage" privacy:"number"`
	WithoutUsage int   `json:"without_usage" privacy:"number"`
	Usage        Usage `json:"usage" privacy:"container"`
	// ByStatus counts sessions per status.
	ByStatus []StatusCount `json:"by_status" privacy:"container"`
}

// StatusCount is one status's session count.
type StatusCount struct {
	Status   string `json:"status" privacy:"metadata"`
	Sessions int    `json:"sessions" privacy:"number"`
}

// SnapshotSecurity is the box's stored security state: kinds, severities
// and times only (no signal key, no metadata blob).
type SnapshotSecurity struct {
	LastRunAt *time.Time `json:"last_run_at,omitempty" privacy:"time"`
	High      int        `json:"high" privacy:"number"`
	Warn      int        `json:"warn" privacy:"number"`
	Info      int        `json:"info" privacy:"number"`
	// Unsafe are the new high signals still active (stats' UNSAFE block).
	Unsafe []Signal `json:"unsafe" privacy:"container"`
}

// Signal is one security signal without its key or metadata.
type Signal struct {
	Kind      string    `json:"kind" privacy:"metadata"`
	Severity  string    `json:"severity" privacy:"metadata"`
	Change    string    `json:"change,omitempty" privacy:"metadata"`
	FirstSeen time.Time `json:"first_seen" privacy:"time"`
	LastSeen  time.Time `json:"last_seen" privacy:"time"`
}
