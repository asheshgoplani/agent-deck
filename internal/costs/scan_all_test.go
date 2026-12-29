package costs_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/costs"
)

// forkTranscript repeats msg_A (a resumed or forked conversation copies the
// earlier records) and adds one message of its own, on another account.
const forkTranscript = `{"type":"assistant","message":{"id":"msg_A","role":"assistant","model":"claude-opus-5-5","content":[{"type":"text","text":"done"}],"usage":{"input_tokens":10,"output_tokens":200,"cache_read_input_tokens":5000,"cache_creation_input_tokens":300}},"uuid":"a2","timestamp":"2026-12-01T10:00:01Z","sessionId":"33333333-3333-4333-8333-333333333333","cwd":"/home/x/work/proj"}
{"type":"assistant","message":{"id":"msg_C","role":"assistant","model":"claude-mystery-9","content":[{"type":"text","text":"x"}],"usage":{"input_tokens":1,"output_tokens":9,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}},"uuid":"c1","timestamp":"2026-12-02T10:00:01Z","sessionId":"33333333-3333-4333-8333-333333333333","cwd":"/home/x/other"}
`

const subTranscript = `{"type":"assistant","isSidechain":true,"message":{"id":"msg_S","role":"assistant","model":"claude-haiku-5-5","content":[{"type":"text","text":"sub"}],"usage":{"input_tokens":100,"output_tokens":20}},"uuid":"s1","timestamp":"2026-12-01T10:00:05Z","sessionId":"22222222-2222-4222-8222-222222222222","cwd":"/home/x/work/proj"}
`

