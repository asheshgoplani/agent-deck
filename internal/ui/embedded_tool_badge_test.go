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

// The badge preference must answer identically on every row flavour. The
// embedded local row used to lowercase the tool before asking, so a tool name
// with a non-ASCII case mapping (U+0130 folds to "i") could hide its badge on
// one layout and show it on another.
func TestEmbeddedDefaultToolBadgeCaseParityAcrossLayouts(t *testing.T) {
	cases := []struct{ defaultTool, tool string }{
		{"pi", "p\u0130"},
		{"p\u0130", "pi"},
		{"pi", "Pi"},
		{"", "Claude"},
		{"codex", "CODEX"},
	}
	for _, hide := range []bool{true, false} {
		for _, c := range cases {
			t.Run(fmt.Sprintf("default=%q/tool=%q/hide=%t", c.defaultTool, c.tool, hide), func(t *testing.T) {
				writeBadgeConfig(t, fmt.Sprintf("default_tool = %q\n[display]\nhide_default_tool_badge = %t\n[ui]\nembedded_terminal = true\nsidebar_density = \"minimal\"\n", c.defaultTool, hide))
				effective := c.defaultTool
				if effective == "" {
					effective = "claude"
				}
				wantBadge := !hide || !strings.EqualFold(c.tool, effective)

				classic := NewHome()
				classic.width, classic.height = 240, 40
				classic.embeddedLayout = false

				embedded := NewHome()
				embedded.width, embedded.height = 240, 40
				embedded.embeddedLayout = true
				embedded.sidebarDensity = session.SidebarDensityMinimal

				// Classic rows print the tool name; embedded cards print its icon.
				for _, layout := range []struct {
					name   string
					home   *Home
					marker func(string) string
				}{
					{"classic", classic, func(string) string { return strings.ToLower(c.tool) }},
					{"embedded", embedded, sidebarToolIcon},
				} {
					for _, remote := range []bool{false, true} {
						row := strings.ToLower(localBadgeRow(layout.home, c.tool))
						if remote {
							row = strings.ToLower(remoteBadgeRow(layout.home, c.tool))
						}
						if got := strings.Contains(row, layout.marker(c.tool)); got != wantBadge {
							t.Fatalf("%s/remote=%t: badge present=%t, want %t: %q", layout.name, remote, got, wantBadge, row)
						}
					}
				}
			})
		}
	}
}
