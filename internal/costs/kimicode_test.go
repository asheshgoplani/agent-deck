package costs_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/costs"
)

// Kimi Code CLI wire records, shaped as kimi-code writes them
// (github.com/MoonshotAI/kimi-code @ 25a619c3):
//   - packages/agent-core-v2/src/wire/record.ts: the journal opens with
//     {"type": "metadata", "protocol_version", "created_at",
//     "min_protocol_version"}.
//   - packages/agent-core-v2/src/app/event/event2.ts (Event2.serialize):
//     each record is {"type", ...payload, "time"}, time = Date.now() (ms).
//   - packages/agent-core-v2/src/features/usage/agent/usageOps.ts:
//     UsageRecord 'usage.record' {agentId, model, usage, usageScope?}.
//   - packages/core/src/llm/usage.ts: TokenUsage {inputOther, output,
//     inputCacheRead?, inputCacheCreation}; inputOther excludes the cache.
//   - features/usage/session/usageAgentModel.ts: one record per LLM
//     request, a delta (the session total is their sum); an unreported
//     usage is recorded as zeros (sessionUsageService.ts emptyUsage).
//   - docs/en/configuration/data-locations.md: $KIMI_CODE_HOME (default
//     ~/.kimi-code)/sessions/<workspaceId>/<sessionId>/agents/main/
//     wire.jsonl, sub-agents in agents/agent-N/wire.jsonl.
//
// context.append_message and subagent.completed carry text and an
// aggregate the reader must not count.
const kcMain = `{"type":"metadata","protocol_version":"1.5","created_at":1765270800000,"min_protocol_version":"1.5"}
{"type":"context.append_message","agentId":"main","message":{"role":"user","content":[{"type":"text","text":"SECRET PROMPT"}],"toolCalls":[]},"time":1765270800100}
{"type":"usage.record","agentId":"main","model":"kimi-code/k3","usage":{"inputOther":1200,"output":340,"inputCacheRead":5000,"inputCacheCreation":0},"usageScope":"turn","time":1765270803000}
{"type":"context.append_message","agentId":"main","message":{"role":"assistant","content":[{"type":"text","text":"SECRET ANSWER"}],"toolCalls":[],"usage":{"inputOther":1200,"output":340,"inputCacheRead":5000,"inputCacheCreation":0}},"time":1765270803001}
{"type":"usage.record","agentId":"main","model":"kimi-code/k3","usage":{"inputOther":0,"output":0,"inputCacheCreation":0},"usageScope":"turn","time":1765270804000}
{"type":"usage.record","agentId":"main","model":"kimi-code/k3-fast","usage":{"inputOther":0,"output":0,"inputCacheRead":700,"inputCacheCreation":0},"usageScope":"prediction","time":1765270805000}
{"type":"subagent.completed","subagentId":"agent-0","resultSummary":"SECRET SUMMARY","usage":{"inputOther":800,"output":60,"inputCacheRead":100,"inputCacheCreation":10},"time":1765270806000}
`

const kcSub = `{"type":"metadata","protocol_version":"1.5","created_at":1765270805500,"min_protocol_version":"1.5"}
{"type":"usage.record","agentId":"agent-0","model":"kimi-code/k3","usage":{"inputOther":800,"output":60,"inputCacheRead":100,"inputCacheCreation":10},"usageScope":"turn","time":1765270805800}
`

const kcSID = "ses_4f0c3c1e7d1b"

func kcWire(home, bucket, sid, agent string) string {
	return filepath.Join(home, "sessions", bucket, sid, "agents", agent, "wire.jsonl")
}

func kcSync(t *testing.T, store *costs.Store, home string, sessions []costs.KimiCodeSession, budget int64) costs.SyncResult {
	t.Helper()
	return costs.SyncKimiCode(context.Background(), store, costs.NewPricer(costs.PricerConfig{}), home, sessions, costs.KimiCodeSyncOptions{BudgetBytes: budget})
}

