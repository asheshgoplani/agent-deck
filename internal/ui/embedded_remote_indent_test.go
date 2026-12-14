package ui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/charmbracelet/x/ansi"
)

func TestEmbeddedRemoteSessionsIndentBelowGroup(t *testing.T) {
	setIsolatedAgentDeckDir(t)
	for _, density := range []string{session.SidebarDensityMinimal, session.SidebarDensityCompact, session.SidebarDensityFull, session.SidebarDensityAuto} {
		for _, compact := range []bool{false, true} {
			for _, focus := range []string{"normal", "selected", "embedded"} {
				for _, group := range []string{"work", "work/api", "work/api/backend"} {
					t.Run(fmt.Sprintf("%s/compact=%t/%s/%s", density, compact, focus, group), func(t *testing.T) {
						home := NewHome()
						home.embeddedLayout = true
						home.compactSidebar = compact
						home.sidebarDensity = density
						home.width, home.height = 200, 80
						home.remoteFetchedAt = map[string]time.Time{"dev": time.Now()}
						rows := buildRemoteFlatItemsWithGroups("dev", []session.RemoteSessionInfo{
							{ID: "parent", Title: "parent-session", Tool: "pi", Status: "waiting", Group: group},
							{ID: "child", Title: "child-session", Tool: "pi", Status: "waiting", Group: group, ParentSessionID: "parent"},
						}, nil, nil, []string{group})
						home.flatItems = rows
						if focus == "embedded" {
							home.embeddedMode = true
							home.insertModeRemoteName = "dev"
							home.insertModeRemoteID = "parent"
						}

						var groupLine, parentLine, childLine string
						for _, item := range rows {
							var b strings.Builder
							switch item.Type {
							case session.ItemTypeRemoteGroup:
								if remoteGroupPathFromItem(item) == group {
									home.renderRemoteGroupItemSuffix(&b, item, focus == "selected", 80, "")
									groupLine = ansi.Strip(b.String())
								}
							case session.ItemTypeRemoteSession:
								home.renderRemoteSessionItemAtWidth(&b, item, focus == "selected", 80)
								lines := strings.Split(strings.TrimSuffix(ansi.Strip(b.String()), "\n"), "\n")
								if got, want := len(lines), home.sidebarItemRenderHeightAtWidth(item, 80); got != want {
									t.Fatalf("rendered height = %d, measured %d", got, want)
								}
								if item.RemoteSession.ID == "parent" {
									parentLine = lines[0]
								} else {
									childLine = lines[0]
								}
							}
						}
						groupColumn := strings.Index(groupLine, "▾")
						parentColumn := strings.Index(parentLine, "◐")
						childColumn := strings.Index(childLine, "◐")
						if groupColumn < 0 || parentColumn < 0 || childColumn < 0 {
							t.Fatalf("missing row markers:\ngroup: %q\nparent: %q\nchild: %q", groupLine, parentLine, childLine)
						}
						// The focus marker occupies the same two cells as its blank gutter.
						// Measure display cells, not byte offsets, after removing ANSI styles.
						groupColumn = ansi.StringWidth(groupLine[:groupColumn])
						parentColumn = ansi.StringWidth(parentLine[:parentColumn])
						childColumn = ansi.StringWidth(childLine[:childColumn])
						if got := parentColumn - groupColumn; got != 2 {
							t.Errorf("session is %d columns below group, want 2:\ngroup: %q\nparent: %q", got, groupLine, parentLine)
						}
						if got := childColumn - parentColumn; got != 2 {
							t.Errorf("child is %d columns below parent, want 2:\nparent: %q\nchild: %q", got, parentLine, childLine)
						}
					})
				}
			}
		}
	}
}

func TestEmbeddedRemoteFlatSidebarKeepsBaselineIndent(t *testing.T) {
	setIsolatedAgentDeckDir(t)
	home := NewHome()
	home.embeddedLayout = true
	home.sidebarDensity = session.SidebarDensityMinimal
	home.remoteFetchedAt = map[string]time.Time{"dev": time.Now()}
	rows := flattenSidebarItems(buildRemoteFlatItemsWithGroups("dev", []session.RemoteSessionInfo{
		{ID: "flat", Title: "flat-session", Tool: "pi", Status: "waiting", Group: "work/api"},
	}, nil, nil, []string{"work/api"}))
	if len(rows) != 1 || rows[0].Level != 0 {
		t.Fatalf("flat rows = %+v, want one level-0 session", rows)
	}
	var b strings.Builder
	home.renderRemoteSessionItemAtWidth(&b, rows[0], false, 80)
	line := ansi.Strip(b.String())
	if !strings.HasPrefix(line, "  ◐ ") || !strings.Contains(line, "flat-session") {
		t.Fatalf("flat sidebar baseline changed: %q", line)
	}
}
