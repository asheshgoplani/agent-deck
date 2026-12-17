package ui

import (
	"strings"
	"sync"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/asheshgoplani/agent-deck/internal/recall/query"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Rework of #3639 after review: terminal safety of every origin label branch
// and of the stored titles the preview and list draw, synchronized origin
// reads, and the embedded layout's origin cue.

// issue3639Hostile carries an OSC 52 clipboard write and a clear screen.
const issue3639Hostile = "evil\x1b]52;c;cGF5\x07\x1b[2Jend"

// issue3639AssertTerminalSafe fails when s carries either probe sequence or
// a printable fragment of one.
func issue3639AssertTerminalSafe(t *testing.T, what, s string) {
	t.Helper()
	for _, bad := range []string{"\x1b]52", "\x1b[2J", "\a", "]52;", "[2J"} {
		if strings.Contains(s, bad) {
			t.Fatalf("%s carries %q:\n%q", what, bad, s)
		}
	}
}

func TestIssue3639_OriginTitleEscapesStripped(t *testing.T) {
	h, origin, fork, _ := issue3639Home(t)
	h.embeddedLayout = false
	origin.Title = issue3639Hostile // bypasses ingress cleaning, as a raw row would
	if got, want := h.forkOriginLine(fork), forkGlyph+" fork of evilend"; got != want {
		t.Fatalf("forkOriginLine = %q, want %q", got, want)
	}
	issue3639Select(t, h, fork.ID)
	issue3639AssertTerminalSafe(t, "fork preview", h.renderPreviewPane(100, 30))
}

func TestIssue3639_OriginIDFallbackEscapesStripped(t *testing.T) {
	h, origin, fork, _ := issue3639Home(t)
	h.embeddedLayout = false
	hostileID := "o\x1b]52;c;cGF5\x07\x1b[2Jx"
	h.instancesMu.Lock()
	delete(h.instanceByID, origin.ID)
	origin.ID = hostileID
	origin.Title = "  "
	h.instanceByID[hostileID] = origin
	h.instancesMu.Unlock()
	fork.ForkedFrom = hostileID
	if got, want := h.forkOriginLine(fork), forkGlyph+" fork of ox"; got != want {
		t.Fatalf("forkOriginLine = %q, want %q", got, want)
	}
	issue3639Select(t, h, fork.ID)
	issue3639AssertTerminalSafe(t, "fork preview", h.renderPreviewPane(100, 30))
}

// The pre-existing same class: a session's own stored title drawn raw in its
// own preview header and in the list rows.
func TestIssue3639_OwnTitleEscapesStrippedInPreviewAndRows(t *testing.T) {
	h, origin, _, _ := issue3639Home(t)
	h.embeddedLayout = false
	origin.Title = issue3639Hostile
	issue3639Select(t, h, origin.ID)
	issue3639AssertTerminalSafe(t, "own preview", h.renderPreviewPane(100, 30))
	issue3639AssertTerminalSafe(t, "classic rows", issue3639Rows(h))

	h.embeddedLayout = true
	for _, density := range []string{session.SidebarDensityMinimal, session.SidebarDensityFull} {
		h.sidebarDensity = density
		issue3639AssertTerminalSafe(t, "embedded rows "+density, issue3639EmbeddedRows(h))
	}
}

// A blank title falls back to the id in the embedded card; that fallback is
// terminal-bound too.
func TestIssue3639_EmbeddedCardIDFallbackEscapesStripped(t *testing.T) {
	h, origin, _, _ := issue3639Home(t)
	h.embeddedLayout = true
	h.sidebarDensity = session.SidebarDensityMinimal
	origin.Title = ""
	origin.ID = "o\x1b]52;c;cGF5\x07\x1b[2Jx"
	h.rebuildFlatItems()
	issue3639AssertTerminalSafe(t, "embedded rows", issue3639EmbeddedRows(h))
}

// issue3639EmbeddedRows renders every session row of the embedded sidebar.
func issue3639EmbeddedRows(h *Home) string {
	var b strings.Builder
	width := 60
	for i, item := range h.flatItems {
		if item.Type != session.ItemTypeSession {
			continue
		}
		h.renderEmbeddedSessionItem(&b, item, i == h.cursor, h.getSessionRenderState(item.Session), width)
	}
	return b.String()
}

// A one-line sidebar has no metadata line; the fork cue moves onto the
// identity line instead of disappearing.
func TestIssue3639_EmbeddedOneLineCardKeepsForkCue(t *testing.T) {
	h, origin, fork, _ := issue3639Home(t)
	h.embeddedLayout = true
	h.sidebarDensity = session.SidebarDensityMinimal
	issue3639Select(t, h, origin.ID)
	rows := ansi.Strip(issue3639EmbeddedRows(h))
	var forkRow, originRow string
	for _, line := range strings.Split(rows, "\n") {
		switch {
		case strings.Contains(line, fork.Title):
			forkRow = line
		case strings.Contains(line, origin.Title):
			originRow = line
		}
	}
	if !strings.Contains(forkRow, forkGlyph) {
		t.Fatalf("one-line fork card lacks %s:\n%s", forkGlyph, rows)
	}
	if strings.Contains(originRow, forkGlyph) && !strings.Contains(originRow, "(fork)") {
		t.Fatalf("non-fork card carries the fork cue:\n%s", rows)
	}
}

// The embedded live preview (the session shown in the right pane) names the
// origin too, both while attached and in the detached live view.
func TestIssue3639_EmbeddedLivePreviewNamesOrigin(t *testing.T) {
	h, _, fork, other := issue3639Home(t)
	h.embeddedLayout = true
	issue3639Select(t, h, fork.ID)

	// Attached: the embedded terminal of the selected session.
	h.embeddedMode = true
	h.insertModeSessionID = fork.ID
	if p := ansi.Strip(h.renderPreviewPane(100, 30)); !strings.Contains(p, "fork of experiment base") {
		t.Fatalf("attached embedded preview lacks the origin:\n%s", p)
	}

	// Detached live view of a running session.
	h.embeddedMode = false
	h.insertModeSessionID = ""
	fork.Status = session.StatusRunning
	h.previewCacheMu.Lock()
	h.previewCache[fork.ID] = "line one\nline two"
	h.previewCacheMu.Unlock()
	p := ansi.Strip(h.renderPreviewPane(100, 30))
	if !strings.Contains(p, "fork of experiment base") {
		t.Fatalf("detached embedded preview lacks the origin:\n%s", p)
	}
	if !strings.Contains(p, "line one") {
		t.Fatalf("detached embedded preview lost the terminal:\n%s", p)
	}
	if n := strings.Count(p, "\n") + 1; n > 30 {
		t.Fatalf("detached embedded preview is %d lines, want <= 30", n)
	}

	// A session that is not a fork keeps the whole pane for its terminal.
	issue3639Select(t, h, other.ID)
	other.Status = session.StatusRunning
	h.previewCacheMu.Lock()
	h.previewCache[other.ID] = "plain"
	h.previewCacheMu.Unlock()
	if p := ansi.Strip(h.renderPreviewPane(100, 30)); strings.Contains(p, "fork of") {
		t.Fatalf("non-fork embedded preview names an origin:\n%s", p)
	}
}

// A switched origin whose replacement was deleted reads as deleted, not as
// the archived predecessor's title.
func TestIssue3639_SwitchedOriginWithDeletedReplacementReadsDeleted(t *testing.T) {
	h, origin, fork, _ := issue3639Home(t)
	origin.SetSupersededByThreadSafe("gone-3639")
	if got, want := h.forkOriginLine(fork), forkGlyph+" fork of "+forkOriginDeletedLabel; got != want {
		t.Fatalf("forkOriginLine = %q, want %q", got, want)
	}
	if h.forkOrigin(fork) != nil {
		t.Fatal("forkOrigin returned the archived predecessor")
	}
}

// The web server renames sessions and the cross-harness switch rewrites the
// lineage on other goroutines while the TUI renders the fork's preview.
func TestIssue3639_OriginReadsRaceFreeAgainstRenameAndSwitch(t *testing.T) {
	h, origin, fork, _ := issue3639Home(t)
	h.embeddedLayout = false
	issue3639Select(t, h, fork.ID)

	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if i%2 == 0 {
				origin.SetTitleThreadSafe("renamed base")
				origin.SetSupersededByThreadSafe("")
			} else {
				origin.SetTitleThreadSafe("experiment base")
				origin.SetSupersededByThreadSafe(origin.ID)
			}
		}
	}()
	for i := 0; i < 200; i++ {
		_ = h.forkOriginLine(fork)
		_ = h.forkLinkedToSelection(origin)
	}
	close(stop)
	wg.Wait()
}

