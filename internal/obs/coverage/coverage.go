// Package coverage is the observability capture registry: one row per
// harness saying how agent-deck captures each signal (status, transitions,
// tokens, cost, working_on, links, errors) for it. Readers such as
// `agent-deck stats` use it to print "n/a" for a signal a harness cannot
// report, never 0 or $0.
package coverage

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

var rows []Row

// Signals lists every signal in table column order.
func Signals() []Signal { return nil }

// Rows returns a copy of the registry.
func Rows() []Row { return nil }

// Lookup returns the row registered under name.
func Lookup(name string) (Row, bool) { return Row{}, false }

// Coverage returns the row for tool; custom and unknown tools get the custom row.
func Coverage(tool string) Row { return Row{} }

// Mode returns the capture mode of signal.
func (r Row) Mode(s Signal) Mode { return "" }

// Unknown reports whether signal cannot be captured for this row.
func (r Row) Unknown(s Signal) bool { return false }

// Drift compares the registry with the harness names that exist.
func Drift(names []string) (missing, stale []string) { return nil, nil }

// SuggestRow returns the Go literal of a row to add for name.
func SuggestRow(name string) string { return "" }

// MarkdownTable renders the registry as the docs table.
func MarkdownTable() string { return "" }

// DocPath is the repo-relative reference page that carries MarkdownTable.
const DocPath = "docs/reference/obs-harness-coverage.md"

// Markers around the generated table in DocPath.
const (
	DocTableStart = "<!-- coverage-table:start -->"
	DocTableEnd   = "<!-- coverage-table:end -->"
)
