package fleet_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/obs/fleet"
	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
)

// boxSnapshot is a small snapshot of one box: n sessions, each with 10
// input tokens today and 100 over 7 days, costing 1000 microdollars over 7
// days.
func boxSnapshot(box string, takenAt time.Time, n int, unsafe bool) *fleet.Snapshot {
	s := &fleet.Snapshot{Schema: fleet.SnapshotSchemaV1, Box: box, Profile: "default", TakenAt: takenAt}
	for i := 0; i < n; i++ {
		s.Sessions = append(s.Sessions, fleet.SnapshotSession{
			ID: fmt.Sprintf("%s-%d", box, i), Tool: "claude", Status: "running", Project: "~/src/api",
			Billing: stats.BillingEstimate,
			Usage: fleet.Usage{Known: true, Today: &fleet.Tokens{Input: 10, Events: 1},
				Last7: &fleet.Tokens{Input: 100, Events: 10, CostMicrodollars: 1000}},
		})
	}
	s.Totals = fleet.SnapshotTotals{Sessions: n, WithUsage: n,
		Usage: fleet.Usage{Known: n > 0, Today: &fleet.Tokens{Input: int64(10 * n), Events: int64(n)},
			Last7: &fleet.Tokens{Input: int64(100 * n), Events: int64(10 * n), CostMicrodollars: int64(1000 * n)}},
		ByStatus: []fleet.StatusCount{{Status: "running", Sessions: n}}}
	if unsafe {
		s.Security = &fleet.SnapshotSecurity{High: 1, Unsafe: []fleet.Signal{{Kind: "listen_port", Severity: "high", Change: "new",
			FirstSeen: takenAt.Add(-time.Hour), LastSeen: takenAt}}}
	}
	return s
}

func writeSnap(t *testing.T, dir, name string, s *fleet.Snapshot) {
	t.Helper()
	data, err := json.Marshal(s)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), data, 0o600))
}

// Three boxes: the local one, a fresh one with an unsafe signal and one
// 45 minutes old. The stale box is flagged, the unsafe signal is at the
// top, totals add up over every box, and a broken file is reported but does
// not fail the view.
func TestFleetMergeThreeBoxes(t *testing.T) {
	dir := t.TempDir()
	writeSnap(t, dir, "boxb.json", boxSnapshot("boxb", testNow.Add(-5*time.Minute), 2, true))
	writeSnap(t, dir, "boxc.json", boxSnapshot("boxc", testNow.Add(-45*time.Minute), 3, false))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "broken.json"), []byte("{not json"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("ignored"), 0o600))

	others, problems, err := fleet.LoadDir(dir)
	require.NoError(t, err)
	require.Len(t, others, 2)
	require.Len(t, problems, 1)
	require.Equal(t, "broken.json", problems[0].File)

	local := boxSnapshot("boxa", testNow.Add(-time.Minute), 1, false)
	v := fleet.Merge(local, others, problems, testNow, fleet.DefaultStaleAfter)
	require.Equal(t, fleet.ViewSchemaV1, v.Schema)
	require.Equal(t, int64(1800), v.StaleAfterSeconds)
	require.Len(t, v.Boxes, 3)
	// Unsafe box first.
	require.Equal(t, "boxb", v.Boxes[0].Box)
	require.Equal(t, 1, v.Boxes[0].HighSignals)
	byName := map[string]fleet.Box{}
	for _, b := range v.Boxes {
		byName[b.Box] = b
	}
	require.True(t, byName["boxa"].Local)
	require.False(t, byName["boxa"].Stale)
	require.False(t, byName["boxb"].Stale)
	require.True(t, byName["boxc"].Stale)
	require.Equal(t, int64(45*60), byName["boxc"].AgeSeconds)

	require.Len(t, v.Unsafe, 1)
	require.Equal(t, "boxb", v.Unsafe[0].Box)
	require.Equal(t, "listen_port", v.Unsafe[0].Kind)

	require.Equal(t, 3, v.Totals.Boxes)
	require.Equal(t, 1, v.Totals.StaleBoxes)
	require.Equal(t, 6, v.Totals.Sessions)
	require.True(t, v.Totals.Usage.Known)
	require.Equal(t, int64(60), v.Totals.Usage.Today.Input)
	require.Equal(t, int64(6000), v.Totals.Usage.Last7.CostMicrodollars)
	require.Len(t, v.Problems, 1)

	var text bytes.Buffer
	require.NoError(t, fleet.Render(&text, v, stats.FormatText))
	out := text.String()
	require.Contains(t, out, "UNSAFE")
	require.Less(t, strings.Index(out, "UNSAFE"), strings.Index(out, "boxa"), "unsafe block must head the view")
	require.Contains(t, out, "stale")
	require.Contains(t, out, "broken.json")

	var md bytes.Buffer
	require.NoError(t, fleet.Render(&md, v, stats.FormatMarkdown))
	require.Contains(t, md.String(), "| box |")

	var js bytes.Buffer
	require.NoError(t, fleet.Render(&js, v, stats.FormatJSON))
	var back fleet.View
	require.NoError(t, json.Unmarshal(js.Bytes(), &back))
	require.Equal(t, 3, back.Totals.Boxes)
}

// A box seen twice (an old fleet copy of this box, or two copies) counts
// once: the newest snapshot wins.
func TestFleetMergeDedupesNewestWins(t *testing.T) {
	old := boxSnapshot("boxa", testNow.Add(-2*time.Hour), 5, false)
	fresh := boxSnapshot("boxa", testNow.Add(-time.Minute), 1, false)
	v := fleet.Merge(fresh, []*fleet.Snapshot{old}, nil, testNow, fleet.DefaultStaleAfter)
	require.Len(t, v.Boxes, 1)
	require.Equal(t, 1, v.Boxes[0].Sessions)
	require.True(t, v.Boxes[0].Local)
	require.Equal(t, 0, v.Totals.StaleBoxes)

	v = fleet.Merge(nil, []*fleet.Snapshot{fresh, old}, nil, testNow, fleet.DefaultStaleAfter)
	require.Len(t, v.Boxes, 1)
	require.Equal(t, 1, v.Boxes[0].Sessions)
}

