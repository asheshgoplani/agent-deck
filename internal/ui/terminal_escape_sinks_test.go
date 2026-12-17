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

func TestNotesKeepSGRColours(t *testing.T) {
	inst := &session.Instance{ID: "n2", Title: "t", Tool: "claude", Notes: "\x1b[31mred\x1b[0m"}
	out := NewHome().renderNotesSection(inst, 80, 8)
	if !strings.Contains(out, "red") {
		t.Fatalf("text lost: %q", out)
	}
	if !strings.Contains(out, "\x1b[31m") {
		t.Fatalf("SGR colour not kept: %q", out)
	}
}

func TestMultiRepoPreviewPathsDoNotReachTerminal(t *testing.T) {
	for _, p := range escapePayloads {
		inst := &session.Instance{
			ID: "m1", Title: "multi", Tool: "claude", ProjectPath: "/repos/api",
			MultiRepoEnabled: true,
			AdditionalPaths:  []string{"/repos/web" + p + "tail"},
		}
		h := NewHome()
		h.instances = []*session.Instance{inst}
		h.rebuildFlatItems()
		out := h.renderPreviewPane(100, 40)
		plain := out
		for _, bad := range []string{"\x07", "\u009b", "\u009d", "\u0090", "\u009c", "evil.example", "52;c;"} {
			if strings.Contains(plain, bad) {
				t.Fatalf("preview contains %q for payload %q", bad, p)
			}
		}
		if strings.Contains(sgrRE.ReplaceAllString(out, ""), "\x1b") {
			t.Fatalf("raw escape in multi-repo preview: %q", out)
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
