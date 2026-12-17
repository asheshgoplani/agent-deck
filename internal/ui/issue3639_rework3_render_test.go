package ui

import (
	"regexp"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Third rework of #3639: titles are stored as main stores them, so every
// render path cleans at draw time. These probes put the raw sequences on
// the instance (as an older row or a direct assignment would) and on the
// paths rework2 had covered only through ingress cleaning.

// issue3639SGR is the renderer's own styling (lipgloss colour and reset),
// removed before the check. The probes carry no SGR of their own.
var issue3639SGR = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// issue3639AssertNoControls fails on ESC (other than the renderer's own
// styling), BEL, any C1 control or a bidi formatting character in s.
func issue3639AssertNoControls(t *testing.T, what, s string) {
	t.Helper()
	for _, r := range issue3639SGR.ReplaceAllString(s, "") {
		switch {
		case r == 0x1b, r == 0x07, r >= 0x80 && r <= 0x9f,
			r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r == 0x200e, r == 0x200f, r == 0x061c:
			t.Fatalf("%s carries control %U:\n%q", what, r, s)
		}
	}
}

// The switcher's fallback path (no render snapshot yet) drew inst.Title raw.
func TestIssue3639_SwitcherFallbackCleansTitle(t *testing.T) {
	a := session.NewInstanceWithTool("a", "/tmp/a", "claude")
	b := session.NewInstanceWithTool("b", "/tmp/b", "claude")
	a.Status, b.Status = session.StatusIdle, session.StatusIdle
	a.Title = issue3639Hostile
	b.Title = "x\u009b2J\u202eevil"
	b.Tool = "sh\x1b[2J"
	s := NewSessionSwitcher()
	if !s.Show(a.ID, []*session.Instance{a, b}, nil) {
		t.Fatal("switcher did not open")
	}
	s.SetSize(120, 40)
	view := s.View()
	issue3639AssertTerminalSafe(t, "switcher", view)
	issue3639AssertNoControls(t, "switcher", view)
	if !strings.Contains(view, "evilend") {
		t.Fatalf("switcher lost the title text:\n%s", view)
	}
}

// C1 and bidi controls in a title never reach the preview, the rows or the
// fork origin line.
func TestIssue3639_TitleC1AndBidiNeverDrawn(t *testing.T) {
	h, origin, fork, _ := issue3639Home(t)
	h.embeddedLayout = false
	origin.Title = "base\u009b2J\u202e\u2066evil\u0085"
	issue3639Select(t, h, fork.ID)
	issue3639AssertNoControls(t, "fork preview", h.renderPreviewPane(100, 30))
	issue3639AssertNoControls(t, "fork origin line", h.forkOriginLine(fork))
	issue3639Select(t, h, origin.ID)
	issue3639AssertNoControls(t, "own preview", h.renderPreviewPane(100, 30))
	issue3639AssertNoControls(t, "classic rows", issue3639Rows(h))
	h.embeddedLayout = true
	issue3639AssertNoControls(t, "embedded rows", issue3639EmbeddedRows(h))
}