// Unknown usage on every box stays unknown in the totals (n/a, not 0).
func TestFleetTotalsUnknownStaysUnknown(t *testing.T) {
	a := boxSnapshot("boxa", testNow, 0, false)
	a.Totals.Usage = fleet.Usage{}
	v := fleet.Merge(a, nil, nil, testNow, fleet.DefaultStaleAfter)
	require.False(t, v.Totals.Usage.Known)
	require.Nil(t, v.Totals.Usage.Today)
	var text bytes.Buffer
	require.NoError(t, fleet.Render(&text, v, stats.FormatText))
	require.Contains(t, text.String(), "n/a")
}

// LoadDir reads only regular *.json files directly in dir: symlinks,
// directories and oversized files are skipped as problems.
func TestFleetLoadDirRefusesOddFiles(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "x.json")
	writeSnap(t, filepath.Dir(outside), "x.json", boxSnapshot("boxx", testNow, 1, false))
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "link.json")))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "sub.json"), 0o700))
	big := bytes.Repeat([]byte(" "), fleet.MaxSnapshotBytes+1)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "big.json"), big, 0o600))
	writeSnap(t, dir, "boxok.json", boxSnapshot("boxok", testNow, 1, false))

	snaps, problems, err := fleet.LoadDir(dir)
	require.NoError(t, err)
	require.Len(t, snaps, 1)
	require.Equal(t, "boxok", snaps[0].Box)
	var files []string
	for _, p := range problems {
		files = append(files, p.File)
	}
	require.ElementsMatch(t, []string{"link.json", "big.json"}, files)

	// A missing directory is an empty fleet, not an error.
	snaps, problems, err = fleet.LoadDir(filepath.Join(dir, "missing"))
	require.NoError(t, err)
	require.Empty(t, snaps)
	require.Empty(t, problems)
}

// Budget: 10 boxes x 200 sessions read, merged and rendered in < 1 s.
func TestFleetPerf10Boxes200Sessions(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 10; i++ {
		box := fmt.Sprintf("box%02d", i)
		writeSnap(t, dir, box+".json", boxSnapshot(box, testNow.Add(-time.Duration(i)*time.Minute), 200, i == 3))
	}
	start := time.Now()
	snaps, problems, err := fleet.LoadDir(dir)
	require.NoError(t, err)
	require.Empty(t, problems)
	v := fleet.Merge(nil, snaps, problems, testNow, fleet.DefaultStaleAfter)
	var buf bytes.Buffer
	require.NoError(t, fleet.Render(&buf, v, stats.FormatText))
	elapsed := time.Since(start)
	require.Equal(t, 2000, v.Totals.Sessions)
	budget := time.Second
	if m := os.Getenv("PERF_BUDGET_MULTIPLIER"); m != "" {
		var f float64
		if _, err := fmt.Sscanf(m, "%g", &f); err == nil && f > 0 {
			budget = time.Duration(float64(budget) * f)
		}
	}
	require.Lessf(t, elapsed, budget, "fleet view took %s", elapsed)
}

// A box whose high signal is older than the alert window (so not in the
// UNSAFE block) still sorts first and shows its high count.
func TestFleetStoredHighSignalSortsFirst(t *testing.T) {
	a := boxSnapshot("boxa", testNow, 1, false)
	b := boxSnapshot("boxb", testNow, 1, false)
	b.Security = &fleet.SnapshotSecurity{High: 2}
	v := fleet.Merge(nil, []*fleet.Snapshot{a, b}, nil, testNow, fleet.DefaultStaleAfter)
	require.Equal(t, "boxb", v.Boxes[0].Box)
	require.Equal(t, 2, v.Boxes[0].SecurityHigh)
	require.Equal(t, 0, v.Boxes[0].HighSignals)
	var text bytes.Buffer
	require.NoError(t, fleet.Render(&text, v, stats.FormatText))
	lines := strings.Split(text.String(), "\n")
	var row string
	for _, l := range lines {
		if strings.HasPrefix(l, "boxb") {
			row = l
		}
	}
	require.True(t, strings.HasSuffix(strings.TrimSpace(row), "2"), "high column: %q", row)

	// A new high signal still outranks a stored one.
	c := boxSnapshot("boxc", testNow, 1, true)
	v = fleet.Merge(nil, []*fleet.Snapshot{a, b, c}, nil, testNow, fleet.DefaultStaleAfter)
	require.Equal(t, []string{"boxc", "boxb", "boxa"}, []string{v.Boxes[0].Box, v.Boxes[1].Box, v.Boxes[2].Box})
}

// A snapshot dated in the future (box clock ahead, or a crafted file) is
// not fresh.
func TestFleetFutureSnapshotIsStale(t *testing.T) {
	ahead := boxSnapshot("boxa", testNow.Add(2*time.Hour), 1, false)
	near := boxSnapshot("boxb", testNow.Add(30*time.Second), 1, false)
	v := fleet.Merge(nil, []*fleet.Snapshot{ahead, near}, nil, testNow, fleet.DefaultStaleAfter)
	byName := map[string]fleet.Box{}
	for _, b := range v.Boxes {
		byName[b.Box] = b
	}
	require.True(t, byName["boxa"].Stale)
	require.False(t, byName["boxb"].Stale, "small clock skew is tolerated")
	require.Equal(t, 1, v.Totals.StaleBoxes)
}
