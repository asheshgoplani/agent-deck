package ui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func TestEmbeddedDefaultToolBadge(t *testing.T) {
	for _, defaultTool := range []string{"", "pi", "codex"} {
		for _, hide := range []bool{false, true} {
			for _, tool := range []string{"claude", "pi", "Pi", "codex"} {
				for _, remote := range []bool{false, true} {
					for _, density := range []string{session.SidebarDensityMinimal, session.SidebarDensityCompact, session.SidebarDensityFull} {
						t.Run(fmt.Sprintf("default=%s/hide=%t/tool=%s/remote=%t/%s", defaultTool, hide, tool, remote, density), func(t *testing.T) {
							writeBadgeConfig(t, fmt.Sprintf("default_tool = %q\n[display]\nhide_default_tool_badge = %t\n[ui]\nembedded_terminal = true\nsidebar_density = %q\n", defaultTool, hide, density))
							home := NewHome()
							home.width, home.height = 240, 40
							row := localBadgeRow(home, tool)
							if remote {
								row = remoteBadgeRow(home, tool)
							}
							effectiveDefault := defaultTool
							if effectiveDefault == "" {
								effectiveDefault = "claude"
							}
							wantBadge := density != session.SidebarDensityMinimal || !hide || !strings.EqualFold(tool, effectiveDefault)
							marker := strings.ToLower(tool)
							if density == session.SidebarDensityMinimal {
								marker = sidebarToolIcon(tool)
							}
							if got := strings.Contains(row, marker); got != wantBadge {
								t.Errorf("badge %q present=%t, want %t: %q", marker, got, wantBadge, row)
							}
							title := "row-title"
							if remote {
								title = "remote-title"
							}
							if !strings.Contains(row, title) || !strings.Contains(row, "○") {
								t.Errorf("badge preference changed title or status: %q", row)
							}
						})
					}
				}
			}
		}
	}
}
