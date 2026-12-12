package ui

import (
	"errors"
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

// One ranking for local and remote results: a closer match comes first
// wherever it lives, and equal matches keep local first, then remote-name
// order, so an exact remote title is not pushed below weak local matches.
func TestSearchRemote_RankByMatchAcrossLocalAndRemote(t *testing.T) {
	tests := []struct {
		name    string
		locals  map[string]string // local id -> new title
		remotes map[string][]session.RemoteSessionInfo
		want    []string
	}{
		{"equal matches keep remote-name order", nil,
			map[string][]session.RemoteSessionInfo{
				"zeta":  {{ID: "z1", Title: "deploy", Status: "idle", Tool: "claude"}},
				"alpha": {{ID: "a1", Title: "deplox", Status: "idle", Tool: "claude"}, {ID: "a2", Title: "deploy", Status: "idle", Tool: "claude"}},
			},
			[]string{"alpha/a2", "zeta/z1", "alpha/a1"}},
		{"exact remote above weak local, local first among equals",
			map[string]string{"a1": "deplox", "b1": "deploy"},
			map[string][]session.RemoteSessionInfo{
				"zeta":  {{ID: "z1", Title: "deploy", Status: "idle", Tool: "claude"}},
				"alpha": {{ID: "r1", Title: "deplxy", Status: "idle", Tool: "claude"}},
			},
			[]string{"b1", "zeta/z1", "a1", "alpha/r1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := buildSearchRemoteHome(t, true)
			for _, inst := range h.instances {
				inst.ID = inst.Title
				if title, ok := tt.locals[inst.ID]; ok {
					inst.Title = title
				}
			}
			h.remoteSessionsMu.Lock()
			h.remoteSessions = tt.remotes
			h.remoteSessionsMu.Unlock()
			openSearch(h, "deploy")
			if got := searchResultIDs(h.search); strings.Join(got, ",") != strings.Join(tt.want, ",") {
				t.Fatalf("results %v, want %v", got, tt.want)
			}
		})
	}
}

// The status words find the remote sessions the tree's status filter shows
// for the same status (remoteMatchesStatus), a status the TUI has no glyph
// for ("starting") included.
func TestSearchRemote_StatusWordsMatchTreeStatusFilter(t *testing.T) {
	h := buildSearchRemoteHome(t, true)
	remotes := []session.RemoteSessionInfo{
		{ID: "start-1", Title: "start-1", Status: "starting", Tool: "claude"},
		{ID: "wait-1", Title: "wait-1", Status: "waiting", Tool: "claude"},
		{ID: "run-1", Title: "run-1", Status: "running", Tool: "claude"},
		{ID: "idle-1", Title: "idle-1", Status: "idle", Tool: "claude"},
		{ID: "err-1", Title: "err-1", Status: "error", Tool: "claude"},
		{ID: "stop-1", Title: "stop-1", Status: "stopped", Tool: "claude"},
	}
	h.remoteSessionsMu.Lock()
	h.remoteSessions = map[string][]session.RemoteSessionInfo{"dev": remotes}
	h.remoteSessionsMu.Unlock()
	for _, word := range []string{"waiting", "running", "idle", "error", "stopped"} {
		var want []string
		for _, rs := range remotes {
			if h.remoteMatchesStatus(session.Status(word), rs) {
				want = append(want, "dev/"+rs.ID)
			}
		}
		openSearch(h, word)
		var got []string
		for _, id := range searchResultIDs(h.search) {
			if strings.HasPrefix(id, "dev/") {
				got = append(got, id)
			}
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%q: remote results %v, the status filter shows %v", word, got, want)
		}
		h.handleSearchKey(tea.KeyMsg{Type: tea.KeyEsc})
	}
}

// A remote change while `/` is open (a poll, or an action patching or
// dropping a row) refills the remote results: renames show, deleted
// sessions leave, the query stays and the cursor stays on a result.
func TestSearchRemote_OpenOverlayFollowsRemoteChanges(t *testing.T) {
	h := buildSearchRemoteHome(t, true)
	openSearch(h, "")
	selectSearchResult(t, h.search, "dev/api-1")

	h.patchRemoteSession("dev", "api-1", func(rs *session.RemoteSessionInfo) { rs.Title = "api-renamed" })
	if _, rs, ok := h.search.SelectedRemote(); !ok || rs.Title != "api-renamed" {
		t.Fatalf("selected %+v (remote %v) after a rename, want api-1 titled api-renamed", rs, ok)
	}

	h.dropRemoteSession("dev", "api-1")
	got := searchResultIDs(h.search)
	if strings.Contains(strings.Join(got, ","), "dev/api-1") {
		t.Fatalf("dropped session still listed: %v", got)
	}
	if h.search.cursor < 0 || h.search.cursor >= len(got) {
		t.Fatalf("cursor %d outside the %d results", h.search.cursor, len(got))
	}

	h.search.input.SetValue("run")
	h.search.updateResults()
	h.applyRemoteFetch(remoteSessionsFetchedMsg{sessions: map[string][]session.RemoteSessionInfo{
		"dev": {{ID: "run-1", Title: "run-2", Group: "work", Status: "running", Tool: "claude", RemoteName: "dev"}},
	}})
	if v := h.search.input.Value(); v != "run" {
		t.Fatalf("query %q after a poll, want run", v)
	}
	if _, rs, ok := h.search.SelectedRemote(); !ok || rs.Title != "run-2" {
		t.Fatalf("selected %+v (remote %v) after a poll, want run-1 titled run-2", rs, ok)
	}
}

// A poll that adds a row above the selected result while `/` is open keeps
// the cursor on the same session, a remote one by remote and ID, a local one
// by instance, rather than on whatever row now sits at its old index.
func TestSearchRemote_RefillKeepsSelectionByIdentity(t *testing.T) {
	tests := []struct {
		name    string
		locals  map[string]string // local id -> new title
		query   string
		sel     string
		fetched []session.RemoteSessionInfo
	}{
		{"remote result, row added above", nil, "", "dev/api-1",
			append([]session.RemoteSessionInfo{{ID: "new-1", Title: "new-1", Group: "work", Status: "idle", Tool: "claude", RemoteName: "dev"}}, remoteFocusSessions()...)},
		{"local result, closer remote match added above", map[string]string{"b1": "deplox"}, "deploy", "b1",
			append(remoteFocusSessions(), session.RemoteSessionInfo{ID: "d1", Title: "deploy", Group: "work", Status: "idle", Tool: "claude", RemoteName: "dev"})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := buildSearchRemoteHome(t, true)
			for _, inst := range h.instances {
				inst.ID = inst.Title
				if title, ok := tt.locals[inst.ID]; ok {
					inst.Title = title
				}
			}
			openSearch(h, tt.query)
			selectSearchResult(t, h.search, tt.sel)
			h.applyRemoteFetch(remoteSessionsFetchedMsg{sessions: map[string][]session.RemoteSessionInfo{"dev": tt.fetched}})
			got := searchResultIDs(h.search)
			if h.search.cursor < 0 || h.search.cursor >= len(got) {
				t.Fatalf("cursor %d outside the results %v", h.search.cursor, got)
			}
			if got[h.search.cursor] != tt.sel {
				t.Fatalf("selected %s after the poll (results %v), want %s", got[h.search.cursor], got, tt.sel)
			}
		})
	}
}

