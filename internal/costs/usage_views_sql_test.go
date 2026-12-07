package costs_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/costs"
)

// TestUsageViews_NoStringBuiltSQL: every query in usage_views.go is a fixed
// string. A dimension picks a whole query from a fixed table; values only
// ever travel as placeholders (gosec G202).
func TestUsageViews_NoStringBuiltSQL(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "usage_views.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		switch sel.Sel.Name {
		case "Query", "QueryRow", "Exec", "QueryContext", "QueryRowContext", "ExecContext", "Prepare":
		default:
			return true
		}
		if bin, ok := call.Args[0].(*ast.BinaryExpr); ok && bin.Op == token.ADD {
			t.Errorf("%s: SQL built by string concatenation in %s()", fset.Position(call.Pos()), sel.Sel.Name)
		}
		return true
	})
}

// TestUsageBy_HostileValuesAreData puts SQL-looking and unicode values in
// every column a usage view groups by (project, account, model, session
// title) and checks each comes back verbatim as a key, the tables survive,
// and an unknown dimension is refused.
func TestUsageBy_HostileValuesAreData(t *testing.T) {
	hostile := []string{
		`'; DROP TABLE cost_events; --`,
		`" OR 1=1 --`,
		`x'), ('y`,
		`proj; DELETE FROM instances`,
		"ünïcødé ‮漢字 🚀",
		`%_\`,
	}
	store := testStore(t)
	db := store.DB()
	now := time.Now()
	for i, h := range hostile {
		sid := "deck-h" + string(rune('a'+i))
		if _, err := db.Exec(`INSERT INTO instances (id, title, project_path, created_at) VALUES (?, ?, ?, ?)`,
			sid, h, h, now.Unix()); err != nil {
			t.Fatal(err)
		}
		ev := costs.CostEvent{ID: "ev-" + sid, SessionID: sid, Timestamp: now, Model: h,
			InputTokens: int64(10 * (i + 1)), OutputTokens: 1, ProjectPath: h, Account: h}
		if err := store.WriteCostEvent(ev); err != nil {
			t.Fatal(err)
		}
	}
	for _, dim := range []costs.UsageDim{costs.DimProject, costs.DimAccount, costs.DimModel, costs.DimSession} {
		for _, since := range []time.Time{{}, now.Add(-time.Hour)} {
			rows, err := store.UsageBy(dim, since, nil)
			if err != nil {
				t.Fatalf("%s: %v", dim, err)
			}
			got := map[string]costs.UsageTotal{}
			for _, r := range rows {
				got[r.Key] = r
			}
			if len(rows) != len(hostile) {
				t.Fatalf("%s since=%v: %d rows, want %d: %+v", dim, since, len(rows), len(hostile), rows)
			}
			for i, h := range hostile {
				r, ok := got[h]
				if !ok {
					t.Fatalf("%s: key %q missing from %+v", dim, h, rows)
				}
				if r.InputTokens != int64(10*(i+1)) || r.Messages != 1 || r.Sessions != 1 {
					t.Errorf("%s %q: %+v", dim, h, r)
				}
			}
		}
	}
	// Future since: nothing, not everything.
	if rows, err := store.UsageBy(costs.DimProject, now.Add(time.Hour), nil); err != nil || len(rows) != 0 {
		t.Fatalf("future since: %v %+v", err, rows)
	}
	for _, bad := range []costs.UsageDim{"", "project; DROP TABLE cost_events", "ce.account", "PROJECT"} {
		if _, err := store.UsageBy(bad, time.Time{}, nil); err == nil {
			t.Errorf("dimension %q accepted", bad)
		}
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM cost_events`).Scan(&n); err != nil || n != len(hostile) {
		t.Fatalf("cost_events after hostile reads: %d %v", n, err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM instances`).Scan(&n); err != nil || n != len(hostile) {
		t.Fatalf("instances after hostile reads: %d %v", n, err)
	}
}
