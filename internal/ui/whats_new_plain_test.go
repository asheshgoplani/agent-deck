package ui

import (
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/reportloop"
)

// The TUI What's new dialog shows the same plain lines as the web/API: no
// backticks, no "**", and no "(thanks @x)", "(see New features)" or "(#123)".
// The data (reportloop.WhatsNew) keeps the raw text, so `agent-deck
// whats-new --json` is unchanged; only the dialog display is cleaned.
func TestWhatsNewDialogShowsPlainHighlights(t *testing.T) {
	raw := "**Needs me**: `agent-deck needs-me` lists sessions waiting on you (thanks @alice) (see New features) (#4321)."
	wn := &reportloop.WhatsNew{
		Versions: []reportloop.VersionNotes{{Version: "1.16.41", Highlights: []string{raw}}},
	}
	d := NewWhatsNewDialog()
	d.SetSize(160, 60)
	d.ShowNotes(wn)
	view := strings.Join(viewLines(d.View()), "\n")
	if !strings.Contains(view, "Needs me: agent-deck needs-me lists sessions waiting on you.") {
		t.Fatalf("dialog does not show the plain highlight:\n%s", view)
	}
	for _, bad := range []string{"`", "**", "@alice", "(see New features)", "#4321"} {
		if strings.Contains(view, bad) {
			t.Errorf("dialog still shows %q:\n%s", bad, view)
		}
	}
	if wn.Versions[0].Highlights[0] != raw {
		t.Errorf("display cleaning changed the data: %q", wn.Versions[0].Highlights[0])
	}
}
