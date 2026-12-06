// Package stats builds the per-session observability record behind
// `agent-deck stats`: what every session of one profile is doing, what it
// used and cost, and how long it has been in its state, from local data only.
//
// Sources, all read-only: the profile's state.db (instances, status_changes,
// session_substates, cost_events and, when a newer binary has created it,
// status_history) and the quota cache (through Options.Quota). No network,
// no tmux, no transcript reads on this path.
//
// Privacy: the record carries numbers and metadata only. "Working on" is
// built from the session title, its auto-name description, status/substate
// and branch, never from prompt text, tool input/output or transcript lines.
// Every string read from state.db (ids, titles, descriptions, tool, group,
// account, project path, status, substate, branch, history statuses)
// passes the trace scrubber.
//
// Unknown is not zero: a session with no usage events has a nil usage
// window, rendered "n/a" (never "0" or "$0").
package stats

import "time"

// SchemaV1 is the value of Report.Schema for this layout. Fields may be
// added within v1 (consumers must ignore unknown fields); a rename, removal
// or change of meaning moves the schema to v2.
const SchemaV1 = "agent-deck.stats/v1"

// Billing values for Session.Billing.
const (
	// BillingSubscription: the session's account reports plan limits through
	// the quota cache, so it is on a subscription; the cost figure is an
	// estimate of what the same tokens would cost at API prices.
	BillingSubscription = "subscription"
	// BillingEstimate: usage events exist and no subscription evidence, so
	// the cost figure is the priced estimate.
	BillingEstimate = "estimate"
	// BillingUnknown: no usage events for this session at all.
	BillingUnknown = "unknown"
)

// Report is the whole `agent-deck stats` record of one profile on one box.
// Every field is an explicit, typed field (no map[string]any) so the shape
// is reviewable and a later privacy test can classify each one.
//
// Extension: later slices add their own top-level blocks (security,
// harnesses, errors) as new pointer fields with `omitempty`, filled by their
// Section's Collect.
type Report struct {
	Schema      string          `json:"schema"`
	Box         string          `json:"box"`
	Profile     string          `json:"profile"`
	GeneratedAt time.Time       `json:"generated_at"`
	Filter      Filter          `json:"filter"`
	Sources     Sources         `json:"sources"`
	Sessions    []Session       `json:"sessions"`
	Totals      Totals          `json:"totals"`
	Costs       CostBreakdown   `json:"costs"`
	Status      StatusBreakdown `json:"status"`
}

// Filter selects the sessions of a report. Empty lists match everything.
type Filter struct {
	Tools    []string `json:"tools,omitempty"`
	Groups   []string `json:"groups,omitempty"`
	Accounts []string `json:"accounts,omitempty"`
	Statuses []string `json:"statuses,omitempty"`
	// IncludeArchived keeps archived sessions (excluded by default).
	IncludeArchived bool `json:"include_archived"`
	// Since keeps sessions whose last activity is within this duration of
	// the report time; zero keeps all. Echoed as SinceSeconds.
	Since        time.Duration `json:"-"`
	SinceSeconds int64         `json:"since_seconds,omitempty"`
}

// Sources says which local inputs were present, so a reader can tell "no
// data" from "no source" (an older state.db has no status_history).
type Sources struct {
	StateDB       bool `json:"state_db"`
	StatusChanges bool `json:"status_changes"`
	Substates     bool `json:"substates"`
	StatusHistory bool `json:"status_history"`
	CostEvents    bool `json:"cost_events"`
	Quota         bool `json:"quota"`
}

// Session is the per-session record (MASTER-PLAN section 4, local part).
type Session struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Tool        string `json:"tool"`
	Group       string `json:"group"`
	Account     string `json:"account,omitempty"`
	ProjectPath string `json:"project_path"`
	Status      string `json:"status"`
	// StatusSince is when the status last changed (status_changes), nil
	// when the row predates that table.
	StatusSince *time.Time `json:"status_since,omitempty"`
	Substate    string     `json:"substate,omitempty"`
	// Description is the auto-name task description agent-deck captured.
	Description string `json:"description,omitempty"`
	// WorkingOn is a one-line summary from metadata only: description (or
	// title), substate and branch. Never prompt text.
	WorkingOn    string     `json:"working_on"`
	Branch       string     `json:"branch,omitempty"`
	Archived     bool       `json:"archived"`
	LastActivity *time.Time `json:"last_activity,omitempty"`
	Usage        Usage      `json:"usage"`
	Billing      string     `json:"billing"`
	Limit        *Limit     `json:"limit,omitempty"`
	// History is nil when the state.db has no status_history table.
	History *History `json:"history,omitempty"`
}

// Usage is token use and its priced estimate in two windows. Known is false
// when the session has no usage events at all; then both windows are nil
// and render "n/a". A known session with no events in a window has a
// non-nil, all-zero window: a real zero.
type Usage struct {
	Known bool         `json:"known"`
	Today *TokenWindow `json:"today"`
	Last7 *TokenWindow `json:"last_7d"`
}

// TokenWindow sums the usage events of one window.
type TokenWindow struct {
	Input            int64 `json:"input"`
	Output           int64 `json:"output"`
	CacheRead        int64 `json:"cache_read"`
	CacheWrite       int64 `json:"cache_write"`
	Events           int64 `json:"events"`
	CostMicrodollars int64 `json:"cost_microdollars"`
}

// Limit is an account's plan usage from the local quota cache.
type Limit struct {
	FiveHourPct *float64   `json:"five_hour_pct"`
	SevenDayPct *float64   `json:"seven_day_pct"`
	Stale       bool       `json:"stale"`
	UpdatedAt   *time.Time `json:"updated_at,omitempty"`
}

// History is a session's status history for the report's day.
type History struct {
	// Transitions are the most recent status changes today, oldest first.
	Transitions []Transition `json:"transitions"`
	// TimeToday is the time spent in each status since local midnight,
	// largest first.
	TimeToday []Dwell `json:"time_today"`
}

// Transition is one status change.
type Transition struct {
	Status string    `json:"status"`
	At     time.Time `json:"at"`
}

// Dwell is time spent in one status.
type Dwell struct {
	Status  string `json:"status"`
	Seconds int64  `json:"seconds"`
}

// Totals sums the selected sessions.
type Totals struct {
	Sessions     int   `json:"sessions"`
	Archived     int   `json:"archived"`
	WithUsage    int   `json:"with_usage"`
	WithoutUsage int   `json:"without_usage"`
	Usage        Usage `json:"usage"`
}

// CostBreakdown groups usage by project path, account and tool.
type CostBreakdown struct {
	ByProject []CostGroup `json:"by_project"`
	ByAccount []CostGroup `json:"by_account"`
	ByTool    []CostGroup `json:"by_tool"`
}

// CostGroup is the usage of the sessions sharing one key.
type CostGroup struct {
	Key          string `json:"key"`
	Sessions     int    `json:"sessions"`
	WithUsage    int    `json:"with_usage"`
	Subscription bool   `json:"subscription"`
	Usage        Usage  `json:"usage"`
}

// StatusBreakdown counts sessions per status and, when status history
// exists, the time all selected sessions spent in each status today.
type StatusBreakdown struct {
	HistoryAvailable bool          `json:"history_available"`
	Counts           []StatusCount `json:"counts"`
}

// StatusCount is one status's session count and time today.
type StatusCount struct {
	Status   string `json:"status"`
	Sessions int    `json:"sessions"`
	// SecondsToday is nil without status history.
	SecondsToday *int64 `json:"seconds_today"`
}