const workflowTranscript = `{"type":"assistant","isSidechain":true,"message":{"id":"msg_W","role":"assistant","model":"claude-sonnet-5-5","content":[{"type":"text","text":"w"}],"usage":{"input_tokens":1000,"output_tokens":50}},"uuid":"w1","timestamp":"2026-12-01T10:00:06Z","sessionId":"22222222-2222-4222-8222-222222222222","cwd":"/home/x/work/proj"}
`

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSyncAllTranscripts_AllAccountsProjectsOnceEach(t *testing.T) {
	home := t.TempDir()
	const sidA = "22222222-2222-4222-8222-222222222222"
	const sidB = "33333333-3333-4333-8333-333333333333"
	writeFile(t, filepath.Join(home, ".claude-work", "projects", "-home-x-work-proj", sidA+".jsonl"), slotTranscript)
	writeFile(t, filepath.Join(home, ".claude-work", "projects", "-home-x-work-proj", sidA, "subagents", "agent-1.jsonl"), subTranscript)
	writeFile(t, filepath.Join(home, ".claude", "projects", "-home-x-work-proj", sidB+".jsonl"), forkTranscript)
	// A workflow run's agents sit one level deeper.
	writeFile(t, filepath.Join(home, ".claude-work", "projects", "-home-x-work-proj", sidA, "subagents", "workflows", "wf_1", "agent-w.jsonl"), workflowTranscript)
	// A worker home whose projects/ links back to the slot: read once.
	if err := os.MkdirAll(filepath.Join(home, "scratch", ".claude-w1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, ".claude-work", "projects"), filepath.Join(home, "scratch", ".claude-w1", "projects")); err != nil {
		t.Fatal(err)
	}
	roots := costs.DiscoverClaudeRoots(home, []string{filepath.Join(home, "scratch", ".claude-w1")})
	if len(roots) != 2 {
		t.Fatalf("roots %+v, want the linked worker home folded into its slot", roots)
	}

	store := testStore(t)
	pricer := costs.NewPricer(costs.PricerConfig{})
	res := costs.SyncAllTranscripts(context.Background(), store, pricer, roots, costs.SyncAllOptions{
		Instances: map[string]string{sidA: "deck-1"},
	})
	// msg_A, msg_B, msg_S, msg_W from the slot; msg_C from the default dir
	// (its msg_A copy is the same message).
	if res.EventsImported != 5 || len(res.Errors) != 0 {
		t.Fatalf("first sync %+v", res)
	}
	again := costs.SyncAllTranscripts(context.Background(), store, pricer, roots, costs.SyncAllOptions{})
	if again.EventsImported != 0 {
		t.Fatalf("second sync imported %d", again.EventsImported)
	}

	byProject, err := store.UsageBy(costs.DimProject, time.Time{}, pricer)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{"/home/x/work/proj": 10 + 200 + 5000 + 300 + 4 + 40 + 5300 + 60 + 100 + 20 + 1000 + 50, "/home/x/other": 10}
	if len(byProject) != 2 {
		t.Fatalf("projects %+v", byProject)
	}
	for _, r := range byProject {
		if r.TotalTokens() != want[r.Key] {
			t.Errorf("project %s total %d, want %d", r.Key, r.TotalTokens(), want[r.Key])
		}
		if r.Key == "/home/x/other" && (r.UnpricedTokens != 10 || r.CostMicrodollars != 0) {
			t.Errorf("unknown model must be flagged unpriced, not $0: %+v", r)
		}
		if r.Key == "/home/x/work/proj" && (r.CostMicrodollars <= 0 || r.UnpricedTokens != 0) {
			t.Errorf("priced project %+v", r)
		}
	}

	byAccount, err := store.UsageBy(costs.DimAccount, time.Time{}, pricer)
	if err != nil {
		t.Fatal(err)
	}
	accounts := map[string]int64{}
	for _, r := range byAccount {
		accounts[r.Key] = r.Messages
	}
	if accounts["work"] != 4 || accounts["default"] != 1 {
		t.Errorf("accounts %v, want work=4 default=1", accounts)
	}

	// The deck session keeps its instance id.
	sum, err := store.TotalBySession("deck-1")
	if err != nil || sum.EventCount != 4 {
		t.Fatalf("deck-1 %v %+v", err, sum)
	}
}

func TestSyncAllTranscripts_SinceSkipsOldFiles(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".claude", "projects", "-p", "44444444-4444-4444-8444-444444444444.jsonl")
	writeFile(t, path, slotTranscript)
	old := time.Now().AddDate(0, 0, -40)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	store := testStore(t)
	res := costs.SyncAllTranscripts(context.Background(), store, costs.NewPricer(costs.PricerConfig{}),
		costs.DiscoverClaudeRoots(home, nil), costs.SyncAllOptions{Since: time.Now().AddDate(0, 0, -30)})
	if res.SessionsScanned != 0 || res.EventsImported != 0 {
		t.Fatalf("old transcript read: %+v", res)
	}
}

func TestHookRowThenTranscriptIsOneRow(t *testing.T) {
	store := testStore(t)
	hook := costs.CostEvent{ID: costs.HookCostEventID("deck-1", "msg_A", "a2", 1), SessionID: "deck-1", Timestamp: time.Now(),
		Model: "claude-opus-5-5", InputTokens: 10, OutputTokens: 200, MessageID: "msg_A", Source: "hook"}
	if ok, err := store.UpsertUsageTx(nil, hook); !ok || err != nil {
		t.Fatalf("hook insert %v %v", ok, err)
	}
	tr := hook
	tr.ID = "claude:other_msg_A"
	tr.SessionID = "claude:other"
	tr.ProjectPath = "/p"
	tr.Account = "work"
	tr.Source = "transcript"
	if ok, err := store.UpsertUsageTx(nil, tr); ok || err != nil {
		t.Fatalf("transcript copy of a hook message must not add a row: %v %v", ok, err)
	}
	rows, err := store.UsageBy(costs.DimProject, time.Time{}, nil)
	if err != nil || len(rows) != 1 || rows[0].Key != "/p" || rows[0].Messages != 1 {
		t.Fatalf("rows %v %+v", err, rows)
	}
}

