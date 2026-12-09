package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// buildSearchRemoteHome is buildRemoteFocusHome (local alpha/beta sessions,
// remote "dev" with every header folded) with [ui] search_remote_sessions
// set to on.
func buildSearchRemoteHome(t *testing.T, on bool) *Home {
	t.Helper()
	h, _ := buildRemoteFocusHome(t)
	h.searchRemoteSessions = on
	return h
}

// openSearch presses `/` and types query.
func openSearch(h *Home, query string) {
	h.handleMainKey(plainKeyMsg('/'))
	h.search.input.SetValue(query)
	h.search.updateResults()
}

// searchResultIDs lists the results as "id" for local and "remote/id" for
// remote sessions, in display order.
func searchResultIDs(s *Search) []string {
	ids := make([]string, 0, len(s.results))
	for _, r := range s.results {
		if ref, ok := s.remoteRefs[r]; ok {
			ids = append(ids, ref.remote+"/"+r.ID)
			continue
		}
		ids = append(ids, r.ID)
	}
	return ids
}

// selectSearchResult moves the search cursor to the result named as
// searchResultIDs names it.
func selectSearchResult(t *testing.T, s *Search, id string) {
	t.Helper()
	for i, got := range searchResultIDs(s) {
		if got == id {
			s.cursor = i
			return
		}
	}
	t.Fatalf("%s not in results %v", id, searchResultIDs(s))
}

func TestSearchRemote_OffByDefaultLocalOnly(t *testing.T) {
	h, _ := buildRemoteFocusHome(t)
	if h.searchRemoteSessions {
		t.Fatal("[ui] search_remote_sessions must default to off")
	}
	for _, query := range []string{"", "api-1", "run"} {
		openSearch(h, query)
		for _, id := range searchResultIDs(h.search) {
			if strings.Contains(id, "/") {
				t.Errorf("query %q: remote result %s with the option off", query, id)
			}
		}
		if _, _, ok := h.search.SelectedRemote(); ok {
			t.Errorf("query %q: a remote result is selected with the option off", query)
		}
		h.handleSearchKey(tea.KeyMsg{Type: tea.KeyEsc})
	}
}

func TestSearchRemote_ResultsFollowLocalWithRemoteName(t *testing.T) {
	tests := []struct {
		name  string
		query string
		want  []string
	}{
		{"empty query lists local then remote, archived left out", "",
			[]string{"a1", "a2", "b1", "b2", "dev/run-1", "dev/stop-1", "dev/old-1", "dev/api-1"}},
		{"title match", "api-1", []string{"dev/api-1"}},
		{"status word", "stopped", []string{"dev/stop-1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := buildSearchRemoteHome(t, true)
			for _, inst := range h.instances {
				inst.ID = inst.Title
				inst.Status = session.StatusIdle
			}
			openSearch(h, tt.query)
			if got := searchResultIDs(h.search); strings.Join(got, ",") != strings.Join(tt.want, ",") {
				t.Fatalf("results %v, want %v", got, tt.want)
			}
		})
	}

	h := buildSearchRemoteHome(t, true)
	openSearch(h, "api-1")
	h.search.SetSize(120, 40)
	if view := stripAnsi(h.search.View()); !strings.Contains(view, "api-1 (claude) @dev") {
		t.Fatalf("remote result row does not name its remote:\n%s", view)
	}
}

func TestSearchRemote_EnterLandsOnRemoteRow(t *testing.T) {
	tests := []struct {
		name  string
		id    string
		setup func(h *Home)
	}{
		{"collapsed remote and group headers", "api-1", func(h *Home) {}},
		{"hidden by status filter", "stop-1", func(h *Home) {
			for p := range h.remoteGroupsCollapsed {
				delete(h.remoteGroupsCollapsed, p)
			}
			h.statusFilter = FilterModeActive
			h.rebuildFlatItems()
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := buildSearchRemoteHome(t, true)
			tt.setup(h)
			openSearch(h, tt.id)
			selectSearchResult(t, h.search, "dev/"+tt.id)
			if h.search.Selected() != nil {
				t.Fatal("Selected must not return a remote result as a local session")
			}
			h.handleSearchKey(tea.KeyMsg{Type: tea.KeyEnter})
			if got := cursorRemoteID(h); got != "dev/"+tt.id {
				t.Fatalf("cursor on %q, want dev/%s", got, tt.id)
			}
			if h.search.IsVisible() {
				t.Fatal("search still open after Enter")
			}
			if h.err != nil {
				t.Fatalf("unexpected error: %v", h.err)
			}
		})
	}
}

func TestSearchRemote_EnterOnGoneRemoteSessionShowsError(t *testing.T) {
	h := buildSearchRemoteHome(t, true)
	openSearch(h, "api-1")
	selectSearchResult(t, h.search, "dev/api-1")
	h.remoteSessionsMu.Lock()
	h.remoteSessions["dev"] = h.remoteSessions["dev"][:3]
	h.remoteSessionsMu.Unlock()
	before := h.cursor
	h.handleSearchKey(tea.KeyMsg{Type: tea.KeyEnter})
	if h.err == nil || !strings.Contains(h.err.Error(), "api-1") {
		t.Fatalf("want an error naming api-1, got %v", h.err)
	}
	if h.cursor != before {
		t.Fatalf("cursor moved from %d to %d", before, h.cursor)
	}
}

