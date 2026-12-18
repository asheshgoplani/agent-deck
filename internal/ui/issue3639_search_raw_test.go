package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/asheshgoplani/agent-deck/internal/recall/query"
	"github.com/asheshgoplani/agent-deck/internal/recall/reader"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// A Recall hit's conversation id and working directory are action data:
// selection matches the id against registered sessions and a new session
// resumes that id in that directory. Cleaning them for display must not
// change them; only the overlay's drawing may.
func TestIssue3639_GlobalSearchKeepsRawActionValues(t *testing.T) {
	const (
		rawCWD    = "/tmp/x\x1b[2Jy"
		rawNative = "abc\x1b]52;c;cGF5\x07def"
		rawTitle  = "title\x1b]52;c;cGF5\x07\x1b[2Jend"
	)
	h, _, _, owner := issue3639Home(t)
	owner.ClaudeSessionID = rawNative

	gs := NewGlobalSearch()
	gs.applySearchResults(query.SearchResult{Hits: []query.Hit{
		{SessID: 1, Harness: reader.HarnessClaude, NativeID: rawNative, CWD: rawCWD, Title: rawTitle, Snippet: rawTitle},
		// No title or snippet: the row falls back to drawing the id.
		{SessID: 2, Harness: reader.HarnessClaude, NativeID: rawNative + "2", CWD: rawCWD},
	}})
	r := gs.results[0]
	if r.SessionID != rawNative || r.CWD != rawCWD || r.Title != rawTitle || r.Snippet != rawTitle {
		t.Fatalf("stored result altered: SessionID=%q CWD=%q Title=%q Snippet=%q", r.SessionID, r.CWD, r.Title, r.Snippet)
	}

	// Construction resumes the exact id in the exact directory.
	inst := newGlobalSearchInstance(r, session.DefaultGroupPath)
	if inst.ClaudeSessionID != rawNative {
		t.Fatalf("new session id = %q, want %q", inst.ClaudeSessionID, rawNative)
	}
	if inst.ProjectPath != rawCWD {
		t.Fatalf("new session path = %q, want %q", inst.ProjectPath, rawCWD)
	}

	// Selection finds the registered owner by the raw id. A miss would
	// return the create command instead; it is never run here.
	if cmd := h.handleGlobalSearchSelection(r); cmd != nil {
		t.Fatalf("selection did not match the session that owns %q; it would create a new one", rawNative)
	}
	if got := h.getSelectedSession(); got == nil || got.ID != owner.ID {
		t.Fatalf("selection jumped to %v, want %s", got, owner.ID)
	}

	// The overlay draws every field without the sequences, on both rows.
	gs.SetSize(140, 40)
	gs.visible = true
	gs.preview[1] = query.Detail{Messages: []query.Message{{Role: "user", Text: rawTitle}}}
	for cursor := range gs.results {
		gs.cursor = cursor
		out := gs.View()
		if strings.Contains(out, "\x07") || strings.Contains(out, "]52;") || strings.Contains(out, "[2J") {
			t.Fatalf("overlay (cursor %d) carries a sequence fragment:\n%q", cursor, out)
		}
		// Styling adds SGR codes; anything else with an ESC is the hit's.
		if strings.Contains(out, "\x1b]") || strings.Contains(out, "\x1b[2J") || strings.Contains(ansi.Strip(out), "\x1b") {
			t.Fatalf("overlay (cursor %d) carries a raw sequence:\n%q", cursor, out)
		}
	}
}