// The same class in the other lists and previews that draw a stored title:
// the session picker, the session search, the global search overlay and the
// worktree "Setting up" preview.
func TestIssue3639_OtherTitleSurfacesEscapesStripped(t *testing.T) {
	src := session.NewInstanceWithGroupAndTool("src", "/tmp/a", "lab", "claude")
	src.ID = "src-3639"
	src.Title = issue3639Hostile
	dst := session.NewInstanceWithGroupAndTool("dst", "/tmp/b", "lab", "claude")
	dst.ID = "dst-3639"
	dst.Title = issue3639Hostile
	dst.Status = session.StatusRunning

	picker := NewSessionPickerDialog()
	picker.SetSize(100, 30)
	picker.Show(src, []*session.Instance{src, dst})
	issue3639AssertTerminalSafe(t, "session picker", picker.View())

	issue3639AssertTerminalSafe(t, "search row", renderSearchResult(heldSearchLabel(dst), dst, "", false, 80))

	gs := NewGlobalSearch()
	gs.applySearchResults(query.SearchResult{Hits: []query.Hit{{
		Title: issue3639Hostile, Snippet: issue3639Hostile, CWD: "/tmp/" + issue3639Hostile, NativeID: issue3639Hostile,
	}}})
	// The stored hit stays raw (its id and CWD are action data); the overlay
	// is what must not carry the sequences.
	gs.SetSize(120, 40)
	gs.visible = true
	issue3639AssertTerminalSafe(t, "global search overlay", gs.View())

	h := NewHome()
	issue3639AssertTerminalSafe(t, "creating preview",
		h.renderCreatingPreview(&CreatingSession{ID: "c", Title: issue3639Hostile}, 80, 20))
}
