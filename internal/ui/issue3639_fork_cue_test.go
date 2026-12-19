package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3639: a fork shows a ⑂ cue on its row and "fork of <origin>" in the
// preview header, resolved live by id; the row linked to the selection
// lights up. Same level: no extra nesting.

// issue3639Home is a deck with an origin, a fork of it, and an unrelated
// session, all top-level in one group.
func issue3639Home(t *testing.T) (h *Home, origin, fork, other *session.Instance) {
	t.Helper()
	h = NewHome()
	h.width, h.height = 120, 40
	h.initialLoading = false
	origin = session.NewInstanceWithGroupAndTool("experiment base", "/tmp/exp", "lab", "claude")
	origin.ID = "origin-3639"
	fork = session.NewInstanceWithGroupAndTool("experiment base (fork)", "/tmp/exp", "lab", "claude")
	fork.ID = "fork-3639"
	fork.ForkedFrom = origin.ID
	other = session.NewInstanceWithGroupAndTool("unrelated", "/tmp/other", "lab", "claude")
	other.ID = "other-3639"
	h.instancesMu.Lock()
	h.instances = []*session.Instance{origin, fork, other}
	h.instanceByID = map[string]*session.Instance{origin.ID: origin, fork.ID: fork, other.ID: other}
	h.instancesMu.Unlock()
	h.groupTree = session.NewGroupTree(h.instances)
	h.rebuildFlatItems()
	return h, origin, fork, other
}

func issue3639Select(t *testing.T, h *Home, id string) {
	t.Helper()
	for i, item := range h.flatItems {
		if item.Type == session.ItemTypeSession && item.Session != nil && item.Session.ID == id {
			h.cursor = i
			return
		}
	}
	t.Fatalf("session %s not in the flat list", id)
}

// issue3639Rows renders every session row of the list, as the list does.
func issue3639Rows(h *Home) string {
	var b strings.Builder
	width := h.sessionsPaneWidth()
	for i, item := range h.flatItems {
		if item.Type != session.ItemTypeSession {
			continue
		}
		h.renderSessionItem(&b, item, i == h.cursor, map[string]sessionRenderState{}, width)
	}
	return b.String()
}

func issue3639RowOf(t *testing.T, rows, title string) string {
	t.Helper()
	for _, line := range strings.Split(ansi.Strip(rows), "\n") {
		if strings.Contains(line, title+" ") || strings.HasSuffix(line, title) {
			if title == "experiment base" && strings.Contains(line, "(fork)") {
				continue
			}
			return line
		}
	}
	t.Fatalf("no row for %q in\n%s", title, ansi.Strip(rows))
	return ""
}

func TestIssue3639_ForkCueRowsGolden(t *testing.T) {
	h, origin, fork, other := issue3639Home(t)
	var frames strings.Builder
	for _, sel := range []*session.Instance{other, fork, origin} {
		issue3639Select(t, h, sel.ID)
		fmt.Fprintf(&frames, "selected=%s\n%s", sel.Title, ansi.Strip(issue3639Rows(h)))
	}
	got := frames.String()
	path := filepath.Join("testdata", "fork_cue", "rows.txt")
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("%s differs\nwant:\n%s\ngot:\n%s", path, want, got)
	}
}

