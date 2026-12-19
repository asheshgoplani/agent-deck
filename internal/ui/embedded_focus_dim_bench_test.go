package ui

import (
	"fmt"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// BenchmarkEmbeddedSidebarRender measures the sidebar title+list for a 40-col
// pane, 35-line budget, 50 sessions in five groups (#3638 review baseline).
func BenchmarkEmbeddedSidebarRender(b *testing.B) {
	prev := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(prev)

	for _, density := range []string{session.SidebarDensityMinimal, session.SidebarDensityCompact, session.SidebarDensityFull} {
		for _, focused := range []bool{false, true} {
			b.Run(fmt.Sprintf("%s/focused=%v", density, focused), func(b *testing.B) {
				h := NewHome()
				h.width, h.height = 120, 40
				h.initialLoading = false
				h.embeddedLayout = true
				h.compactSidebar = true
				h.sidebarDensity = density
				h.storage = nil
				var insts []*session.Instance
				for i := 0; i < 50; i++ {
					in := session.NewInstanceWithTool(fmt.Sprintf("s%02d", i), "/tmp/x", "claude")
					in.GroupPath = fmt.Sprintf("g%d", i%5)
					insts = append(insts, in)
				}
				h.instancesMu.Lock()
				h.instances = insts
				h.instancesMu.Unlock()
				h.groupTree = session.NewGroupTree(insts)
				h.rebuildFlatItems()
				if focused {
					h.embeddedMode, h.insertMode = true, true
					h.insertModeSessionID = insts[3].ID
				}
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					_ = h.renderSidebarTitle("SESSIONS", 40)
					_ = h.renderSessionList(40, 35)
				}
			})
		}
	}
}
