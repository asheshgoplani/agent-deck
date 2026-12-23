package links

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/sqliteuri"
	"github.com/asheshgoplani/agent-deck/internal/testutil"
)

// perfScan10MBBase is the slice's budget: a cold scan of a 10 MB Claude
// transcript under 200 ms (scaled by PERF_BUDGET_MULTIPLIER on CI).
const perfScan10MBBase = 200 * time.Millisecond

// writeBigClaudeTranscript writes a Claude-shaped transcript of at least
// size bytes: mostly assistant text and tool results, with a PR link every
// 500 records and a failed tool result every 200.
func writeBigClaudeTranscript(t testing.TB, size int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "big.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	filler := strings.Repeat("lorem ipsum dolor sit amet ", 30)
	written := 0
	for i := 0; written < size; i++ {
		var line string
		switch {
		case i%500 == 0:
			line = fmt.Sprintf(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t%d","content":"https://github.com/acme/widgets/pull/%d","is_error":false}]},"uuid":"u%d","timestamp":"2026-12-01T10:00:00.000Z","sessionId":"s"}`, i, i+1, i)
		case i%200 == 0:
			line = fmt.Sprintf(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t%d","content":"%s","is_error":true}]},"uuid":"u%d","timestamp":"2026-12-01T10:00:00.000Z","sessionId":"s"}`, i, filler, i)
		case i%2 == 0:
			line = fmt.Sprintf(`{"type":"assistant","message":{"id":"m%d","role":"assistant","model":"claude-opus","content":[{"type":"text","text":"%s"}],"usage":{"input_tokens":10,"output_tokens":5}},"uuid":"a%d","timestamp":"2026-12-01T10:00:00.000Z","sessionId":"s"}`, i, filler, i)
		default:
			line = fmt.Sprintf(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t%d","content":"%s","is_error":false}]},"uuid":"u%d","timestamp":"2026-12-01T10:00:00.000Z","sessionId":"s"}`, i, filler, i)
		}
		n, err := f.WriteString(line + "\n")
		if err != nil {
			t.Fatal(err)
		}
		written += n
	}
	return path
}

func resetScanState(t testing.TB, db *sql.DB) {
	t.Helper()
	for _, table := range []string{"obs_session_link", "obs_session_error", "obs_scan_cursor"} {
		if _, err := db.Exec("DELETE FROM " + table); err != nil { // #nosec G202 -- fixed table names in a test
			t.Fatal(err)
		}
	}
}

// TestPerf_Scan10MBTranscript gates a cold scan (cursor at 0) of a 10 MB
// transcript.
func TestPerf_Scan10MBTranscript(t *testing.T) {
	testutil.SkipIfShort(t)
	db := openTestDB(t)
	path := writeBigClaudeTranscript(t, 10<<20)
	s := Session{ID: "big", Tool: "claude", TranscriptPath: path}
	budget := time.Duration(float64(perfScan10MBBase) * testutil.BudgetMultiplier(t))

	var nl, ne int
	got := testutil.TrimmedMeanWithSetup(
		func() { resetScanState(t, db) },
		func() {
			var err error
			nl, ne, err = Scan(context.Background(), db, rootsOf(s), s)
			if err != nil {
				t.Fatalf("Scan: %v", err)
			}
		},
	)
	if nl == 0 || ne == 0 {
		t.Fatalf("scan found %d links and %d errors: the fixture was not read", nl, ne)
	}
	if got > budget {
		t.Fatalf("scan of 10 MB transcript trimmed mean = %v, budget = %v", got, budget)
	}
	t.Logf("scan of 10 MB transcript trimmed mean = %v (budget = %v, %d links, %d errors)", got, budget, nl, ne)
}

func BenchmarkScan10MBTranscript(b *testing.B) {
	db, err := sql.Open("sqlite", sqliteuri.File(filepath.Join(b.TempDir(), "trace.db"))+"?_pragma=busy_timeout(5000)")
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := EnsureSchema(db); err != nil {
		b.Fatal(err)
	}
	s := Session{ID: "big", Tool: "claude", TranscriptPath: writeBigClaudeTranscript(b, 10<<20)}
	b.SetBytes(10 << 20)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		resetScanState(b, db)
		b.StartTimer()
		if _, _, err := Scan(context.Background(), db, rootsOf(s), s); err != nil {
			b.Fatal(err)
		}
	}
}
