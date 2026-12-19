package ui

import (
	"fmt"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3639: the snapshot refresh cleans every title, so its cost must not
// grow with non-ASCII titles. Uses only Instance fields and Home methods that
// predate the rework, so the file can be copied onto older commits to compare.
func BenchmarkIssue3639ForkSnapshotUnicode(b *testing.B) {
	titles := []string{
		"修复登录页面的错误",
		"日本語のタイトル テスト",
		"한국어 세션 제목",
		"🚀 deploy rocket",
		"👩\u200d💻 refactor 👍🏽",
		"🇯🇵 release 1\ufe0f\u20e3",
		"café résumé",
		"مرحبا بالعالم",
	}
	const n = 500
	h := NewHome()
	h.width, h.height = 120, 40
	instances := make([]*session.Instance, n)
	for i := range instances {
		inst := &session.Instance{
			ID:     fmt.Sprintf("bench-%04d", i),
			Title:  fmt.Sprintf("%s %d", titles[i%len(titles)], i),
			Tool:   "claude",
			Status: session.StatusIdle,
		}
		// Two in three are forks of an earlier session.
		if i > 0 && i%3 != 0 {
			inst.ForkedFrom = instances[(i-1)/2].ID
		}
		instances[i] = inst
	}
	h.instances = instances
	h.refreshSessionRenderSnapshot(nil)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		h.refreshSessionRenderSnapshot(nil)
	}
}