// A poll that brings the same remote sessions (only fields the search does
// not use changed) leaves the open overlay's stand-ins as they are instead
// of rebuilding them and filtering again.
func TestSearchRemote_UnchangedRefillKeepsStandIns(t *testing.T) {
	h := buildSearchRemoteHome(t, true)
	openSearch(h, "")
	before := append([]*session.Instance(nil), h.search.results...)
	selectSearchResult(t, h.search, "dev/api-1")

	same := remoteFocusSessions()
	for i := range same {
		same[i].RemoteName = "dev"
		same[i].CreatedAt = "2026-01-01T00:00:00Z"
	}
	h.applyRemoteFetch(remoteSessionsFetchedMsg{sessions: map[string][]session.RemoteSessionInfo{"dev": same}})

	if len(h.search.results) != len(before) {
		t.Fatalf("%d results after an unchanged poll, want %d", len(h.search.results), len(before))
	}
	for i, r := range h.search.results {
		if r != before[i] {
			t.Fatalf("result %d (%s) rebuilt by a poll that changed nothing the search uses", i, r.ID)
		}
	}
	if _, rs, ok := h.search.SelectedRemote(); !ok || rs.ID != "api-1" {
		t.Fatalf("selected %+v (remote %v), want api-1", rs, ok)
	}
}

