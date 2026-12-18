package ui

import (
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

func TestReview3639SnapshotAndRemoteFallbackCleanLabels(t *testing.T) {
	h, origin, fork, _ := issue3639Home(t)
	origin.Title = "base\u202e title\u0085"
	h.refreshSessionRenderSnapshot(nil)
	if got, want := h.forkOriginLine(fork), forkGlyph+" fork of base title"; got != want {
		t.Fatalf("origin from published snapshot = %q, want %q", got, want)
	}
	group := h.groupTree.Groups["lab"]
	if got := h.renderGroupPreview(group, 100, 30); !strings.Contains(got, "base title") {
		t.Fatalf("group member lost its cleaned snapshot title: %q", got)
	}
	issue3639AssertNoControls(t, "group snapshot", h.renderGroupPreview(group, 100, 30))

	rh := issue3639RemoteHome(t, nil)
	remoteFork := issue3639RemoteFork
	remoteFork.ForkedFrom = session.LenientString("sample\u202e-1234567")
	if got, want := rh.remoteForkOriginLine("lab", &remoteFork), forkGlyph+" fork of sample-…"; got != want {
		t.Fatalf("filtered width-limited remote ID = %q, want %q", got, want)
	}
}

func TestReview3639BadgeCacheTracksThemeAndProfile(t *testing.T) {
	oldProfile := lipgloss.ColorProfile()
	t.Cleanup(func() {
		lipgloss.SetColorProfile(oldProfile)
		InitTheme("dark")
	})
	for _, theme := range []string{"dark", "light", "dark"} {
		InitTheme(theme)
		for _, profile := range []termenv.Profile{termenv.TrueColor, termenv.Ascii} {
			lipgloss.SetColorProfile(profile)
			c := currentForkBadges()
			if want := SessionStatusSelStyle.Render(" " + forkGlyph); want != c.sel.text || want != c.sel.arg {
				t.Errorf("theme %q, profile %v selected = %q, want %q", theme, profile, c.sel.text, want)
			}
			if want := DimStyle.Render(" " + forkGlyph); want != c.dim.text || want != c.dim.arg {
				t.Errorf("theme %q, profile %v dim = %q, want %q", theme, profile, c.dim.text, want)
			}
			if want := lipgloss.NewStyle().Foreground(ColorYellow).Bold(true).Render(" " + forkGlyph); want != c.linked.text || want != c.linked.arg {
				t.Errorf("theme %q, profile %v linked = %q, want %q", theme, profile, c.linked.text, want)
			}
		}
	}
}
