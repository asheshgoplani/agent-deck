package coverage

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/harness"
)

// repoRoot is the module root, three levels above this package.
const repoRoot = "../../.."

// builtinToolNames reads the Name of every entry builtinTools() returns in
// internal/session/builtins.go (the built-in tool list). It parses the source
// instead of importing internal/session so this test stays a pure,
// side-effect-free unit test; tools/docsgen reads the list the same way.
func builtinToolNames(t *testing.T) []string {
	t.Helper()
	path := filepath.Join(repoRoot, "internal", "session", "builtins.go")
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatalf("parsing %s: %v", path, err)
	}
	var names []string
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Name.Name != "builtinTools" {
			continue
		}
		ast.Inspect(fd, func(n ast.Node) bool {
			kv, ok := n.(*ast.KeyValueExpr)
			if !ok {
				return true
			}
			if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Name" {
				if lit, ok := kv.Value.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if s, err := strconv.Unquote(lit.Value); err == nil {
						names = append(names, s)
					}
				}
			}
			return true
		})
	}
	if len(names) == 0 {
		t.Fatalf("no builtinTools() entries found in %s", path)
	}
	return names
}

// knownHarnesses is every harness name agent-deck knows: the harness table
// plus the session built-in tools, deduplicated and sorted.
func knownHarnesses(t *testing.T) []string {
	t.Helper()
	set := map[string]bool{}
	for _, n := range harness.Names() {
		set[n] = true
	}
	for _, n := range builtinToolNames(t) {
		set[n] = true
	}
	out := make([]string, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// TestObservabilityCoverage is the drift gate: every harness in
// internal/harness/table.go and every built-in tool in
// internal/session/builtins.go has a coverage row, and no row names a
// harness that no longer exists.
func TestObservabilityCoverage(t *testing.T) {
	names := knownHarnesses(t)
	missing, stale := Drift(names)
	for _, n := range missing {
		t.Errorf("harness %q has no observability coverage row; add this row to rows in internal/obs/coverage/coverage.go (and regenerate docs/reference/obs-harness-coverage.md):\n\t%s,", n, SuggestRow(n))
	}
	for _, n := range stale {
		t.Errorf("coverage row %q names a harness that no longer exists in internal/harness/table.go or internal/session/builtins.go; remove it", n)
	}
	for _, n := range names {
		if _, ok := Lookup(n); !ok {
			t.Errorf("Lookup(%q) found no row", n)
		}
	}
	if _, ok := Lookup(CustomHarness); !ok {
		t.Errorf("no %q row for [tools.x] and unknown tools", CustomHarness)
	}
}

// TestDriftCatchesFakeHarness proves the gate fires: a harness added
// without a row is reported missing, and a row whose harness is gone is
// reported stale.
func TestDriftCatchesFakeHarness(t *testing.T) {
	names := knownHarnesses(t)
	missing, stale := Drift(append(append([]string{}, names...), "fakeharness"))
	if !reflect.DeepEqual(missing, []string{"fakeharness"}) {
		t.Errorf("missing = %v, want [fakeharness]", missing)
	}
	if len(stale) != 0 {
		t.Errorf("stale = %v, want none", stale)
	}

	without := make([]string, 0, len(names))
	for _, n := range names {
		if n != "claude" {
			without = append(without, n)
		}
	}
	missing, stale = Drift(without)
	if len(missing) != 0 {
		t.Errorf("missing = %v, want none", missing)
	}
	if !reflect.DeepEqual(stale, []string{"claude"}) {
		t.Errorf("stale = %v, want [claude]", stale)
	}
}

func TestSuggestRow(t *testing.T) {
	want := `{Harness: "fakeharness", Status: Pane, Transitions: Pane, Tokens: None, Cost: None, WorkingOn: Pane, Links: None, Errors: None}`
	if got := SuggestRow("fakeharness"); got != want {
		t.Errorf("SuggestRow = %s\nwant %s", got, want)
	}
}

// TestCoverageMatrix pins the rows to the observability design's harness capture
// matrix. Changing a mode is a reviewed decision, so it changes here too.
func TestCoverageMatrix(t *testing.T) {
	X, S, T, P, N := Exact, SSE, Transcript, Pane, None
	want := map[string][7]Mode{
		//            status transitions tokens cost working_on links errors
		"claude":      {X, X, T, T, X, T, T},
		"codex":       {X, X, T, T, X, T, T},
		"gemini":      {X, X, T, T, X, T, T},
		"hermes":      {X, X, T, T, X, N, N},
		"pi":          {X, X, T, T, X, T, T},
		"opencode":    {S, S, T, T, S, N, N},
		"antigravity": {X, X, N, N, X, N, N},
		"kimi":        {X, X, N, N, X, N, N},
		"cursor":      {X, X, N, N, X, N, N},
		"copilot":     {P, P, N, N, P, N, N},
		"devin":       {P, P, N, N, P, N, N},
		CustomHarness: {P, P, N, N, P, N, N},
		"shell":       {P, P, N, N, P, N, N},
	}
	for name, modes := range want {
		row, ok := Lookup(name)
		if !ok {
			t.Errorf("no row for %q", name)
			continue
		}
		for i, s := range Signals() {
			if got := row.Mode(s); got != modes[i] {
				t.Errorf("%s.%s = %q, want %q", name, s, got, modes[i])
			}
		}
	}
	if len(Signals()) != 7 {
		t.Errorf("Signals() = %v, want 7 signals", Signals())
	}
}

func TestRowsAreWellFormed(t *testing.T) {
	valid := map[Mode]bool{Exact: true, SSE: true, Transcript: true, Pane: true, None: true}
	seen := map[string]bool{}
	all := Rows()
	if len(all) == 0 {
		t.Fatal("registry is empty")
	}
	for _, r := range all {
		if r.Harness == "" || r.Harness != strings.ToLower(strings.TrimSpace(r.Harness)) {
			t.Errorf("row name %q is not a lowercase trimmed harness name", r.Harness)
		}
		if seen[r.Harness] {
			t.Errorf("duplicate row %q", r.Harness)
		}
		seen[r.Harness] = true
		for _, s := range Signals() {
			if m := r.Mode(s); !valid[m] {
				t.Errorf("%s.%s = %q, not a capture mode", r.Harness, s, m)
			}
		}
	}
	// Rows returns a copy: mutating it never changes the registry.
	all[0].Status = "mutated"
	if Rows()[0].Status == "mutated" {
		t.Error("Rows() exposes the registry slice")
	}
}

func TestCoverageFallsBackToCustom(t *testing.T) {
	custom, ok := Lookup(CustomHarness)
	if !ok {
		t.Fatalf("no %q row", CustomHarness)
	}
	for _, tool := range []string{"", "my-wrapper", "made-up-agent", "aider-fork"} {
		if got := Coverage(tool); got != custom {
			t.Errorf("Coverage(%q) = %+v, want the custom row", tool, got)
		}
	}
	claude, _ := Lookup("claude")
	for _, tool := range []string{"claude", " Claude ", "CLAUDE"} {
		if got := Coverage(tool); got != claude {
			t.Errorf("Coverage(%q) = %+v, want the claude row", tool, got)
		}
	}
}

func TestUnknown(t *testing.T) {
	cases := []struct {
		tool   string
		signal Signal
		want   bool
	}{
		{"claude", SignalTokens, false},
		{"claude", SignalCost, false},
		{"antigravity", SignalTokens, true},
		{"antigravity", SignalCost, true},
		{"antigravity", SignalStatus, false},
		{"kimi", SignalLinks, true},
		{"some-custom-tool", SignalTokens, true},
		{"some-custom-tool", SignalStatus, false},
		{"claude", Signal("no-such-signal"), true},
	}
	for _, c := range cases {
		if got := Coverage(c.tool).Unknown(c.signal); got != c.want {
			t.Errorf("Coverage(%q).Unknown(%s) = %v, want %v", c.tool, c.signal, got, c.want)
		}
	}
}

// TestDocTableMatchesRegistry keeps docs/reference/obs-harness-coverage.md
// in step with the registry: the table between the markers must equal
// MarkdownTable().
func TestDocTableMatchesRegistry(t *testing.T) {
	path := filepath.Join(repoRoot, DocPath)
	b, err := os.ReadFile(path) // #nosec G304 -- fixed repo path
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	doc := string(b)
	start := strings.Index(doc, DocTableStart)
	end := strings.Index(doc, DocTableEnd)
	if start < 0 || end < start {
		t.Fatalf("%s lacks the %s ... %s markers", DocPath, DocTableStart, DocTableEnd)
	}
	got := strings.TrimSpace(doc[start+len(DocTableStart) : end])
	want := strings.TrimSpace(MarkdownTable())
	if want == "" {
		t.Fatal("MarkdownTable() is empty")
	}
	if got != want {
		t.Errorf("%s table is out of date; replace the lines between the markers with:\n%s", DocPath, want)
	}
}

func TestMarkdownTableHasEveryRow(t *testing.T) {
	table := MarkdownTable()
	header := "| harness | " + strings.Join(func() []string {
		var s []string
		for _, sig := range Signals() {
			s = append(s, string(sig))
		}
		return s
	}(), " | ") + " |"
	if !strings.Contains(table, header) {
		t.Errorf("table lacks header %q:\n%s", header, table)
	}
	for _, r := range Rows() {
		if !strings.Contains(table, fmt.Sprintf("| `%s` |", r.Harness)) {
			t.Errorf("table lacks row %q", r.Harness)
		}
	}
}