// A poll that drops the selected remote session while `/` is open leaves
// the cursor at its index, moved up when it was the last result, and Enter
// then lands on the result shown there, never on the gone session's row.
func TestSearchRemote_RefillDropsSelectedFallsBackToIndex(t *testing.T) {
	tests := []struct {
		name string
		pick func(n int) int // index of the result to select and drop
	}{
		{"middle result", func(n int) int { return 1 }},
		{"last result", func(n int) int { return n - 1 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := buildSearchRemoteHome(t, true)
			openSearch(h, "-1")
			ids := searchResultIDs(h.search)
			if len(ids) < 3 {
				t.Fatalf("precondition: want at least 3 results, got %v", ids)
			}
			for _, id := range ids {
				if !strings.HasPrefix(id, "dev/") {
					t.Fatalf("precondition: want only remote results, got %v", ids)
				}
			}
			idx := tt.pick(len(ids))
			dropped := ids[idx]
			selectSearchResult(t, h.search, dropped)

			var fetched []session.RemoteSessionInfo
			for _, rs := range remoteFocusSessions() {
				if "dev/"+rs.ID != dropped {
					rs.RemoteName = "dev"
					fetched = append(fetched, rs)
				}
			}
			h.applyRemoteFetch(remoteSessionsFetchedMsg{sessions: map[string][]session.RemoteSessionInfo{"dev": fetched}})

			got := searchResultIDs(h.search)
			if len(got) != len(ids)-1 {
				t.Fatalf("results %v after dropping %s from %v", got, dropped, ids)
			}
			want := min(idx, len(got)-1)
			if h.search.cursor != want {
				t.Fatalf("cursor %d after dropping %s (results %v), want %d", h.search.cursor, dropped, got, want)
			}
			wantID := got[want]
			if wantID == dropped {
				t.Fatalf("dropped %s still selected", dropped)
			}

			h.handleSearchKey(tea.KeyMsg{Type: tea.KeyEnter})
			if h.err != nil {
				t.Fatalf("unexpected error: %v", h.err)
			}
			if got := cursorRemoteID(h); got != wantID {
				t.Fatalf("Enter landed on %q, want %s", got, wantID)
			}
		})
	}
}

