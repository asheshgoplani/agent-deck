package costs_test

import (
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/costs"
)

// Folding a legacy account name into its slot keeps session counts
// distinct: one conversation with rows under both names counts once.
func TestUsageByAliasedCountsDistinctSessions(t *testing.T) {
	store := testStore(t)
	now := time.Now().UTC()
	for _, e := range []costs.CostEvent{
		{ID: "a", SessionID: "s1", HarnessSessionID: "conv-1", Timestamp: now, Model: "m", InputTokens: 10, CostMicrodollars: 1, Account: "teamdir"},
		{ID: "b", SessionID: "s1", HarnessSessionID: "conv-1", Timestamp: now, Model: "m", InputTokens: 20, CostMicrodollars: 2, Account: "team"},
		{ID: "c", SessionID: "s2", HarnessSessionID: "conv-2", Timestamp: now, Model: "m", InputTokens: 5, CostMicrodollars: 3, Account: "team"},
		{ID: "d", SessionID: "s3", HarnessSessionID: "conv-3", Timestamp: now, Model: "m", InputTokens: 100, Account: "default"},
	} {
		if err := store.WriteCostEvent(e); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := store.UsageByAliased(costs.DimAccount, time.Time{}, nil, map[string]string{"teamdir": "team"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Key != "default" || rows[1].Key != "team" {
		t.Fatalf("rows = %+v, want default then team", rows)
	}
	team := rows[1]
	if team.InputTokens != 35 || team.Messages != 3 || team.CostMicrodollars != 6 || team.Sessions != 2 {
		t.Fatalf("team = %+v, want 35 input, 3 messages, 6 microdollars, 2 distinct sessions", team)
	}
	if rows[0].Sessions != 1 {
		t.Fatalf("default sessions = %d, want 1", rows[0].Sessions)
	}
	plain, err := store.UsageBy(costs.DimAccount, time.Time{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(plain) != 3 {
		t.Fatalf("UsageBy without aliases = %+v, want 3 keys", plain)
	}
}
