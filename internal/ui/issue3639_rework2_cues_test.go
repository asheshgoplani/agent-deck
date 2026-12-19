package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Second rework of #3639: the one-line cards keep the ⑂ when the title is
// too long for the row, and the detached live view of a remote fork names
// its origin, as the local one does.

const issue3639LongTitle = "a fork with a very long ordinary title that runs far past the edge of any sidebar row"

// issue3639AssertWithin fails when any line of s is wider than width cells.
func issue3639AssertWithin(t *testing.T, what, s string, width int) {
	t.Helper()
	for _, line := range strings.Split(s, "\n") {
		if w := cellWidth(line); w > width {
			t.Fatalf("%s line is %d cells, want <= %d:\n%q", what, w, width, line)
		}
	}
}

func TestIssue3639_EmbeddedOneLineCardLongTitleKeepsForkCue(t *testing.T) {
	for _, selected := range []bool{false, true} {
		h, origin, fork, _ := issue3639Home(t)
		fork.Title = issue3639LongTitle
		h.rebuildFlatItems()
		h.embeddedLayout = true
		h.sidebarDensity = session.SidebarDensityMinimal
		if selected {
			issue3639Select(t, h, fork.ID)
		} else {
			issue3639Select(t, h, origin.ID)
		}
		rows := ansi.Strip(issue3639EmbeddedRows(h))
		issue3639AssertWithin(t, "local one-line card", rows, 60)
		var forkRow string
		for _, line := range strings.Split(rows, "\n") {
			if strings.Contains(line, "a fork with") {
				forkRow = line
			}
		}
		if !strings.Contains(forkRow, forkGlyph) {
			t.Fatalf("selected=%t: long-title one-line fork card lost %s:\n%s", selected, forkGlyph, rows)
		}
	}
}

func TestIssue3639_RemoteOneLineCardLongTitleKeepsForkCue(t *testing.T) {
	fork := issue3639RemoteFork
	fork.Title = issue3639LongTitle
	for _, selected := range []bool{false, true} {
		h := issue3639RemoteHome(t, []session.RemoteSessionInfo{issue3639RemoteOrigin, fork})
		h.embeddedLayout = true
		h.sidebarDensity = session.SidebarDensityMinimal
		row := issue3639RemoteRow(h, fork, selected)
		issue3639AssertWithin(t, "remote one-line card", row, 80)
		if !strings.Contains(row, forkGlyph) {
			t.Fatalf("selected=%t: long-title one-line remote fork card lost %s:\n%s", selected, forkGlyph, row)
		}
	}
}

func TestIssue3639_RemoteDetachedLivePreviewNamesOrigin(t *testing.T) {
	h := issue3639RemoteHome(t, []session.RemoteSessionInfo{issue3639RemoteOrigin, issue3639RemoteFork})
	h.embeddedLayout = true
	fork := issue3639RemoteFork
	fork.RemoteName = "lab"
	fork.Status = string(session.StatusRunning)
	origin := issue3639RemoteOrigin
	origin.RemoteName = "lab"
	origin.Status = string(session.StatusRunning)
	h.flatItems = []session.Item{
		{Type: session.ItemTypeRemoteSession, RemoteName: "lab", RemoteSession: &fork},
		{Type: session.ItemTypeRemoteSession, RemoteName: "lab", RemoteSession: &origin},
	}
	h.cursor = 0
	h.previewCacheMu.Lock()
	h.previewCache[remotePreviewCacheKey("lab", fork.ID)] = "line one\nline two"
	h.previewCache[remotePreviewCacheKey("lab", origin.ID)] = "plain"
	h.previewCacheMu.Unlock()

	p := ansi.Strip(h.renderPreviewPane(100, 30))
	if !strings.Contains(p, "fork of remote base") {
		t.Fatalf("detached remote live preview lacks the origin:\n%s", p)
	}
	if !strings.Contains(p, "line one") {
		t.Fatalf("detached remote live preview lost the terminal:\n%s", p)
	}
	if n := strings.Count(p, "\n") + 1; n > 30 {
		t.Fatalf("detached remote live preview is %d lines, want <= 30", n)
	}
	issue3639AssertWithin(t, "detached remote live preview", p, 100)

	// A remote session that is not a fork keeps the whole pane.
	h.cursor = 1
	if p := ansi.Strip(h.renderPreviewPane(100, 30)); strings.Contains(p, "fork of") {
		t.Fatalf("non-fork detached remote preview names an origin:\n%s", p)
	}
}
