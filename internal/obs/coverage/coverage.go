// Package coverage is the observability capture registry: one row per
// harness saying how agent-deck captures each signal (status, transitions,
// tokens, cost, working_on, links, errors) for it. Readers such as
// `agent-deck stats` use it to print "n/a" for a signal a harness cannot
// report, never 0 or $0.
package coverage

import (
	"fmt"
	"sort"
	"strings"
)

// Mode is how a signal is captured for a harness.
type Mode string

// Capture modes, best first.
const (
	Exact      Mode = "exact"
	SSE        Mode = "sse"
	Transcript Mode = "transcript"
	Pane       Mode = "pane"
	None       Mode = "none"
)

// Signal names one observed signal.
type Signal string

// Signals the registry tracks.
const (
	SignalStatus      Signal = "status"
	SignalTransitions Signal = "transitions"
	SignalTokens      Signal = "tokens"
	SignalCost        Signal = "cost"
	SignalWorkingOn   Signal = "working_on"
	SignalLinks       Signal = "links"
	SignalErrors      Signal = "errors"
)

// CustomHarness is the row for user-defined [tools.x] tools and any tool
// name the registry does not list.
const CustomHarness = "custom"

// Row is one harness's capture mode per signal.
type Row struct {
	Harness     string `json:"harness"`
	Status      Mode   `json:"status"`
	Transitions Mode   `json:"transitions"`
	Tokens      Mode   `json:"tokens"`
	Cost        Mode   `json:"cost"`
	WorkingOn   Mode   `json:"working_on"`
	Links       Mode   `json:"links"`
	Errors      Mode   `json:"errors"`
}

// paneOnly is the row shape of a harness agent-deck only watches through its
// tmux pane: status from the pane; no tokens, cost, links or error kinds
// (the pane shows an error status at most, never a kind or count).
func paneOnly(name string) Row {
	return Row{Harness: name, Status: Pane, Transitions: Pane, Tokens: None, Cost: None, WorkingOn: Pane, Links: None, Errors: None}
}

// rows is the registry: the agent harnesses (claude first), then the other
// built-in tools, then the custom row. TestObservabilityCoverage fails when a
// harness in internal/harness/table.go or a built-in tool in
// internal/session/builtins.go has no row here.
//
// working_on is always built from agent-deck metadata (title, description,
// branch, last activity, never prompt text); its mode names the source of the
// live part (status, substate and, with hooks, the current tool name), so it
// follows the status mode.
var rows = []Row{
	// Hooks for status; transcript usage via internal/recall/reader and the
	// costs watcher; error kinds from the transcript scan (internal/obs/links),
	// since no hook agent-deck installs carries an error kind.
	{Harness: "claude", Status: Exact, Transitions: Exact, Tokens: Transcript, Cost: Transcript, WorkingOn: Exact, Links: Transcript, Errors: Transcript},
	// Hooks + notify for status (notify sends turn completion only);
	// transcript token_count and error kinds.
	{Harness: "codex", Status: Exact, Transitions: Exact, Tokens: Transcript, Cost: Transcript, WorkingOn: Exact, Links: Transcript, Errors: Transcript},
	// Hooks for status; error kinds from the transcript scan (internal/obs/links).
	{Harness: "gemini", Status: Exact, Transitions: Exact, Tokens: Transcript, Cost: Transcript, WorkingOn: Exact, Links: Transcript, Errors: Transcript},
	// Cost depends on the provider: priced when the model is in the price
	// table, otherwise the session shows tokens only and cost n/a. Hermes keeps
	// its messages in its own SQLite store, which the link scanner does not
	// read yet: links and error kinds n/a.
	{Harness: "hermes", Status: Exact, Transitions: Exact, Tokens: Transcript, Cost: Transcript, WorkingOn: Exact, Links: None, Errors: None},
	{Harness: "pi", Status: Exact, Transitions: Exact, Tokens: Transcript, Cost: Transcript, WorkingOn: Exact, Links: Transcript, Errors: Transcript},
	// Status from the OpenCode server's SSE stream. The stream handler reads
	// status only, and OpenCode's per-session JSON tree is not scanned for
	// links yet: links and error kinds n/a.
	{Harness: "opencode", Status: SSE, Transitions: SSE, Tokens: Transcript, Cost: Transcript, WorkingOn: SSE, Links: None, Errors: None},
	// Hooks for status through agent-deck hook-handler (#3416). No usage
	// reader: the CLI keeps usage only in undocumented protobuf blobs of its
	// per-conversation SQLite files, so tokens and cost are n/a.
	{Harness: "antigravity", Status: Exact, Transitions: Exact, Tokens: None, Cost: None, WorkingOn: Exact, Links: None, Errors: None},
	// Hooks for status (hookStatusToolNames). Tokens from the usage.record
	// entries of the bound Kimi Code session's agent journals
	// ($KIMI_CODE_HOME/sessions/<workspace>/<session>/agents/*/wire.jsonl,
	// costs.SyncKimiCode), each with the model alias that ran; cost is priced
	// when that model is in the price table, otherwise tokens with cost n/a.
	{Harness: "kimi", Status: Exact, Transitions: Exact, Tokens: Transcript, Cost: Transcript, WorkingOn: Exact, Links: None, Errors: None},
	// Cursor emits hook events agent-deck consumes for status
	// (hookStatusToolNames in internal/session/hook_status_tools.go). No usage
	// reader: Cursor reports token usage only in the result event of headless
	// `--print` runs; its hook payloads and agent transcripts carry none.
	{Harness: "cursor", Status: Exact, Transitions: Exact, Tokens: None, Cost: None, WorkingOn: Exact, Links: None, Errors: None},
	paneOnly("copilot"),
	// Status from the pane (no hooks); Devin keeps its conversation in its own
	// SQLite store, which no usage reader or link scanner reads yet.
	paneOnly("devin"),
	// Other built-in tools, watched through the pane only.
	paneOnly("omp"),
	paneOnly("crush"),
	paneOnly("muse"),
	paneOnly("deepseek"),
	paneOnly("aider"),
	paneOnly("shell"),
	// User-defined [tools.x] tools and any name not listed above.
	paneOnly(CustomHarness),
}