func TestIssue3639_ForkRowCueAndLinkHighlight(t *testing.T) {
	h, origin, fork, other := issue3639Home(t)

	// Nothing linked selected: only the fork carries the cue.
	issue3639Select(t, h, other.ID)
	rows := issue3639Rows(h)
	if !strings.Contains(issue3639RowOf(t, rows, fork.Title), forkGlyph) {
		t.Fatalf("fork row lacks %s:\n%s", forkGlyph, ansi.Strip(rows))
	}
	for _, inst := range []*session.Instance{origin, other} {
		if strings.Contains(issue3639RowOf(t, rows, inst.Title), forkGlyph) {
			t.Fatalf("%s row carries the fork cue:\n%s", inst.Title, ansi.Strip(rows))
		}
	}

	// Selecting the fork lights up its origin.
	issue3639Select(t, h, fork.ID)
	rows = issue3639Rows(h)
	if !strings.Contains(issue3639RowOf(t, rows, origin.Title), forkGlyph) {
		t.Fatalf("origin of the selected fork not highlighted:\n%s", ansi.Strip(rows))
	}
	if strings.Contains(issue3639RowOf(t, rows, other.Title), forkGlyph) {
		t.Fatalf("unrelated row highlighted:\n%s", ansi.Strip(rows))
	}

	// Selecting the origin lights up its fork: the badge is styled apart
	// from the plain dim cue it carries when nothing linked is selected.
	issue3639Select(t, h, origin.ID)
	if !h.forkLinkedToSelection(fork) || h.forkLinkedToSelection(other) {
		t.Fatal("selecting the origin must link its fork and nothing else")
	}
	oldProfile := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(oldProfile) })
	linked := h.forkRowBadge(fork, false)
	issue3639Select(t, h, other.ID)
	plain := h.forkRowBadge(fork, false)
	if ansi.Strip(linked) != " "+forkGlyph || ansi.Strip(plain) != " "+forkGlyph {
		t.Fatalf("badge text: linked %q plain %q", ansi.Strip(linked), ansi.Strip(plain))
	}
	if linked == plain {
		t.Fatalf("linked badge is styled like the plain cue: %q", linked)
	}
	if h.forkRowBadge(origin, false) != "" {
		t.Fatal("an origin with no linked selection has no badge")
	}

	// Same level: the fork row is drawn at its group's depth, not nested.
	for _, item := range h.flatItems {
		if item.Type == session.ItemTypeSession && item.Session.ID == fork.ID && item.DrawsNested() {
			t.Fatal("fork drawn nested under its origin")
		}
	}
}

func TestIssue3639_PreviewNamesOriginLiveRenamedAndDeleted(t *testing.T) {
	h, origin, fork, _ := issue3639Home(t)
	h.embeddedLayout = false
	issue3639Select(t, h, fork.ID)

	preview := func() string { return ansi.Strip(h.renderPreviewPane(100, 30)) }
	if p := preview(); !strings.Contains(p, "⑂ fork of experiment base") {
		t.Fatalf("preview lacks the origin line:\n%s", p)
	}

	// Renamed origin: resolved live by id.
	origin.Title = "renamed base"
	if p := preview(); !strings.Contains(p, "fork of renamed base") || strings.Contains(p, "fork of experiment base") {
		t.Fatalf("preview did not follow the rename:\n%s", p)
	}

	// Deleted origin.
	h.instancesMu.Lock()
	delete(h.instanceByID, origin.ID)
	h.instancesMu.Unlock()
	if p := preview(); !strings.Contains(p, "fork of (deleted)") {
		t.Fatalf("preview lacks the deleted origin:\n%s", p)
	}
	// The fork keeps its cue after the origin is gone.
	if !strings.Contains(ansi.Strip(h.forkRowBadge(fork, false)), forkGlyph) {
		t.Fatal("fork lost its cue when the origin was deleted")
	}

	// A session that is not a fork shows no origin line.
	if line := h.forkOriginLine(origin); line != "" {
		t.Fatalf("non-fork origin line = %q", line)
	}
}

// An origin switched to another harness gets a new id; the old row stays,
// archived and superseded. The fork follows the replacement.
func TestIssue3639_ForkFollowsASwitchedOrigin(t *testing.T) {
	h, origin, fork, _ := issue3639Home(t)
	h.embeddedLayout = false
	switched := session.NewInstanceWithGroupAndTool("switched base", "/tmp/exp", "lab", "codex")
	switched.ID = "switched-3639"
	switched.Supersedes = origin.ID
	origin.SupersededBy = switched.ID
	h.instancesMu.Lock()
	h.instances = append(h.instances, switched)
	h.instanceByID[switched.ID] = switched
	h.instancesMu.Unlock()
	h.groupTree = session.NewGroupTree(h.instances)
	h.rebuildFlatItems()

	issue3639Select(t, h, fork.ID)
	if p := ansi.Strip(h.renderPreviewPane(100, 30)); !strings.Contains(p, "fork of switched base") {
		t.Fatalf("preview did not follow the switched origin:\n%s", p)
	}
	if !h.forkLinkedToSelection(switched) {
		t.Fatal("selected fork does not light up the switched origin")
	}
	issue3639Select(t, h, switched.ID)
	if !h.forkLinkedToSelection(fork) {
		t.Fatal("selected switched origin does not light up its fork")
	}
	// A supersession cycle stops instead of spinning.
	switched.SupersededBy = origin.ID
	if h.forkOrigin(fork) == nil {
		t.Fatal("cycle lost the origin")
	}
}
