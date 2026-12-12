package coverage

import (
	"fmt"
	"sort"
	"strings"
)

// Moved from internal/obs/coverage/coverage.go.
var signals = []Signal{SignalStatus, SignalTransitions, SignalTokens, SignalCost, SignalWorkingOn, SignalLinks, SignalErrors}

// Moved from internal/obs/coverage/coverage.go.
//
// Signals lists every signal in table column order.
func Signals() []Signal { return append([]Signal(nil), signals...) }

// Moved from internal/obs/coverage/coverage.go.
//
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

// Moved from internal/obs/coverage/coverage.go.
//
// SuggestRow returns the Go literal of a row to add for name: the pane-only
// default, to be raised per signal once a better capture path exists.
func SuggestRow(name string) string {
	r := paneOnly(name)
	ident := map[Mode]string{Exact: "Exact", SSE: "SSE", Transcript: "Transcript", Pane: "Pane", None: "None"}
	return fmt.Sprintf("{Harness: %q, Status: %s, Transitions: %s, Tokens: %s, Cost: %s, WorkingOn: %s, Links: %s, Errors: %s}",
		r.Harness, ident[r.Status], ident[r.Transitions], ident[r.Tokens], ident[r.Cost], ident[r.WorkingOn], ident[r.Links], ident[r.Errors])
}

// Moved from internal/obs/coverage/coverage.go.
//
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

// Moved from internal/obs/coverage/coverage.go.
//
// DocPath is the repo-relative reference page that carries MarkdownTable.
const DocPath = "docs/reference/obs-harness-coverage.md"

// Moved from internal/obs/coverage/coverage.go.
//
// Markers around the generated table in DocPath.
const (
	DocTableStart = "<!-- coverage-table:start -->"
	DocTableEnd   = "<!-- coverage-table:end -->"
)