// After a poll that changed nothing the search uses was skipped, a poll that
// changes a field it does use (the title) still rebuilds the stand-ins: the
// new title is what the overlay shows and what the query matches.
func TestSearchRemote_ChangedRefillAfterSkipRebuilds(t *testing.T) {
	h := buildSearchRemoteHome(t, true)
	openSearch(h, "")
	selectSearchResult(t, h.search, "dev/api-1")
	before := append([]*session.Instance(nil), h.search.results...)

	poll := func(edit func(rs *session.RemoteSessionInfo)) {
		fetched := remoteFocusSessions()
		for i := range fetched {
			fetched[i].RemoteName = "dev"
			if fetched[i].ID == "api-1" {
				edit(&fetched[i])
			}
		}
		h.applyRemoteFetch(remoteSessionsFetchedMsg{sessions: map[string][]session.RemoteSessionInfo{"dev": fetched}})
	}

	poll(func(rs *session.RemoteSessionInfo) { rs.CreatedAt = "2026-01-01T00:00:00Z" })
	for i, r := range h.search.results {
		if i >= len(before) || r != before[i] {
			t.Fatalf("precondition: unchanged poll rebuilt result %d (%s)", i, r.ID)
		}
	}

	poll(func(rs *session.RemoteSessionInfo) { rs.Title = "api-renamed" })
	if _, rs, ok := h.search.SelectedRemote(); !ok || rs.ID != "api-1" || rs.Title != "api-renamed" {
		t.Fatalf("selected %+v (remote %v), want api-1 titled api-renamed", rs, ok)
	}
	if r := h.search.results[h.search.cursor]; r.Title != "api-renamed" {
		t.Fatalf("selected stand-in titled %q, want api-renamed", r.Title)
	}
	h.search.SetSize(120, 40)
	if view := stripAnsi(h.search.View()); !strings.Contains(view, "api-renamed") {
		t.Fatalf("renamed title not shown:\n%s", view)
	}

	h.search.input.SetValue("renamed")
	h.search.updateResults()
	if got := searchResultIDs(h.search); strings.Join(got, ",") != "dev/api-1" {
		t.Fatalf("query renamed found %v, want dev/api-1", got)
	}
}

// Remote stand-ins exist only while the overlay is open: a reload with it
// closed builds none, and the first reload after closing it drops the last
// opening's (Hide itself keeps them, and every opening rebuilds them).
func TestSearchRemote_ClosedOverlayBuildsNoRemoteItems(t *testing.T) {
	h := buildSearchRemoteHome(t, true)
	h.refreshSearchItems()
	if n := len(h.search.remoteRefs); n != 0 {
		t.Fatalf("%d remote stand-ins built with the overlay closed", n)
	}
	openSearch(h, "")
	if len(h.search.remoteRefs) == 0 {
		t.Fatal("precondition: / lists remote results")
	}
	h.handleSearchKey(tea.KeyMsg{Type: tea.KeyEsc})
	h.refreshSearchItems()
	h.patchRemoteSession("dev", "api-1", func(rs *session.RemoteSessionInfo) { rs.Title = "api-renamed" })
	if n := len(h.search.remoteRefs); n != 0 {
		t.Fatalf("%d remote stand-ins kept after closing the overlay", n)
	}
	openSearch(h, "api-renamed")
	if got := searchResultIDs(h.search); strings.Join(got, ",") != "dev/api-1" {
		t.Fatalf("reopened results %v, want dev/api-1", got)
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

// #3507 follow-up: the two remote cache changes that redrew without the
// search refill (a confirmed move, a refused rename's revert) left an open
// `/` overlay showing the old group or title until the next poll.
func TestSearchRemote_OpenOverlayFollowsMoveAndRenameRevert(t *testing.T) {
	t.Run("move", func(t *testing.T) {
		h := buildSearchRemoteHome(t, true)
		openSearch(h, "")
		selectSearchResult(t, h.search, "dev/api-1")
		_, _ = h.Update(remoteMoveResultMsg{remoteName: "dev", sessionID: "api-1", groupPath: "moved-here"})
		if _, rs, ok := h.search.SelectedRemote(); !ok || rs.Group != "moved-here" {
			t.Fatalf("selected %+v (remote %v) after a confirmed move, want api-1 in group moved-here", rs, ok)
		}
	})
	t.Run("rename revert", func(t *testing.T) {
		h := buildSearchRemoteHome(t, true)
		openSearch(h, "")
		selectSearchResult(t, h.search, "dev/api-1")
		_, _ = h.Update(remoteRenameResultMsg{remoteName: "dev", sessionID: "api-1",
			oldTitle: "api-before", newTitle: "api-after", err: errors.New("refused")})
		if _, rs, ok := h.search.SelectedRemote(); !ok || rs.Title != "api-before" {
			t.Fatalf("selected %+v (remote %v) after a refused rename, want api-1 titled api-before", rs, ok)
		}
	})
}
