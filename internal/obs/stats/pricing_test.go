package stats_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
	"github.com/asheshgoplani/agent-deck/internal/obs/stats/statstest"
)

// testPrice prices "fixture-model" and "priced-model" at 1 microdollar per
// input token and 2 per output token (cache tokens free); every other model
// has no price.
func testPrice(model string, in, out, _, _ int64) (int64, bool) {
	switch model {
	case "fixture-model", "priced-model":
		return in + 2*out, true
	}
	return 0, false
}

// With the cost store's pricer (fix/costs-zero-events), stats prices every
// event by its model instead of trusting the stored cost (an older binary
// stored $0 for current models), and counts the tokens of a model with no
// price as unpriced_tokens, never as $0. Tokens lead, cost is labelled
// est., and a subscription session shows its plan limit instead of a price.
func TestStatsUsesPricerAndUnpricedTokens(t *testing.T) {
	ts := statstest.Now.Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	db := fixtureWithEdits(t, statstest.FixtureOptions{}, func(db *sql.DB) {
		mustExec(t, db, `INSERT INTO cost_events (id, session_id, timestamp, model, input_tokens, output_tokens,
			cache_read_tokens, cache_write_tokens, cost_microdollars) VALUES
			('p-1', 's-beta', ?1, 'priced-model', 100, 10, 0, 0, 0),
			('u-1', 's-beta', ?1, 'mystery-model', 300, 30, 5, 7, 0)`, ts)
	})
	r, err := stats.Build(context.Background(), stats.Options{
		DB: db, Box: "box1", Profile: "default", Now: statstest.Now, Location: time.UTC,
		Quota: acmeQuota, Price: testPrice,
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	beta := session(t, r, "s-beta")
	// Fixture event: 4000 in + 1000 out = 6000; priced-model: 100 + 20 = 120.
	if got, want := beta.Usage.Last7.CostMicrodollars, int64(6000+120); got != want {
		t.Fatalf("s-beta est. cost 7d = %d, want %d (priced per model, not the stored cost)", got, want)
	}
	if got, want := beta.Usage.Last7.UnpricedTokens, int64(300+30+5+7); got != want {
		t.Fatalf("s-beta unpriced tokens 7d = %d, want %d", got, want)
	}
	if got := r.Totals.Usage.Last7.UnpricedTokens; got != 342 {
		t.Fatalf("totals unpriced tokens 7d = %d, want 342", got)
	}
	if js := render(t, r, "sessions", stats.FormatJSON); !strings.Contains(js, `"unpriced_tokens": 342`) && !strings.Contains(js, `"unpriced_tokens":342`) {
		t.Fatalf("JSON carries no unpriced_tokens:\n%s", js)
	}
	text := render(t, r, "sessions", stats.FormatText)
	if !strings.Contains(text, "est. cost 7d") {
		t.Fatalf("sessions view does not label the cost est.:\n%s", text)
	}
	var betaLine, alphaLine string
	for _, line := range strings.Split(text, "\n") {
		switch {
		case strings.Contains(line, "refactor store"):
			betaLine = line
		case strings.Contains(line, "fix login flow"):
			alphaLine = line
		}
	}
	if !strings.Contains(betaLine, "unpriced") {
		t.Fatalf("s-beta row does not flag unpriced tokens: %q", betaLine)
	}
	// s-alpha's account reports plan limits: its cost cell is the 7d limit
	// % or "-", never a dollar figure.
	if alphaLine == "" || strings.Contains(alphaLine, "$") {
		t.Fatalf("subscription session s-alpha shows a price: %q", alphaLine)
	}
	if costs := render(t, r, "costs", stats.FormatText); !strings.Contains(costs, "unpriced") {
		t.Fatalf("costs view has no unpriced column:\n%s", costs)
	}
	if !strings.Contains(render(t, r, "sessions", stats.FormatText), "unpriced tokens 7d") {
		t.Fatalf("summary line does not show unpriced tokens:\n%s", text)
	}
}

// Without a pricer (no cost store config), stats keeps the stored costs and
// reports no unpriced tokens: the old behaviour.
func TestStatsWithoutPricerKeepsStoredCost(t *testing.T) {
	db := fixtureWithEdits(t, statstest.FixtureOptions{}, func(*sql.DB) {})
	r := build(t, db, stats.Filter{})
	beta := session(t, r, "s-beta")
	if beta.Usage.Last7.CostMicrodollars != 50000 || beta.Usage.Last7.UnpricedTokens != 0 {
		t.Fatalf("s-beta 7d = %+v, want stored cost 50000 and no unpriced tokens", *beta.Usage.Last7)
	}
}