func TestKimiCodeWorkspaceKey(t *testing.T) {
	// workdir-slug.ts encodeWorkDirKey: wd_<slug>_<sha256(normalized)[:12]>.
	for in, want := range map[string]string{
		"/home/u/src/My Repo":             "wd_my-repo_56e738526821",
		"/home/u/src/agent-deck/":         "wd_agent-deck_bf2a7c29e05d",
		"/":                               "wd_workspace_e3b0c44298fc",
		"/srv/" + strings.Repeat("x", 50): "wd_" + strings.Repeat("x", 40) + "_e7af2fc71a06",
	} {
		if got := costs.KimiCodeWorkspaceKey(in); got != want {
			t.Errorf("KimiCodeWorkspaceKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSyncKimiCode_ImportsUsageRecords(t *testing.T) {
	home := t.TempDir()
	// A bucket the project path does not name (a worktree shares its main
	// checkout's bucket): found by the bucket scan.
	writeFile(t, kcWire(home, "wd_repo_0123456789ab", kcSID, "main"), kcMain)
	writeFile(t, kcWire(home, "wd_repo_0123456789ab", kcSID, "agent-0"), kcSub)
	store := testStore(t)
	sessions := []costs.KimiCodeSession{{InstanceID: "deck-kimi", SessionID: kcSID, ProjectPath: "/home/u/src/repo-wt"}}

	res := kcSync(t, store, home, sessions, 0)
	// main step, cache-only prediction step, subagent step; the zero step
	// and the subagent.completed aggregate are not usage.
	if res.EventsImported != 3 || res.EventsRejected != 0 || len(res.Errors) != 0 {
		t.Fatalf("first sync %+v", res)
	}
	sum, err := store.TotalBySession("deck-kimi")
	if err != nil {
		t.Fatal(err)
	}
	if sum.TotalInputTokens != 2000 || sum.TotalOutputTokens != 400 || sum.TotalCacheReadTokens != 5800 || sum.TotalCacheWriteTokens != 10 || sum.EventCount != 3 {
		t.Fatalf("session totals %+v", sum)
	}
	if sum.TotalCostMicrodollars != 0 {
		t.Fatalf("cost %d for models without a price", sum.TotalCostMicrodollars)
	}
	byModel, err := store.CostByModelForSession("deck-kimi")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := byModel["kimi-code/k3-fast"]; !ok || len(byModel) != 2 {
		t.Fatalf("models %+v, want each record's own model", byModel)
	}
	var stored int
	if err := store.DB().QueryRow(`SELECT COUNT(*) FROM cost_events WHERE model LIKE '%SECRET%' OR id LIKE '%SECRET%' OR message_id LIKE '%SECRET%'`).Scan(&stored); err != nil || stored != 0 {
		t.Fatalf("text stored: %d %v", stored, err)
	}

	again := kcSync(t, store, home, sessions, 0)
	if again.EventsImported != 0 || len(again.Errors) != 0 {
		t.Fatalf("second sync %+v", again)
	}

	// A fork copies the source's records into a new session: counted once.
	writeFile(t, kcWire(home, "wd_repo_0123456789ab", "ses_fork", "main"), kcMain)
	fork := kcSync(t, store, home, []costs.KimiCodeSession{{InstanceID: "deck-fork", SessionID: "ses_fork"}}, 0)
	if fork.EventsImported != 0 {
		t.Fatalf("fork copy imported %d", fork.EventsImported)
	}
}

func TestSyncKimiCode_ProjectBucketFirst(t *testing.T) {
	home := t.TempDir()
	project := "/home/u/src/My Repo"
	writeFile(t, kcWire(home, costs.KimiCodeWorkspaceKey(project), kcSID, "main"), kcMain)
	store := testStore(t)
	res := kcSync(t, store, home, []costs.KimiCodeSession{{InstanceID: "d", SessionID: kcSID, ProjectPath: project}}, 0)
	if res.EventsImported != 2 {
		t.Fatalf("sync %+v", res)
	}
}

func TestSyncKimiCode_ReadsOnlyAppendedBytes(t *testing.T) {
	home := t.TempDir()
	wire := kcWire(home, "wd_repo_0123456789ab", kcSID, "main")
	writeFile(t, wire, kcMain)
	store := testStore(t)
	sessions := []costs.KimiCodeSession{{InstanceID: "deck-kimi", SessionID: kcSID}}
	if res := kcSync(t, store, home, sessions, 0); res.EventsImported != 2 {
		t.Fatalf("first sync %+v", res)
	}
	// Change an already-read record in place (same length, beyond the head
	// signature) and append a new one: a pass that re-read from byte 0
	// would import the edited copy as a new step.
	edited := strings.Replace(kcMain, `"inputOther":1200,"output":340`, `"inputOther":9999,"output":999`, 1)
	if len(edited) != len(kcMain) {
		t.Fatal("edit changed the length")
	}
	appended := `{"type":"usage.record","agentId":"main","model":"kimi-code/k3","usage":{"inputOther":5,"output":6,"inputCacheRead":0,"inputCacheCreation":0},"usageScope":"turn","time":1765270900000}` + "\n"
	f, err := os.OpenFile(wire, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte(edited+appended), 0); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	res := kcSync(t, store, home, sessions, 0)
	if res.EventsImported != 1 {
		t.Fatalf("incremental sync %+v, want only the appended step", res)
	}
	sum, _ := store.TotalBySession("deck-kimi")
	if sum.TotalInputTokens != 1205 {
		t.Fatalf("input tokens %d, want 1205", sum.TotalInputTokens)
	}

	// A file rewritten under a new head (kimi-code repairs or migrates the
	// journal) is read again from 0; steps already stored are not doubled.
	if err := os.Rename(wire, wire+".old"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, wire, strings.Replace(kcMain, `"created_at":1765270800000`, `"created_at":1765270800001`, 1)+appended)
	res = kcSync(t, store, home, sessions, 0)
	if res.EventsImported != 0 || len(res.Errors) != 0 {
		t.Fatalf("rewritten file sync %+v", res)
	}
}

func TestSyncKimiCode_ReadBudgetResumes(t *testing.T) {
	home := t.TempDir()
	lines := []string{`{"type":"metadata","protocol_version":"1.5","created_at":1765270800000}`}
	for i := range 50 {
		lines = append(lines, `{"type":"usage.record","agentId":"main","model":"m","usage":{"inputOther":10,"output":1,"inputCacheCreation":0},"time":17652708`+twoDigits(i)+`000}`)
	}
	writeFile(t, kcWire(home, "wd_x_0123456789ab", kcSID, "main"), strings.Join(lines, "\n")+"\n")
	store := testStore(t)
	sessions := []costs.KimiCodeSession{{InstanceID: "d", SessionID: kcSID}}
	total, passes := 0, 0
	for ; passes < 100; passes++ {
		res := kcSync(t, store, home, sessions, 2048)
		if len(res.Errors) != 0 {
			t.Fatalf("errors %v", res.Errors)
		}
		if res.EventsImported == 0 && total > 0 {
			break
		}
		if res.EventsImported > 30 {
			t.Fatalf("one pass imported %d steps past a 2 KiB budget", res.EventsImported)
		}
		total += res.EventsImported
	}
	if total != 50 || passes < 3 {
		t.Fatalf("imported %d over %d passes, want 50 over several", total, passes)
	}
}

func twoDigits(i int) string { return string(rune('0'+i/10)) + string(rune('0'+i%10)) }

func TestSyncKimiCode_RejectsBadCounts(t *testing.T) {
	home := t.TempDir()
	body := `{"type":"usage.record","agentId":"main","model":"m","usage":{"inputOther":-900000000,"output":5,"inputCacheCreation":0},"time":1765270800000}
{"type":"usage.record","agentId":"main","model":"m","usage":{"inputOther":9223372036854775807,"output":1,"inputCacheCreation":0},"time":1765270800001}
{"type":"usage.record","agentId":"main","model":"m","usage":{"inputOther":10,"output":1,"inputCacheRead":-5,"inputCacheCreation":0},"time":1765270800002}
{"type":"usage.record","agentId":"main","model":"m","usage":{"inputOther":1.5,"output":1,"inputCacheCreation":0},"time":1765270800003}
{"type":"usage.record","agentId":"main","model":"m","usage":{"inputOther":10,"output":1,"inputCacheCreation":0},"time":1765270800004}
`
	writeFile(t, kcWire(home, "wd_x_0123456789ab", kcSID, "main"), body)
	store := testStore(t)
	res := kcSync(t, store, home, []costs.KimiCodeSession{{InstanceID: "d", SessionID: kcSID}}, 0)
	if res.EventsImported != 1 || res.EventsRejected != 4 {
		t.Fatalf("sync %+v, want 1 imported and 4 rejected", res)
	}
	sum, err := store.TotalBySession("d")
	if err != nil || sum.TotalInputTokens != 10 {
		t.Fatalf("totals %+v %v", sum, err)
	}
}

func TestSyncKimiCode_StaysInsideHome(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "kimi-home")
	outside := filepath.Join(base, "outside")
	writeFile(t, filepath.Join(outside, "wire.jsonl"), kcMain)
	writeFile(t, kcWire(outside, "b", "ses_out", "main"), kcMain)
	mk := func(p string) {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := func(target, at string) {
		mk(filepath.Dir(at))
		if err := os.Symlink(target, at); err != nil {
			t.Fatal(err)
		}
	}
	// wire.jsonl is a link out.
	link(filepath.Join(outside, "wire.jsonl"), kcWire(home, "wd_a_000000000001", "ses_file", "main"))
	// The agent dir is a link out.
	link(filepath.Join(outside, "sessions", "b", "ses_out", "agents", "main"), filepath.Join(home, "sessions", "wd_a_000000000001", "ses_agent", "agents", "main"))
	// The session dir is a link out.
	link(filepath.Join(outside, "sessions", "b", "ses_out"), filepath.Join(home, "sessions", "wd_a_000000000001", "ses_dir"))
	// A bucket is a link out.
	link(filepath.Join(outside, "sessions", "b"), filepath.Join(home, "sessions", "wd_link_000000000002"))
	// A FIFO named wire.jsonl must not block the sync.
	fifo := kcWire(home, "wd_a_000000000001", "ses_fifo", "main")
	mk(filepath.Dir(fifo))
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatal(err)
	}
	// A directory named wire.jsonl.
	mk(kcWire(home, "wd_a_000000000001", "ses_isdir", "main"))

	store := testStore(t)
	var sessions []costs.KimiCodeSession
	for _, id := range []string{"ses_file", "ses_agent", "ses_dir", "ses_out", "ses_fifo", "ses_isdir", "..", "../outside", "a/b", ""} {
		sessions = append(sessions, costs.KimiCodeSession{InstanceID: "i-" + id, SessionID: id})
	}
	done := make(chan costs.SyncResult, 1)
	go func() { done <- kcSync(t, store, home, sessions, 0) }()
	select {
	case res := <-done:
		if res.EventsImported != 0 {
			t.Fatalf("read outside the Kimi Code home: %+v", res)
		}
		// The FIFO and the directory are refused as not regular files.
		notRegular := 0
		for _, e := range res.Errors {
			if strings.Contains(e, "not a regular file") {
				notRegular++
			}
		}
		if notRegular != 2 {
			t.Fatalf("errors %q, want the FIFO and the directory refused as not regular", res.Errors)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("sync blocked (FIFO opened without O_NONBLOCK?)")
	}
}

func TestSyncKimiCode_RefusesRelativeHome(t *testing.T) {
	store := testStore(t)
	res := kcSync(t, store, "relative/kimi-code", []costs.KimiCodeSession{{InstanceID: "d", SessionID: kcSID}}, 0)
	if len(res.Errors) != 1 || !strings.Contains(res.Errors[0], "not absolute") || res.SessionsScanned != 0 {
		t.Fatalf("relative home: %+v", res)
	}
}

func TestStoreKimiCodeSessions_FromInstances(t *testing.T) {
	store := testStore(t)
	now := time.Now().Unix()
	rows := []struct{ id, tool, toolData string }{
		{"k1", "kimi", `{"kimi_session_id":"` + kcSID + `"}`},
		{"k2", "kimi", `{}`},
		{"k3", "kimi", `not json`},
		{"c1", "claude", `{"kimi_session_id":"wrong-tool"}`},
	}
	for _, r := range rows {
		if _, err := store.DB().Exec(`INSERT INTO instances (id, title, project_path, tool, tool_data, created_at) VALUES (?, ?, '/p/x', ?, ?, ?)`,
			r.id, r.id, r.tool, r.toolData, now); err != nil {
			t.Fatal(err)
		}
	}
	got, err := store.KimiCodeSessions()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != (costs.KimiCodeSession{InstanceID: "k1", SessionID: kcSID, ProjectPath: "/p/x"}) {
		t.Fatalf("kimi sessions %+v", got)
	}
}

func TestRunBackgroundSync_ReadsKimiCodeSessions(t *testing.T) {
	home := t.TempDir()
	writeFile(t, kcWire(home, "wd_repo_0123456789ab", kcSID, "main"), kcMain)
	// A second bound session whose wire file cannot be read: it must not
	// hold back the sync cursor of the other harnesses.
	if err := os.MkdirAll(kcWire(home, "wd_repo_0123456789ab", "ses_bad", "main"), 0o755); err != nil {
		t.Fatal(err)
	}
	store := testStore(t)
	for _, r := range [][2]string{{"deck-kimi", kcSID}, {"deck-bad", "ses_bad"}} {
		if _, err := store.DB().Exec(`INSERT INTO instances (id, title, project_path, tool, tool_data, created_at) VALUES (?, 'k', '/p', 'kimi', ?, ?)`,
			r[0], `{"kimi_session_id":"`+r[1]+`"}`, time.Now().Unix()); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		costs.RunBackgroundSync(ctx, store, costs.NewPricer(costs.PricerConfig{}),
			func() []costs.ClaudeRoot { return nil }, func() string { return home },
			time.Millisecond, time.Hour, 48*time.Hour)
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		sum, err := store.TotalBySession("deck-kimi")
		if err == nil && sum.EventCount == 2 && !store.LastSync().IsZero() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("background sync recorded %v %+v, last sync %v", err, sum, store.LastSync())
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

func TestSyncKimiCode_ScansBucketsForEverySession(t *testing.T) {
	home := t.TempDir()
	writeFile(t, kcWire(home, "wd_a_000000000001", "ses_one", "main"), kcMain)
	writeFile(t, kcWire(home, "wm_5d1c0f4e-2b7a-4c1e-9f00-0123456789ab", "ses_two", "main"), kcSub)
	store := testStore(t)
	res := kcSync(t, store, home, []costs.KimiCodeSession{
		{InstanceID: "d1", SessionID: "ses_one"},
		{InstanceID: "d2", SessionID: "ses_two"},
	}, 0)
	if res.SessionsScanned != 2 || res.EventsImported != 3 {
		t.Fatalf("sync %+v, want both sessions found by the bucket scan", res)
	}
}
