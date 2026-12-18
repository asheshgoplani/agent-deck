package main

import (
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3639 review: titles are routing data. A session whose title carries
// escape sequences is stored as main stores it (termtext.Clean), so the CLI
// still tells it apart from a plain session whose title is what a
// whole-sequence clean would have produced. Neither may steal the other's
// exact-title match, and neither may become ambiguous.
func TestIssue3639_TitleRoutingUnchangedByEscapes(t *testing.T) {
	const raw = "evil\x1b]52;c;cGF5\x07\x1b[2Jend"
	const stored = "evil]52;c;cGF5[2Jend" // main's termtext.Clean form

	plain := session.NewInstanceWithTool("evilend", t.TempDir(), "shell")
	hostile := session.NewInstanceWithTool(raw, t.TempDir(), "shell")
	renamed := session.NewInstanceWithTool("before", t.TempDir(), "shell")
	renamed.SetTitleThreadSafe("x\x1b[2Jy") // main stores "x[2Jy"
	instances := []*session.Instance{plain, hostile, renamed}

	for _, tc := range []struct {
		ref  string
		want *session.Instance
	}{
		{"evilend", plain},
		{stored, hostile},
		{"x[2Jy", renamed},
	} {
		got, msg, code := ResolveSession(tc.ref, instances)
		if got != tc.want {
			gotTitle := "<nil>"
			if got != nil {
				gotTitle = got.Title
			}
			t.Errorf("ResolveSession(%q) = %q (%s %s), want %q", tc.ref, gotTitle, msg, code, tc.want.Title)
		}
	}
	if got, _, _ := ResolveSession("xy", instances); got != nil {
		t.Errorf("ResolveSession(%q) = %q, want no match (stored title is %q)", "xy", got.Title, "x[2Jy")
	}
}
