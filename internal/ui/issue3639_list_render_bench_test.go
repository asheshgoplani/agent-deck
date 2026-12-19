package ui

import (
	"fmt"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3639: the fork cue must not cost the list frame extra allocations.
// 500 sessions, two in three forks, rendered into a 58x38 list viewport, in
// the classic and the embedded layout, with ASCII and with CJK/emoji
// titles. Only issue3639BenchMarkFork touches the fork field, so this file
// runs on main with that one helper made a no-op, for a before/after table.

var issue3639BenchTitleSets = map[string][]string{
	"ascii": {"fix login page", "refactor storage", "deploy staging", "write docs", "triage issues"},
	"unicode": {
		"修复登录页面的错误", "日本語のタイトル テスト", "한국어 세션 제목", "🚀 deploy rocket",
		"👩\u200d💻 refactor 👍🏽", "🇯🇵 release 1\ufe0f\u20e3", "café résumé", "مرحبا بالعالم",
	},
}

func issue3639BuildListHome(titles []string, embedded bool) *Home {
	const n = 500
	h := NewHome()
	h.width, h.height = 120, 40
	h.initialLoading = false
	h.embeddedLayout = embedded
	if embedded {
		h.sidebarDensity = session.SidebarDensityFull
	}
	instances := make([]*session.Instance, n)
	byID := make(map[string]*session.Instance, n)
	for i := range instances {
		inst := session.NewInstanceWithGroupAndTool(fmt.Sprintf("%s %d", titles[i%len(titles)], i), "/tmp/bench", "bench", "claude")
		inst.ID = fmt.Sprintf("bench-%04d", i)
		inst.Status = session.StatusIdle
		if i > 0 && i%3 != 0 {
			issue3639BenchMarkFork(inst, instances[(i-1)/2].ID)
		}
		instances[i] = inst
		byID[inst.ID] = inst
	}
	h.instancesMu.Lock()
	h.instances = instances
	h.instanceByID = byID
	h.instancesMu.Unlock()
	h.groupTree = session.NewGroupTree(instances)
	h.rebuildFlatItems()
	h.refreshSessionRenderSnapshot(nil)
	h.cursor = 3
	return h
}

func BenchmarkIssue3639ListRender(b *testing.B) {
	for _, layout := range []string{"classic", "embedded"} {
		for _, set := range []string{"ascii", "unicode"} {
			b.Run(layout+"/"+set, func(b *testing.B) {
				h := issue3639BuildListHome(issue3639BenchTitleSets[set], layout == "embedded")
				_ = h.renderSessionList(58, 38)
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					if h.renderSessionList(58, 38) == "" {
						b.Fatal("empty list")
					}
				}
			})
		}
	}
}
