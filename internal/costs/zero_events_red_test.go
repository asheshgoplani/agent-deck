package costs_test

// Red tests for "agent-deck costs summary shows $0.00 (0 events)". Each one
// failed before the fix (the sync test now runs the production
// SyncAllTranscripts path that replaced the old per-session sync):
//
//  1. `costs sync` looked for transcripts only under ~/.claude/projects, but
//     every account slot keeps its transcripts in ~/.claude-<slot>/projects
//     (CLAUDE_CONFIG_DIR), so it found none.
//  2. The Stop hook writes cost-events/*.json whether or not a TUI or web
//     server runs; the watcher only read files it got an fsnotify event for
//     while running, so files written while it was down stayed forever.
//  3. Current models (claude-opus-5-5, ...) had no price, so every turn
//     would have shown as $0.00.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/costs"
)

const slotTranscript = `{"type":"user","message":{"role":"user","content":"hi"},"uuid":"u1","timestamp":"2026-12-01T10:00:00Z","sessionId":"22222222-2222-4222-8222-222222222222","cwd":"/home/x/work/proj"}
{"type":"assistant","message":{"id":"msg_A","role":"assistant","model":"claude-opus-5-5","content":[{"type":"thinking","thinking":""}],"usage":{"input_tokens":10,"output_tokens":200,"cache_read_input_tokens":5000,"cache_creation_input_tokens":300}},"uuid":"a1","timestamp":"2026-12-01T10:00:01Z","sessionId":"22222222-2222-4222-8222-222222222222","cwd":"/home/x/work/proj"}
{"type":"assistant","message":{"id":"msg_A","role":"assistant","model":"claude-opus-5-5","content":[{"type":"text","text":"done"}],"usage":{"input_tokens":10,"output_tokens":200,"cache_read_input_tokens":5000,"cache_creation_input_tokens":300}},"uuid":"a2","timestamp":"2026-12-01T10:00:01Z","sessionId":"22222222-2222-4222-8222-222222222222","cwd":"/home/x/work/proj"}
{"type":"assistant","message":{"id":"msg_B","role":"assistant","model":"claude-opus-5-5","content":[{"type":"text","text":"more"}],"usage":{"input_tokens":4,"output_tokens":40,"cache_read_input_tokens":5300,"cache_creation_input_tokens":60}},"uuid":"a3","timestamp":"2026-12-01T10:00:09Z","sessionId":"22222222-2222-4222-8222-222222222222","cwd":"/home/x/work/proj"}
`

func TestRedZeroEvents_SyncFindsAccountSlotTranscripts(t *testing.T) {
	home := t.TempDir()
	slot := filepath.Join(home, ".claude-work")
	const sid = "22222222-2222-4222-8222-222222222222"
	proj := filepath.Join(slot, "projects", "-home-x-work-proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, sid+".jsonl"), []byte(slotTranscript), 0o644); err != nil {
		t.Fatal(err)
	}
	store := testStore(t)
	// `costs sync` passes the configured config dirs (CLAUDE_CONFIG_DIR and
	// the slots); the slot dir is found even when only HOME is given.
	roots := costs.DiscoverClaudeRoots(home, nil)
	res := costs.SyncAllTranscripts(context.Background(), store, costs.NewPricer(costs.PricerConfig{}), roots,
		costs.SyncAllOptions{Instances: map[string]string{sid: "deck-1"}})
	if res.EventsImported != 2 {
		t.Fatalf("sync of a ~/.claude-<slot> transcript imported %d messages, want 2 (%+v)", res.EventsImported, res)
	}
	sum, err := store.TotalBySession("deck-1")
	if err != nil || sum.TotalOutputTokens != 240 || sum.TotalCacheReadTokens != 10300 {
		t.Fatalf("totals %v %+v", err, sum)
	}
}

func TestRedZeroEvents_WatcherReadsFilesWrittenWhileDown(t *testing.T) {
	dir := t.TempDir()
	// The hook wrote this while no deck process ran.
	data, _ := json.Marshal(costs.RawCostEvent{InstanceID: "inst-9", Model: "claude-opus-5-5", InputTokens: 7, OutputTokens: 3, Timestamp: time.Now().UnixNano()})
	orphan := filepath.Join(dir, "inst-9_1.json")
	if err := os.WriteFile(orphan, data, 0o600); err != nil {
		t.Fatal(err)
	}
	w, err := costs.NewCostEventWatcher(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Stop()
	go w.Start()
	select {
	case ev := <-w.EventCh():
		if ev.InstanceID != "inst-9" || ev.InputTokens != 7 {
			t.Fatalf("event %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a cost event file written before the watcher started was never read")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(orphan); os.IsNotExist(err) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("drained file was left on disk")
}

func TestRedZeroEvents_CurrentModelsArePriced(t *testing.T) {
	p := costs.NewPricer(costs.PricerConfig{})
	for _, m := range []string{"claude-opus-5-6", "claude-opus-5-5", "claude-sonnet-5-6", "claude-sonnet-5-5", "claude-haiku-5-5", "claude-fable-5-2"} {
		if c := p.ComputeCost(m, 1_000_000, 1_000_000, 1_000_000, 1_000_000); c <= 0 {
			t.Errorf("%s: estimated cost %d, want > 0", m, c)
		}
	}
	// Opus 5.5: $4 in + $20 out + $0.20 cache read + $5 cache write per MTok.
	if got := p.ComputeCost("claude-opus-5-5", 1_000_000, 1_000_000, 1_000_000, 1_000_000); got != 29_200_000 {
		t.Errorf("opus 5.5 = %d microdollars, want 29200000", got)
	}
}
