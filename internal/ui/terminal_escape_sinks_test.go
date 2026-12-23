package ui

import (
	"regexp"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

var sgrRE = regexp.MustCompile("\x1b\\[[0-9;:]*m")

// hostile payloads: clipboard write (OSC 52), hyperlink (OSC 8), cursor move
// (CSI H), device control string (DCS), and a bare C1 string introducer.
var escapePayloads = []string{
	"\x1b]52;c;ZXZpbA==\x07",
	"\x1b]8;;http://evil.example\x1b\\link\x1b]8;;\x1b\\",
	"\x1b[2;2H",
	"\x1bPq#0;2;0;0;0\x1b\\",
	"\x9d52;c;ZXZpbA==\x9c",
}

func assertNoEscapes(t *testing.T, what, out string, keepSGR bool) {
	t.Helper()
	// Remove allowed SGR sequences, then nothing escape-like may remain.
	rest := out
	if keepSGR {
		rest = sgrRE.ReplaceAllString(rest, "")
	}
	for _, bad := range []string{"\x1b", "\x07", "\u009b", "\u009d", "\u0090", "\u009c"} {
		if strings.Contains(strings.ReplaceAll(rest, "\x1b[0m", ""), bad) {
			t.Fatalf("%s: output contains %q: %q", what, bad, out)
		}
	}
}

func TestNotesFromWebPatchDoNotReachTerminal(t *testing.T) {
	for _, p := range escapePayloads {
		inst := &session.Instance{ID: "n1", Title: "t", Tool: "claude"}
		// Same call the web PATCH mutator makes.
		if _, _, err := session.SetField(inst, session.FieldNotes, "before "+p+" after\nsecond", nil); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(inst.Notes, p) {
			t.Fatalf("stored notes must stay untouched")
		}
		h := NewHome()
		out := h.renderNotesSection(inst, 80, 8)
		assertNoEscapes(t, "notes", out, true)
		if !strings.Contains(ansi.Strip(out), "before") || !strings.Contains(ansi.Strip(out), "after") {
			t.Fatalf("normal text lost: %q", out)
		}
	}
}

func TestNotesPreviewDrawsStoredSGRAsPlainText(t *testing.T) {
	const stored = "before \x1b[31mred\x1b[0m after\nsecond"
	inst := &session.Instance{ID: "n2", Title: "t", Tool: "claude"}
	if _, _, err := session.SetField(inst, session.FieldNotes, stored, nil); err != nil {
		t.Fatal(err)
	}
	h := NewHome()
	got := h.renderNotesSection(inst, 80, 8)
	// Compare raw renders so the theme's own styling is allowed.
	plain := &session.Instance{ID: "plain", Notes: "before red after\nsecond"}
	if want := h.renderNotesSection(plain, 80, 8); got != want {
		t.Fatalf("preview = %q, want plain note %q", got, want)
	}
	if inst.Notes != stored {
		t.Fatalf("preview changed stored notes to %q", inst.Notes)
	}
}

func TestNotesPreviewExpandsTabsBeforeTruncation(t *testing.T) {
	inst := &session.Instance{ID: "tabs", Notes: "one\ttwo\n\tstep by step"}
	expanded := &session.Instance{ID: "spaces", Notes: "one    two\n    step by step"}
	h := NewHome()
	// At width 14 the body has ten cells, so the indentation forces a cut.
	for _, width := range []int{80, 14} {
		got := h.renderNotesSection(inst, width, 8)
		if want := h.renderNotesSection(expanded, width, 8); got != want {
			t.Errorf("width %d: preview = %q, want %q", width, got, want)
		}
	}
	h.beginNotesEditing(inst)
	if got := h.notesEditor.Value(); got != expanded.Notes {
		t.Errorf("editor = %q, want %q", got, expanded.Notes)
	}
}

// renderPreviewFor selects inst in a real group tree and renders the preview.
func renderPreviewFor(t *testing.T, inst *session.Instance) string {
	t.Helper()
	h := NewHome()
	h.width, h.height = 140, 50
	h.initialLoading = false
	h.instancesMu.Lock()
	h.instances = []*session.Instance{inst}
	h.instanceByID[inst.ID] = inst
	h.instancesMu.Unlock()
	h.groupTree = session.NewGroupTree(h.instances)
	h.rebuildFlatItems()
	found := false
	for i, it := range h.flatItems {
		if it.Type == session.ItemTypeSession && it.Session == inst {
			h.cursor = i
			found = true
		}
	}
	if !found {
		t.Fatalf("session not in flatItems: %d items", len(h.flatItems))
	}
	return h.renderPreviewPane(120, 45)
}

func assertClean(t *testing.T, what, out string) {
	t.Helper()
	for _, bad := range []string{"\x07", "\u009b", "\u009d", "\u0090", "\u009c"} {
		if strings.Contains(out, bad) {
			t.Fatalf("%s contains %q: %q", what, bad, out)
		}
	}
	if strings.Contains(sgrRE.ReplaceAllString(out, ""), "\x1b") {
		t.Fatalf("%s: raw escape: %q", what, out)
	}
}

func TestMultiRepoPreviewPathsDoNotReachTerminal(t *testing.T) {
	for _, p := range escapePayloads {
		inst := &session.Instance{
			ID: "m1", Title: "multi", Tool: "claude", ProjectPath: "/repos/api",
			MultiRepoEnabled: true,
			AdditionalPaths:  []string{"/repos/web" + p + "tail"},
		}
		out := renderPreviewFor(t, inst)
		// Non-vacuous: the session's repo text must actually be drawn.
		if !strings.Contains(ansi.Strip(out), "/repos/web") {
			t.Fatalf("multi-repo path not drawn (vacuous render): %q", out)
		}
		if !strings.Contains(ansi.Strip(out), "Multi-Repo") {
			t.Fatalf("Multi-Repo section not rendered: %q", out)
		}
		assertClean(t, "multi-repo preview", out)
	}
}

func TestToolNameFromWebPatchDoesNotReachTerminal(t *testing.T) {
	for _, p := range escapePayloads {
		inst := &session.Instance{ID: "t1", Title: "tt", Tool: "claude", ProjectPath: "/p"}
		// Same call the web PATCH mutator makes (stored raw; ingress check is separate).
		if _, _, err := session.SetField(inst, session.FieldTool, "x"+p+"y", nil); err != nil {
			t.Fatal(err)
		}
		h := NewHome()
		h.width, h.height = 140, 50
		var b strings.Builder
		h.renderSessionItem(&b, session.Item{Type: session.ItemTypeSession, Session: inst, Level: 1, Path: "work", IsLastInGroup: true}, false, h.getSessionRenderSnapshot(), 240)
		assertClean(t, "list row", b.String())
		if !strings.Contains(ansi.Strip(b.String()), "tt") {
			t.Fatalf("row not drawn: %q", b.String())
		}

		assertClean(t, "preview", renderPreviewFor(t, inst))
		assertClean(t, "info card", h.renderSessionInfoCard(inst, 100, 30))

		// The tree's own group, so the preview draws the session row (a bare
		// &session.Group has no sessions and draws nothing to check).
		h.instances = []*session.Instance{inst}
		inst.GroupPath = "grp"
		h.groupTree = session.NewGroupTree(h.instances)
		g := h.groupTree.Groups["grp"]
		if g == nil {
			t.Fatal("group grp not in tree")
		}
		gp := h.renderGroupPreview(g, 100, 30)
		if !strings.Contains(ansi.Strip(gp), "tt") || !toolDrawn(gp) {
			t.Fatalf("group preview did not draw the session row: %q", gp)
		}
		assertClean(t, "group preview", gp)

		pd := NewSessionPickerDialog()
		pd.Show(&session.Instance{ID: "src"}, []*session.Instance{inst})
		pd.SetSize(100, 40)
		assertClean(t, "session picker", pd.View())

		// The switcher only opens with two live sessions; with one it stays
		// hidden and View is "", which proves nothing.
		other := &session.Instance{ID: "t2", Title: "other", Tool: "claude", ProjectPath: "/q"}
		inst.SetStatusThreadSafe(session.StatusIdle)
		other.SetStatusThreadSafe(session.StatusIdle)
		sw := NewSessionSwitcher()
		if !sw.Show("t2", []*session.Instance{inst, other}, nil) {
			t.Fatal("switcher did not open with two live sessions")
		}
		swOut := sw.View()
		if !strings.Contains(ansi.Strip(swOut), "tt") || !toolDrawn(swOut) {
			t.Fatalf("switcher did not draw the session: %q", swOut)
		}
		assertClean(t, "switcher", swOut)

		assertClean(t, "search row", renderSearchResult(heldSearchLabel(inst), inst, "", false, 80))
	}
}

func TestInfoCardPathGroupModelDoNotReachTerminal(t *testing.T) {
	for _, p := range escapePayloads {
		inst := &session.Instance{ID: "c1", Title: "card", Tool: "claude", ProjectPath: "/repo" + p + "end"}
		h := NewHome()
		card := h.renderSessionInfoCard(inst, 100, 30)
		if !strings.Contains(ansi.Strip(card), "/repo") {
			t.Fatalf("path not drawn: %q", card)
		}
		assertClean(t, "info card path", card)

		inst2 := &session.Instance{ID: "c2", Title: "g", Tool: "claude", ProjectPath: "/p", GroupPath: "g" + p}
		inst2.Tool = "claude"
		if err := inst2.ApplyLaunchModel("opus" + p); err != nil {
			t.Skipf("model refused at set time: %v", err)
		}
		out := renderPreviewFor(t, inst2)
		assertClean(t, "group badge / model lines", out)
		var b strings.Builder
		renderLaunchModelInfoLines(&b, inst2, inst2.DisplayFieldsThreadSafe(), true)
		assertClean(t, "model lines", b.String())

		var gb strings.Builder
		h.initialLoading = false
		h.renderGroupItem(&gb, session.Item{Type: session.ItemTypeGroup, Group: &session.Group{Name: "gr" + p, Path: "gr"}, Level: 0, Path: "gr"}, false, 0, nil, 120)
		assertClean(t, "group row", gb.String())
	}
}

func TestNotesCRDoesNotAddRows(t *testing.T) {
	h := NewHome()
	base := &session.Instance{ID: "r0", Title: "t", Tool: "claude", Notes: "one\ntwo\nthree"}
	want := strings.Count(h.renderNotesSection(base, 80, 8), "\n")
	for _, n := range []string{"one\r\ntwo\r\nthree", "one\r\ntwo\r\nthree\r\n", "one\ntwo\nthree\r"} {
		inst := &session.Instance{ID: "r1", Title: "t", Tool: "claude", Notes: n}
		out := h.renderNotesSection(inst, 80, 8)
		if got := strings.Count(out, "\n"); got != want {
			t.Fatalf("notes %q: %d rows, want %d: %q", n, got, want, out)
		}
		if strings.Contains(out, "\r") {
			t.Fatalf("CR left in output: %q", out)
		}
	}
}

func TestTruncatePathCleansControls(t *testing.T) {
	for _, p := range escapePayloads {
		got := truncatePath("/a/b"+p+"/c", 60)
		if strings.ContainsAny(got, "\x1b\x07\u009b\u009d\u0090\u009c") {
			t.Fatalf("truncatePath leaked %q", got)
		}
	}
}

// toolDrawn reports that the cleaned tool name "x"+payload+"y" is on screen
// (OSC 8 keeps its link text).
func toolDrawn(out string) bool {
	text := ansi.Strip(out)
	return strings.Contains(text, "xy") || strings.Contains(text, "xlinky")
}
