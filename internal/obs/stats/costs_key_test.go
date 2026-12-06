package stats_test

import (
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
)

// Release QA 1.16.44: `stats costs` cut a long project key at its end, so
// projects under one long parent all printed as the same
// "/home/.../release-...-20..." prefix. The key must keep its tail (the
// project's own name) and shorten the home dir to ~, like `costs projects`.
func TestCostsProjectKeysStayDistinct(t *testing.T) {
	home := "/home/qa-user"
	t.Setenv("HOME", home)
	long := "/srv/agent-deck-work/release-11644-20261206/sandbox/stats-obs-main/home/proj/"
	group := func(key string) stats.CostGroup {
		return stats.CostGroup{Key: key, Sessions: 1}
	}
	r := &stats.Report{Costs: stats.CostBreakdown{
		ByProject: []stats.CostGroup{group(long + "alpha"), group(long + "beta"), group(home + "/proj/gamma")},
		ByAccount: []stats.CostGroup{},
		ByTool:    []stats.CostGroup{},
	}}
	for _, f := range []stats.Format{stats.FormatText, stats.FormatMarkdown} {
		out := render(t, r, "costs", f)
		section := out[strings.Index(out, "By project"):strings.Index(out, "By account")]
		for _, want := range []string{"proj/alpha", "proj/beta", "~/proj/gamma"} {
			if !strings.Contains(section, want) {
				t.Errorf("format %v: project key %q not shown, keys cut so projects look alike:\n%s", f, want, section)
			}
		}
		for _, line := range strings.Split(section, "\n") {
			if strings.Contains(line, long) {
				t.Errorf("format %v: long key printed whole (want it shortened to 48 columns): %q", f, line)
			}
		}
	}
}
