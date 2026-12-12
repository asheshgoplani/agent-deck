package stats_test

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
	"github.com/asheshgoplani/agent-deck/internal/obs/stats/statstest"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// FuzzStoredStringsNeverLeakSecrets plants a key-shaped token, between
// arbitrary stored text, in every string field stats reads from state.db,
// and checks that Build and Render never panic or fail and that the token
// reaches no view in any format.
func FuzzStoredStringsNeverLeakSecrets(f *testing.F) {
	for _, seed := range []string{"", "idle", "\x1b[2J", "a|b\nc", "‮", "key=", "-----BEGIN", "\x00", "work/sub/"} {
		f.Add(seed, seed)
	}
	path := filepath.Join(f.TempDir(), "state.db")
	if err := statstest.WriteFixture(path, statstest.FixtureOptions{WithHistory: true}); err != nil {
		f.Fatal(err)
	}
	rw, err := statedb.Open(path)
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { _ = rw.Close() })
	db := rw.DB()
	cols, ok, err := stats.DetectHistory(db)
	if err != nil || !ok {
		f.Fatalf("DetectHistory: ok=%v err=%v", ok, err)
	}
	//nolint:gosec // G201: column names come from DetectHistory's allow-list
	histQ := fmt.Sprintf(`INSERT INTO status_history (%s, %s, %s) VALUES ('s-gamma', ?, ?)`, cols.ID, cols.Status, cols.At)
	secrets := []string{
		"ghp_" + strings.Repeat("Q7w8E9r0T1", 3) + "y2U3i4",
		"sk-ant-api03-" + strings.Repeat("Mn4Bv5Cx6Z", 4),
	}
	f.Fuzz(func(t *testing.T, pre, post string) {
		v := pre + " " + secrets[len(pre)%2] + " " + post
		for _, q := range []string{
			`UPDATE instances SET title = ?1, tool = ?1, group_path = ?1, account = ?1, project_path = ?1, status = ?1,
				worktree_branch = ?1, auto_name_description = ?1 WHERE id = 's-gamma'`,
			`INSERT OR REPLACE INTO session_substates (id, substate, detail, changed_at, observed_at) VALUES ('s-gamma', ?1, '', 0, 0)`,
		} {
			if _, err := db.Exec(q, v); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.Exec(histQ, v, statstest.Now.Add(-time.Hour).UnixMilli()); err != nil {
			t.Fatal(err)
		}
		r, err := stats.Build(context.Background(), stats.Options{
			DB: db, Box: "box1", Profile: "default", Now: statstest.Now, Location: time.UTC,
		})
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		for _, view := range stats.ViewNames() {
			for _, format := range []stats.Format{stats.FormatText, stats.FormatMarkdown, stats.FormatJSON} {
				var buf bytes.Buffer
				if err := stats.Render(&buf, r, view, format); err != nil {
					t.Fatalf("Render %s/%v: %v", view, format, err)
				}
				for _, s := range secrets {
					if strings.Contains(buf.String(), s) {
						t.Fatalf("%s/%v output carries a planted secret for input %q / %q", view, format, pre, post)
					}
				}
			}
		}
	})
}
