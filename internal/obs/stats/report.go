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

import (
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/coverage"
)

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
	// Security is the stored host security signals of the profile's
	// trace.db; nil when it has none (no trace.db, or one from before
	// schema v2).
	Security *Security `json:"security,omitempty"`
	// Harnesses is the capture coverage of every harness (what each one
	// can report) and how many of the report's sessions use it.
	Harnesses []HarnessCoverage `json:"harnesses,omitempty"`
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
	// TraceDB: the profile's trace.db exists and was read.
	TraceDB bool `json:"trace_db"`
	// SecuritySignals: trace.db has the security signal table.
	SecuritySignals bool `json:"security_signals"`
	// SessionLinks: trace.db has the session link and error tables.
	SessionLinks bool `json:"session_links"`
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
	// Links are the GitHub pull request, issue and review links seen in
	// the session's transcript (rebuilt from owner, repo and number).
	Links []Link `json:"links,omitempty"`
	// Errors are the error kinds the session's transcript recorded, with
	// counts. Kinds only, never the message.
	Errors []ErrorCount `json:"errors,omitempty"`
	// projectRaw is the stored project path before cleaning, for in-process
	// consumers that reduce it further (the fleet snapshot's path class).
	// Unexported: never in JSON or any rendered view.
	projectRaw string
}

// Link is one GitHub link of a session.
type Link struct {
	Kind      string    `json:"kind"`
	Owner     string    `json:"owner"`
	Repo      string    `json:"repo"`
	Number    int64     `json:"number"`
	URL       string    `json:"url"`
	FirstSeen time.Time `json:"first_seen"`
}

// ErrorCount is how often one error kind occurred in a session.
type ErrorCount struct {
	Kind    string    `json:"kind"`
	Count   int64     `json:"count"`
	FirstAt time.Time `json:"first_at"`
	LastAt  time.Time `json:"last_at"`
}

// Security is the host security block: metadata only (kinds, keys such as
// a key fingerprint or "tcp4/any/22", severities, times), never content.
type Security struct {
	// Live is true when this report's run probed the host (`stats
	// security`); false when it only read the stored signals.
	Live bool `json:"live"`
	// LastRunAt is when the probes last ran; nil when they never did.
	LastRunAt *time.Time `json:"last_run_at,omitempty"`
	// BaselineAt is when the first probe run was: what it found is the
	// host as it was, never unsafe. Nil when unknown.
	BaselineAt *time.Time `json:"baseline_at,omitempty"`
	// Runs counts the probe runs stored so far (1: only the baseline).
	Runs int64 `json:"runs"`
	// Counts are the signals the latest run saw, per severity.
	Counts SecurityCounts `json:"counts"`
	// Unsafe are the high signals first seen after the baseline run and
	// within the alert window that are still present (logins, which are
	// one point in time, count for the whole window).
	Unsafe []SecuritySignal `json:"unsafe"`
	// New are the changes this run found (new, raised, widened,
	// reappeared ...); only when Live.
	New []SecuritySignal `json:"new,omitempty"`
	// Signals are what the latest run saw, highest severity first.
	Signals []SecuritySignal `json:"signals"`
	// Probes say which probes ran; only when Live.
	Probes []SecurityProbe `json:"probes,omitempty"`
	// FailedLogins is the failed-login count of a live run; nil when not
	// live or not readable.
	FailedLogins *int `json:"failed_logins,omitempty"`
}

// SecurityCounts counts signals per severity.
type SecurityCounts struct {
	High int `json:"high"`
	Warn int `json:"warn"`
	Info int `json:"info"`
}

// SecuritySignal is one stored signal, without its metadata blob.
type SecuritySignal struct {
	Kind      string    `json:"kind"`
	Key       string    `json:"key"`
	Severity  string    `json:"severity"`
	Change    string    `json:"change,omitempty"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
}

// SecurityProbe is the outcome of one probe of a live run.
type SecurityProbe struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// HarnessCoverage is one harness's capture mode per signal (from
// internal/obs/coverage) and how many sessions of the report use it.
type HarnessCoverage struct {
	coverage.Row
	Sessions int `json:"sessions"`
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
	// UnpricedTokens are the window's tokens (all four kinds) of models
	// with no known price: not in CostMicrodollars, never counted as $0.
	// Always 0 when the record was built without a pricer.
	UnpricedTokens int64 `json:"unpriced_tokens"`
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

// RawProjectPath returns the session's stored project path before the
// scrubber ran (which may redact a long path run as a whole). Only for
// in-process reduction to a path class; never print it.
func (s Session) RawProjectPath() string { return s.projectRaw }
