package ui

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/asheshgoplani/agent-deck/internal/costs"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// Release QA 1.16.44: the cost dashboard's "Cost by Model" printed $0.00
// for a model with no known price. Unpriced tokens are never shown as $0.
func TestCostDashboardUnpricedModelIsNotZeroDollars(t *testing.T) {
	sdb, err := statedb.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sdb.Close() })
	if err := sdb.Migrate(); err != nil {
		t.Fatal(err)
	}
	store := costs.NewStore(sdb.DB())
	now := time.Now().UTC()
	for _, e := range []costs.CostEvent{
		{ID: "priced", SessionID: "s1", Timestamp: now, Model: "claude-sonnet-4-6", CostMicrodollars: 450000, InputTokens: 1000},
		{ID: "mystery", SessionID: "s1", Timestamp: now, Model: "claude-mystery-9", CostMicrodollars: 0, InputTokens: 700, OutputTokens: 300},
	} {
		if err := store.WriteCostEvent(e); err != nil {
			t.Fatal(err)
		}
	}
	view := ansi.Strip(newCostDashboard(store, 100, 40).View())
	var line string
	for _, l := range strings.Split(view, "\n") {
		if strings.Contains(l, "claude-mystery-9") {
			line = l
		}
	}
	if line == "" {
		t.Fatalf("no row for the unpriced model:\n%s", view)
	}
	if strings.Contains(line, "$0") || !strings.Contains(line, "unpriced") {
		t.Fatalf("unpriced model must read 'unpriced', never $0: %q", line)
	}
}
