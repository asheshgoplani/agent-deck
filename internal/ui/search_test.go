package ui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
	tea "github.com/charmbracelet/bubbletea"
)

func TestNewSearch(t *testing.T) {
	s := NewSearch()

	if s == nil {
		t.Fatal("NewSearch returned nil")
	}
	if s.IsVisible() {
		t.Error("Search should not be visible by default")
	}
	if s.cursor != 0 {
		t.Error("Cursor should start at 0")
	}
}

func TestSearchSetItems(t *testing.T) {
	s := NewSearch()
	items := []*session.Instance{
		{Title: "session-1", ProjectPath: "/tmp/1", Tool: "claude"},
		{Title: "session-2", ProjectPath: "/tmp/2", Tool: "shell"},
	}

	s.SetItems(items)

	if len(s.allItems) != 2 {
		t.Errorf("Expected 2 items, got %d", len(s.allItems))
	}
}

func TestSearchVisibility(t *testing.T) {
	s := NewSearch()

	s.Show()
	if !s.IsVisible() {
		t.Error("Search should be visible after Show()")
	}

	s.Hide()
	if s.IsVisible() {
		t.Error("Search should not be visible after Hide()")
	}
}

func TestSearchReopensWithFreshState(t *testing.T) {
	for _, key := range []tea.KeyType{tea.KeyEsc, tea.KeyEnter, tea.KeyTab} {
		t.Run(fmt.Sprint(key), func(t *testing.T) {
			s := NewSearch()
			items := []*session.Instance{{Title: "alpha-one"}, {Title: "alpha-two"}, {Title: "unrelated"}}
			s.SetItems(items)
			s.Show()
			s.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("alpha")})
			s.Update(tea.KeyMsg{Type: tea.KeyDown})
			if s.cursor != 1 || len(s.results) != 2 {
				t.Fatal("expected a filtered search with the second result selected")
			}
			s.Update(tea.KeyMsg{Type: key})
			s.Show()
			if s.input.Value() != "" || s.cursor != 0 || len(s.results) != len(items) || s.switchToGlobal {
				t.Fatalf("reopened search retained state: query=%q cursor=%d results=%d switch=%v",
					s.input.Value(), s.cursor, len(s.results), s.switchToGlobal)
			}
		})
	}
}

func TestSearchSlashClearsPreviousGroupScope(t *testing.T) {
	h, idx := buildTwoGroupHome(t)
	h.cursor = idx["a2"]
	h.handleMainKey(altKeyMsg('/'))
	h.search.input.SetValue("previous query")
	h.search.updateResults()
	h.handleSearchKey(tea.KeyMsg{Type: tea.KeyEsc})
	h.handleMainKey(plainKeyMsg('/'))
	if !h.search.IsVisible() || h.search.input.Value() != "" || h.search.cursor != 0 {
		t.Fatal("/ did not open a fresh search")
	}
	if h.search.scopedGroup != "" || len(h.search.results) != len(h.instances) {
		t.Fatalf("/ retained group scope: scope=%q results=%d want=%d",
			h.search.scopedGroup, len(h.search.results), len(h.instances))
	}
}

func TestSearchSelected(t *testing.T) {
	s := NewSearch()
	items := []*session.Instance{
		{Title: "session-1"},
		{Title: "session-2"},
	}
	s.SetItems(items)
	s.Show()

	selected := s.Selected()
	if selected == nil {
		t.Fatal("Selected should not be nil when items exist")
	}
	if selected.Title != "session-1" {
		t.Errorf("Expected session-1, got %s", selected.Title)
	}
}

func TestSearchSetSize(t *testing.T) {
	s := NewSearch()
	s.SetSize(100, 50)

	if s.width != 100 {
		t.Errorf("Width = %d, want 100", s.width)
	}
	if s.height != 50 {
		t.Errorf("Height = %d, want 50", s.height)
	}
}

func TestSearchView(t *testing.T) {
	s := NewSearch()

	// Not visible - should return empty
	view := s.View()
	if view != "" {
		t.Error("View should be empty when not visible")
	}

	// Visible - should return content
	s.SetSize(80, 24)
	s.Show()
	view = s.View()
	if view == "" {
		t.Error("View should not be empty when visible")
	}
}