func TestSearchRemote_ScopedGroupSearchExcludesRemote(t *testing.T) {
	h := buildSearchRemoteHome(t, true)
	h.cursor = -1
	for i, fi := range h.flatItems {
		if fi.Type == session.ItemTypeSession && fi.Session != nil && fi.Session.Title == "a1" {
			h.cursor = i
		}
	}
	if h.cursor < 0 {
		t.Fatal("precondition: a1 row not found")
	}
	h.handleMainKey(altKeyMsg('/'))
	if h.search.scopedGroup != "alpha" {
		t.Fatalf("scope %q, want alpha", h.search.scopedGroup)
	}
	if got := searchResultIDs(h.search); len(got) != 2 {
		t.Fatalf("scoped results %v, want only alpha's two local sessions", got)
	}
	// A background refill while scoped must not bring remote results back.
	h.refreshSearchItems()
	if got := searchResultIDs(h.search); len(got) != 2 {
		t.Fatalf("scoped results after refill %v, want only alpha's two local sessions", got)
	}
}

func TestSearchRemote_LocalEnterUnchanged(t *testing.T) {
	for _, on := range []bool{false, true} {
		h := buildSearchRemoteHome(t, on)
		openSearch(h, "b2")
		if _, _, ok := h.search.SelectedRemote(); ok {
			t.Fatalf("on=%v: local query selected a remote result", on)
		}
		want := h.search.Selected()
		if want == nil || want.Title != "b2" {
			t.Fatalf("on=%v: selected %v, want b2", on, want)
		}
		h.handleSearchKey(tea.KeyMsg{Type: tea.KeyEnter})
		if got := cursorSessionID(h); got != want.ID {
			t.Fatalf("on=%v: cursor on %q, want %q", on, got, want.ID)
		}
	}
}

// Results stay grouped by remote in name order with a query too: ranking is
// per remote, so an exact match on a later remote never jumps ahead of an
// earlier remote's fuzzy match.
func TestSearchRemote_ResultsKeepRemoteNameOrder(t *testing.T) {
	h := buildSearchRemoteHome(t, true)
	h.remoteSessionsMu.Lock()
	h.remoteSessions = map[string][]session.RemoteSessionInfo{
		"zeta":  {{ID: "z1", Title: "deploy", Status: "idle", Tool: "claude"}},
		"alpha": {{ID: "a1", Title: "deplox", Status: "idle", Tool: "claude"}, {ID: "a2", Title: "deploy", Status: "idle", Tool: "claude"}},
	}
	h.remoteSessionsMu.Unlock()
	openSearch(h, "deploy")
	want := []string{"alpha/a2", "alpha/a1", "zeta/z1"}
	if got := searchResultIDs(h.search); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("results %v, want %v", got, want)
	}
}

// The local-only openings of the overlay (G with Recall off, Alt+/ with no
// current group) never show remote results, neither left over from an
// earlier `/` nor added by a background refill while open.
func TestSearchRemote_LocalOnlyOpeningsExcludeRemote(t *testing.T) {
	tests := []struct {
		name string
		open func(h *Home)
	}{
		{"G with Recall off", func(h *Home) { h.openGlobalSearch() }},
		{"Alt+/ with no current group", func(h *Home) {
			h.cursor = h.remoteFlatItemIndex("dev", "run-1")
			if h.cursor < 0 {
				t.Fatal("precondition: run-1 row not shown")
			}
			if g := h.currentGroupPath(); g != "" {
				t.Fatalf("precondition: current group %q, want none", g)
			}
			h.openInGroupSearch()
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := buildSearchRemoteHome(t, true)
			delete(h.remoteGroupsCollapsed, "remotes/dev")
			delete(h.remoteGroupsCollapsed, "remotes/dev/work")
			h.rebuildFlatItems()
			openSearch(h, "")
			if !strings.Contains(strings.Join(searchResultIDs(h.search), ","), "dev/") {
				t.Fatal("precondition: / lists remote results")
			}
			h.handleSearchKey(tea.KeyMsg{Type: tea.KeyEsc})

			tt.open(h)
			if !h.search.IsVisible() {
				t.Fatal("search not open")
			}
			assertNoRemote := func(when string) {
				t.Helper()
				got := searchResultIDs(h.search)
				for _, id := range got {
					if strings.Contains(id, "/") {
						t.Fatalf("%s: remote result %s in %v", when, id, got)
					}
				}
				if len(got) != len(h.instances) {
					t.Fatalf("%s: results %v, want the %d local sessions", when, got, len(h.instances))
				}
			}
			assertNoRemote("on open")
			h.refreshSearchItems()
			assertNoRemote("after a background refill")
		})
	}
}