var byName = func() map[string]Row {
	m := make(map[string]Row, len(rows))
	for _, r := range rows {
		m[r.Harness] = r
	}
	return m
}()

var signals = []Signal{SignalStatus, SignalTransitions, SignalTokens, SignalCost, SignalWorkingOn, SignalLinks, SignalErrors}

// Signals lists every signal in table column order.
func Signals() []Signal { return append([]Signal(nil), signals...) }

// Rows returns a copy of the registry.
func Rows() []Row { return append([]Row(nil), rows...) }

// Lookup returns the row registered under name (exact, lowercase).
func Lookup(name string) (Row, bool) {
	r, ok := byName[name]
	return r, ok
}

// Coverage returns the row for tool (case and surrounding space ignored).
// User-defined tools and unknown names get the custom row. A wrapper tool
// with compatible_with = "claude" should be looked up by that built-in name.
func Coverage(tool string) Row {
	if r, ok := byName[strings.ToLower(strings.TrimSpace(tool))]; ok {
		return r
	}
	return byName[CustomHarness]
}

// Mode returns the capture mode of signal, or None for an unknown signal.
func (r Row) Mode(s Signal) Mode {
	var m Mode
	switch s {
	case SignalStatus:
		m = r.Status
	case SignalTransitions:
		m = r.Transitions
	case SignalTokens:
		m = r.Tokens
	case SignalCost:
		m = r.Cost
	case SignalWorkingOn:
		m = r.WorkingOn
	case SignalLinks:
		m = r.Links
	case SignalErrors:
		m = r.Errors
	}
	if m == "" {
		return None
	}
	return m
}

// Unknown reports whether signal cannot be captured for this row. Callers
// print "n/a" for it, never 0 or $0.
func (r Row) Unknown(s Signal) bool { return r.Mode(s) == None }

// Drift compares the registry with the harness names that exist. missing
// lists names with no row; stale lists rows (other than the custom row)
// whose harness is not in names. Both are sorted.
func Drift(names []string) (missing, stale []string) {
	exists := make(map[string]bool, len(names))
	for _, n := range names {
		exists[n] = true
		if _, ok := byName[n]; !ok && n != CustomHarness {
			missing = append(missing, n)
		}
	}
	for _, r := range rows {
		if r.Harness != CustomHarness && !exists[r.Harness] {
			stale = append(stale, r.Harness)
		}
	}
	sort.Strings(missing)
	sort.Strings(stale)
	return missing, stale
}

// SuggestRow returns the Go literal of a row to add for name: the pane-only
// default, to be raised per signal once a better capture path exists.
func SuggestRow(name string) string {
	r := paneOnly(name)
	ident := map[Mode]string{Exact: "Exact", SSE: "SSE", Transcript: "Transcript", Pane: "Pane", None: "None"}
	return fmt.Sprintf("{Harness: %q, Status: %s, Transitions: %s, Tokens: %s, Cost: %s, WorkingOn: %s, Links: %s, Errors: %s}",
		r.Harness, ident[r.Status], ident[r.Transitions], ident[r.Tokens], ident[r.Cost], ident[r.WorkingOn], ident[r.Links], ident[r.Errors])
}

// MarkdownTable renders the registry as the docs table in DocPath.
func MarkdownTable() string {
	var b strings.Builder
	b.WriteString("| harness |")
	sep := "|---|"
	for _, s := range signals {
		b.WriteString(" " + string(s) + " |")
		sep += "---|"
	}
	b.WriteString("\n" + sep + "\n")
	for _, r := range rows {
		b.WriteString("| `" + r.Harness + "` |")
		for _, s := range signals {
			b.WriteString(" " + string(r.Mode(s)) + " |")
		}
		b.WriteString("\n")
	}
	return b.String()
}

// DocPath is the repo-relative reference page that carries MarkdownTable.
const DocPath = "docs/reference/obs-harness-coverage.md"

// Markers around the generated table in DocPath.
const (
	DocTableStart = "<!-- coverage-table:start -->"
	DocTableEnd   = "<!-- coverage-table:end -->"
)