func TestSearchKeepsEleventhShellResultSelectable(t *testing.T) {
	s := NewSearch()
	s.SetSize(80, 24)
	items := make([]*session.Instance, 0, 11)
	for i := 0; i < 10; i++ {
		items = append(items, &session.Instance{Title: fmt.Sprintf("agent-%d", i), Tool: "claude"})
	}
	shell := &session.Instance{Title: "shell-live", Tool: "shell", GroupPath: "ops", ProjectPath: "/work/terminal"}
	items = append(items, shell)
	s.SetItems(items)
	s.Show()

	first := stripAnsi(s.View())
	if len(s.results) != 11 || !strings.Contains(first, "11 results") {
		t.Fatalf("view lost a result: len=%d frame=%q", len(s.results), first)
	}
	for i := 0; i < 10; i++ {
		s.Update(tea.KeyMsg{Type: tea.KeyDown})
	}
	if s.Selected() != shell {
		t.Fatal("eleventh shell result is not selectable")
	}
	last := stripAnsi(s.View())
	if !strings.Contains(last, "shell-live (shell)") || !strings.Contains(last, "ops · terminal") {
		t.Fatalf("shell identity missing from viewport: %q", last)
	}

	s.input.SetValue("shell")
	s.updateResults()
	if len(s.results) != 1 || s.Selected() != shell {
		t.Fatal("shell query did not find shell session")
	}
}

func TestSearchShowsGroupAndPathForSameName(t *testing.T) {
	s := NewSearch()
	s.SetSize(80, 24)
	s.SetItems([]*session.Instance{
		{Title: "same", Tool: "claude", GroupPath: "team-a", ProjectPath: "/work/alpha"},
		{Title: "same", Tool: "claude", GroupPath: "team-b", ProjectPath: "/work/beta"},
	})
	s.Show()
	view := stripAnsi(s.View())
	for _, identity := range []string{"team-a · alpha", "team-b · beta"} {
		if !strings.Contains(view, identity) {
			t.Errorf("missing %q from search: %q", identity, view)
		}
	}
}

func TestSearchResultPreservesLongTitle(t *testing.T) {
	item := &session.Instance{Title: "feature-authentication-session-and-more", Tool: "claude", GroupPath: "my-sessions", ProjectPath: "/work/agent-deck"}
	got := stripAnsi(renderSearchResult(heldSearchLabel(item), item, "", false, 54))
	if !strings.Contains(got, item.Title) || cellWidth(got) > 54 {
		t.Fatalf("title cut despite row budget: %q", got)
	}
	item.Title += "-with-a-long-suffix"
	got = stripAnsi(renderSearchResult(heldSearchLabel(item), item, "", false, 30))
	if !strings.Contains(got, "…") || !strings.Contains(got, " (claude)") {
		t.Fatalf("overlong title lost its distinguishing suffix: %q", got)
	}
}

// searchBoxBorderWidth returns the cell-width of the input box's top border.
// The first "╭" in the view belongs to the outer overlay box; the second is
// the input box's own opening corner.
func searchBoxBorderWidth(t *testing.T, view string) int {
	t.Helper()
	seen := 0
	for _, line := range strings.Split(view, "\n") {
		if !strings.Contains(line, "╭") {
			continue
		}
		seen++
		if seen < 2 {
			continue
		}
		// A corrupted render splits the closing corner onto its own line.
		if !strings.Contains(line, "╮") {
			t.Fatalf("search box border corrupted: corner split onto its own line: %q", line)
		}
		return cellWidth(strings.TrimLeft(line, " "))
	}
	t.Fatal("search box top border not found in view")
	return 0
}

// TestSearchInputBoxFixedWidth is a regression test for the search overlay
// input box corrupting (its rounded corners splitting onto their own lines)
// once a short query narrows the rendered content below the empty
// placeholder's width. The box must stay a single closed rectangle at a
// fixed width regardless of query length.
func TestSearchInputBoxFixedWidth(t *testing.T) {
	s := NewSearch()
	s.SetSize(200, 50)
	s.Show()

	emptyView := s.View()
	emptyWidth := searchBoxBorderWidth(t, emptyView)

	s.input.SetValue("car")
	s.updateResults()

	carView := s.View()
	carWidth := searchBoxBorderWidth(t, carView)

	if carWidth != emptyWidth {
		t.Errorf("search box width changed with query length: empty=%d car=%d, want equal (fixed width)", emptyWidth, carWidth)
	}

	for _, line := range strings.Split(carView, "\n") {
		switch strings.TrimSpace(line) {
		case "╭", "╮", "╰", "╯":
			t.Errorf("search box corner rendered alone on its own line: %q", line)
		}
	}
}