func TestAccountForTranscript(t *testing.T) {
	cases := map[string]string{
		"/home/u/.claude/projects/-p/s.jsonl":                        "default",
		"/home/u/.claude-ashesh-seminno/projects/-p/s.jsonl":         "ashesh-seminno",
		"/home/u/.claude-work/projects/-p/s/subagents/agent-1.jsonl": "work",
		"/tmp/no-projects/s.jsonl":                                   "",
	}
	for in, want := range cases {
		if got := costs.AccountForTranscript(in); got != want {
			t.Errorf("%s -> %q, want %q", in, got, want)
		}
	}
}

func TestRunBackgroundSync_RecordsThenStops(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, ".claude-work", "projects", "-home-x-work-proj", "22222222-2222-4222-8222-222222222222.jsonl"), slotTranscript)
	store := testStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		costs.RunBackgroundSync(ctx, store, costs.NewPricer(costs.PricerConfig{}),
			func() []costs.ClaudeRoot { return costs.DiscoverClaudeRoots(home, nil) }, nil,
			time.Millisecond, time.Hour, 48*time.Hour)
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		rows, err := store.UsageBy(costs.DimAccount, time.Time{}, nil)
		if err == nil && len(rows) == 1 && rows[0].Key == "work" && rows[0].Messages == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("background sync recorded %v %+v", err, rows)
		}
		time.Sleep(20 * time.Millisecond)
	}
	deadline = time.Now().Add(5 * time.Second)
	for store.LastSync().IsZero() {
		if time.Now().After(deadline) {
			t.Fatal("a completed run did not record its time")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("background sync did not stop with its context")
	}
}

func TestSync_WaitsForAnotherWriter(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, ".claude-work", "projects", "-home-x-work-proj", "22222222-2222-4222-8222-222222222222.jsonl"), slotTranscript)
	writeFile(t, kcWire(home, "wd_repo_0123456789ab", kcSID, "main"), kcMain)
	for name, sync := range map[string]func(*costs.Store) costs.SyncResult{
		"claude": func(store *costs.Store) costs.SyncResult {
			return costs.SyncAllTranscripts(context.Background(), store, costs.NewPricer(costs.PricerConfig{}), costs.DiscoverClaudeRoots(home, nil), costs.SyncAllOptions{})
		},
		"kimi-code": func(store *costs.Store) costs.SyncResult {
			return kcSync(t, store, home, []costs.KimiCodeSession{{InstanceID: "deck-kimi", SessionID: kcSID, ProjectPath: "/home/u/src/repo"}}, 0)
		},
	} {
		t.Run(name, func(t *testing.T) {
			store := testStore(t)
			tx, err := store.DB().Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			if _, err := tx.Exec(`INSERT INTO metadata (key, value) VALUES ('other_writer', '1')`); err != nil {
				t.Fatal(err)
			}
			committed := make(chan error, 1)
			go func() {
				time.Sleep(500 * time.Millisecond)
				committed <- tx.Commit()
			}()

			res := sync(store)
			if err := <-committed; err != nil {
				t.Fatal(err)
			}
			if len(res.Errors) > 0 || res.EventsImported != 2 {
				t.Fatalf("imported %d, want 2; errors %v", res.EventsImported, res.Errors)
			}
		})
	}
}

func TestSync_NothingToStoreDoesNotWaitForAnotherWriter(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, ".claude-work", "projects", "-home-x-work-proj", "22222222-2222-4222-8222-222222222222.jsonl"),
		`{"type":"assistant","timestamp":"`+time.Now().UTC().Format(time.RFC3339)+`","message":{"role":"assistant","model":"claude-sonnet-4-5","usage":{"input_tokens":10,"output_tokens":5}}}`+"\n")
	store := testStore(t)
	tx, err := store.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`INSERT INTO metadata (key, value) VALUES ('other_writer', '1')`); err != nil {
		t.Fatal(err)
	}
	res := costs.SyncAllTranscripts(context.Background(), store, costs.NewPricer(costs.PricerConfig{}), costs.DiscoverClaudeRoots(home, nil), costs.SyncAllOptions{})
	if len(res.Errors) > 0 || res.EventsImported != 0 {
		t.Fatalf("imported %d, want 0; errors %v", res.EventsImported, res.Errors)
	}
}

