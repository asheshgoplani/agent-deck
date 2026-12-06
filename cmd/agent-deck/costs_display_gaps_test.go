package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/costs"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// costsGapsStore opens the sandbox profile's state.db as the CLI does.
func costsGapsStore(t *testing.T) *costs.Store {
	t.Helper()
	dir, err := session.GetProfileDir(goldensProfile)
	if err != nil {
		t.Fatal(err)
	}
	db, err := statedb.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return costs.NewStore(db.DB())
}

// Release QA 1.16.44: `costs summary` printed "Cost by Model: <model>
// $0.00" for a model with no known price. Its tokens are unpriced, and the
// docs say unpriced tokens are never shown as $0.
func TestCostsSummaryUnpricedModelIsNotZeroDollars(t *testing.T) {
	bin := goldensBinary(t)
	home, env := goldensSandbox(t)
	dashboardWriteConfig(t, home, "[costs]\nenabled = true\n")
	store := costsGapsStore(t)
	now := time.Now().UTC()
	for _, e := range []costs.CostEvent{
		{ID: "priced", SessionID: "golden-sess-1", Timestamp: now, Model: "claude-sonnet-4-6", CostMicrodollars: 450000, InputTokens: 1000, OutputTokens: 100},
		{ID: "mystery", SessionID: "golden-sess-1", Timestamp: now, Model: "claude-mystery-9", CostMicrodollars: 0, InputTokens: 700, OutputTokens: 300},
	} {
		if err := store.WriteCostEvent(e); err != nil {
			t.Fatal(err)
		}
	}
	out := dashboardRun(t, bin, home, env, "summary")
	var line string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "claude-mystery-9") {
			line = l
		}
	}
	if line == "" {
		t.Fatalf("no Cost by Model row for the unpriced model:\n%s", out)
	}
	if strings.Contains(line, "$0") || !strings.Contains(line, "unpriced") {
		t.Fatalf("unpriced model must read 'unpriced', never $0: %q\n%s", line, out)
	}
	if !strings.Contains(out, "$0.45") {
		t.Fatalf("priced model lost its cost:\n%s", out)
	}
}

// Release QA 1.16.44: an account slot whose config_dir is not
// ~/.claude-<slot> ([profiles.team.claude] config_dir = "~/teamdir") was
// reported by `costs accounts` under the dir's base name "teamdir", while
// stats and sessions call the slot "team". Both a fresh sync and rows an
// older version stored as "teamdir" must show as "team".
func TestCostsAccountsUsesConfiguredSlotName(t *testing.T) {
	bin := goldensBinary(t)
	home, env := goldensSandbox(t)
	dashboardWriteConfig(t, home, "[costs]\nenabled = true\n\n[profiles.team.claude]\nconfig_dir = \"~/teamdir\"\n")
	projDir := filepath.Join(home, "teamdir", "projects", "-work-proj")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ts := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	transcript := `{"type":"assistant","message":{"id":"msg_team_1","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1000,"output_tokens":1000,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}},"uuid":"t1","timestamp":"` + ts + `","sessionId":"44444444-4444-4444-8444-444444444444","cwd":"/work/proj"}` + "\n"
	if err := os.WriteFile(filepath.Join(projDir, "44444444-4444-4444-8444-444444444444.jsonl"), []byte(transcript), 0o600); err != nil {
		t.Fatal(err)
	}
	// A row an older version stored under the dir's base name.
	store := costsGapsStore(t)
	if err := store.WriteCostEvent(costs.CostEvent{ID: "legacy", SessionID: "claude:55555555-5555-4555-8555-555555555555",
		Timestamp: time.Now().UTC().Add(-time.Hour), Model: "claude-sonnet-4-6", CostMicrodollars: 1000,
		InputTokens: 10, OutputTokens: 10, MessageID: "msg_team_legacy", Account: "teamdir", Source: "transcript"}); err != nil {
		t.Fatal(err)
	}

	dashboardRun(t, bin, home, env, "sync")
	out := dashboardRun(t, bin, home, env, "accounts", "--json")
	var got struct {
		Rows []costs.UsageTotal `json:"rows"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("accounts --json: %v\n%s", err, out)
	}
	var team *costs.UsageTotal
	for i, r := range got.Rows {
		if r.Key == "teamdir" {
			t.Fatalf("slot 'team' reported under its dir name 'teamdir':\n%s", out)
		}
		if r.Key == "team" {
			team = &got.Rows[i]
		}
	}
	if team == nil {
		t.Fatalf("no account row named 'team':\n%s", out)
	}
	if team.InputTokens != 1010 || team.OutputTokens != 1010 || team.Sessions != 2 {
		t.Fatalf("team row = %+v, want the synced and the legacy row (1010 in / 1010 out, 2 sessions)", *team)
	}
	text := dashboardRun(t, bin, home, env, "accounts")
	if strings.Contains(text, "teamdir") || !strings.Contains(text, "\nteam ") {
		t.Fatalf("text view must name the slot 'team':\n%s", text)
	}
}