func TestRunBackgroundSync_ZeroIntervalIsOff(t *testing.T) {
	called := false
	costs.RunBackgroundSync(context.Background(), testStore(t), costs.NewPricer(costs.PricerConfig{}),
		func() []costs.ClaudeRoot { called = true; return nil }, nil, 0, 0, time.Hour)
	if called {
		t.Fatal("interval 0 must not sync")
	}
}

func TestSyncAllTranscripts_OrphanSubagentsAndNoSymlinks(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, ".claude-work", "projects", "-home-x-work-proj")
	// Subagents of a session whose main transcript was removed.
	writeFile(t, filepath.Join(proj, "55555555-5555-4555-8555-555555555555", "subagents", "agent-1.jsonl"), subTranscript)
	// A transcript linked in from outside the config dir is not read.
	outside := filepath.Join(home, "elsewhere", "x.jsonl")
	writeFile(t, outside, forkTranscript)
	if err := os.Symlink(outside, filepath.Join(proj, "66666666-6666-4666-8666-666666666666.jsonl")); err != nil {
		t.Fatal(err)
	}
	store := testStore(t)
	res := costs.SyncAllTranscripts(context.Background(), store, costs.NewPricer(costs.PricerConfig{}),
		costs.DiscoverClaudeRoots(home, nil), costs.SyncAllOptions{Since: time.Now().Add(-time.Hour)})
	if res.EventsImported != 1 || len(res.Errors) != 0 {
		t.Fatalf("want only the orphaned subagent message: %+v", res)
	}
}

func TestUpsertUsage_SecondInsertOfSameMessageIsSkipNotError(t *testing.T) {
	store := testStore(t)
	ev := costs.CostEvent{ID: "a_msg_X", SessionID: "a", Timestamp: time.Now(), Model: "m", InputTokens: 1, MessageID: "msg_X"}
	if ok, err := store.UpsertUsageTx(nil, ev); !ok || err != nil {
		t.Fatalf("first %v %v", ok, err)
	}
	ev.ID = "b_msg_X"
	if ok, err := store.UpsertUsageTx(nil, ev); ok || err != nil {
		t.Fatalf("second %v %v", ok, err)
	}
}

// Conversations no deck session owns ("claude:<id>" rows from the transcript
// sync) are shown in costs projects/accounts but never spend the budgets
// that gate agent-deck's own sends and wakes.
func TestBudgets_IgnoreRowsOfNonDeckConversations(t *testing.T) {
	store := testStore(t)
	now := time.Now()
	for _, ev := range []costs.CostEvent{
		{ID: "claude:x_msg_1", SessionID: "claude:x", Timestamp: now, Model: "m", CostMicrodollars: 90_000_000, MessageID: "msg_1"},
		{ID: "deck-1_msg_2", SessionID: "deck-1", Timestamp: now, Model: "m", CostMicrodollars: 1_000_000, MessageID: "msg_2"},
	} {
		if err := store.WriteCostEvent(ev); err != nil {
			t.Fatal(err)
		}
	}
	b := costs.NewBudgetChecker(costs.BudgetConfig{DailyLimit: 50_000_000}, store)
	if r := b.Check("deck-1", ""); r.Action != costs.BudgetActionNone {
		t.Fatalf("Check counted non-deck rows: %+v", r)
	}
	tx, err := store.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	r, err := b.CheckTx(tx, "deck-1", "", nil)
	if err != nil || r.Action != costs.BudgetActionNone {
		t.Fatalf("CheckTx counted non-deck rows: %v %+v", err, r)
	}
}
