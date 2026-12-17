package ui

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

var (
	searchBoxStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(ColorAccent).
			Padding(0, 1)

	resultItemStyle = lipgloss.NewStyle().
			Padding(0, 2)

	selectedResultStyle = lipgloss.NewStyle().
				Padding(0, 2).
				Background(ColorAccent).
				Foreground(ColorBg)

	overlayStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(ColorAccent).
			Padding(1, 2)
)

// Search represents the search overlay component
type Search struct {
	input          textinput.Model
	results        []*session.Instance
	cursor         int
	width          int
	height         int
	visible        bool
	allItems       []*session.Instance
	remoteItems    []*session.Instance                    // stand-ins for remote sessions, in remote-name order
	remoteRefs     map[*session.Instance]remoteRef        // stand-in -> the remote session it stands for
	remoteSrc      map[string][]session.RemoteSessionInfo // what the stand-ins were built from, nil when none; kept as given, so pass a copy (searchRemoteSnapshot's is one), as the live h.remoteSessions would compare equal and miss refreshes
	switchToGlobal bool                                   // Flag to signal switch to global search
	scopedGroup    string                                 // Non-empty => filter items to this exact GroupPath (v1.7.60)
	notice         string                                 // why G landed here instead of Recall; drawn under the input until Hide
	localOnly      bool                                   // SetRemoteItems adds nothing until Hide (G fallback, Alt+/ with no group)
	labels         overlayLabels                          // local rows' titles and tools, never read from the Instance in View
}

// NewSearch creates a new search overlay
func NewSearch() *Search {
	ti := newTextInput()
	ti.Placeholder = "Search sessions..."
	ti.Focus()
	ti.CharLimit = 100
	ti.Width = 50

	return &Search{
		input:   ti,
		results: []*session.Instance{},
		cursor:  0,
		visible: false,
	}
}

// remoteRef names the remote session a search stand-in was built from.
type remoteRef struct {
	remote string
	info   session.RemoteSessionInfo
}

// SetLocalOnly keeps remote sessions out of this opening of the overlay,
// background refills included, and drops any already set. Hide clears it.
func (s *Search) SetLocalOnly() {
	s.localOnly = true
	s.SetRemoteItems(nil)
}

// SetRemoteItems sets the remote sessions to search through, keyed by remote
// name, and filters again, so a remote poll can refill an open overlay. The
// query stays, and so does the selected session (a remote one by remote and
// ID, a local one by instance); when it is gone the cursor keeps its index,
// moved up when the results shrank. nil clears them; with nothing to set or
// clear, or the same sessions as last time, it does nothing.
func (s *Search) SetRemoteItems(remotes map[string][]session.RemoteSessionInfo) {
	item := s.selectedItem()
	ref, wasRemote := s.remoteRefs[item]
	if !s.setRemoteItems(remotes) {
		return
	}
	cursor := s.cursor
	s.updateResults()
	for i, r := range s.results {
		got, isRemote := s.remoteRefs[r]
		if (wasRemote && isRemote && got.remote == ref.remote && r.ID == ref.info.ID) || (!wasRemote && r == item) {
			s.cursor = i
			return
		}
	}
	s.cursor = min(cursor, max(len(s.results)-1, 0))
}

// setRemoteItems replaces the remote stand-ins without filtering and reports
// whether there were any before or after. Given the same sessions as last
// time (sameSearchRemotes), it keeps the stand-ins and reports false.
// Archived sessions are left out (the list never shows their rows), and so
// is everything while the search is scoped to a local group or local-only. A
// stand-in's status is the bucket the tree's status filter puts the remote
// row in (remoteMatchesStatus), so the status words find the rows that
// filter shows.
func (s *Search) setRemoteItems(remotes map[string][]session.RemoteSessionInfo) bool {
	if s.scopedGroup != "" || s.localOnly || len(remotes) == 0 {
		remotes = nil
	}
	if sameSearchRemotes(s.remoteSrc, remotes) {
		return false
	}
	had := len(s.remoteItems) > 0
	s.remoteItems = nil
	s.remoteRefs = nil
	s.remoteSrc = remotes
	if remotes == nil {
		return had
	}
	names := make([]string, 0, len(remotes))
	for name := range remotes {
		names = append(names, name)
	}
	sort.Strings(names)
	s.remoteRefs = make(map[*session.Instance]remoteRef)
	for _, name := range names {
		for _, rs := range remotes[name] {
			if rs.Archived {
				continue
			}
			inst := &session.Instance{
				ID:          rs.ID,
				Title:       rs.Title,
				ProjectPath: rs.Path,
				GroupPath:   rs.Group,
				Tool:        rs.Tool,
				Status:      statusBucket(session.Status(rs.Status)),
			}
			s.remoteItems = append(s.remoteItems, inst)
			s.remoteRefs[inst] = remoteRef{remote: name, info: rs}
		}
	}
	return had || len(s.remoteItems) > 0
}

// sameSearchRemotes reports whether a and b hold the same remote sessions in
// the same order, comparing only the fields setRemoteItems and the Enter jump
// read, so a poll that changed nothing the search shows skips the refill.
func sameSearchRemotes(a, b map[string][]session.RemoteSessionInfo) bool {
	if len(a) != len(b) {
		return false
	}
	for name, la := range a {
		lb, ok := b[name]
		if !ok || len(la) != len(lb) {
			return false
		}
		for i := range la {
			x, y := &la[i], &lb[i]
			if x.ID != y.ID || x.Title != y.Title || x.Path != y.Path || x.Group != y.Group ||
				x.Tool != y.Tool || x.Status != y.Status || x.Archived != y.Archived {
				return false
			}
		}
	}
	return true
}

// SetItems sets the full list of items to search through. When a group scope
// has been set via SetScopedGroup, items are filtered to that group before
// storage so background reloads do not leak out-of-group sessions into a
// scoped in-group search session.
func (s *Search) SetItems(items []*session.Instance) {
	if s.scopedGroup != "" {
		filtered := make([]*session.Instance, 0, len(items))
		for _, it := range items {
			if it != nil && it.GroupPath == s.scopedGroup {
				filtered = append(filtered, it)
			}
		}
		s.allItems = filtered
	} else {
		s.allItems = items
	}
	s.updateResults()
}

// SetNotice sets a warning line drawn under the input for as long as the
// overlay is open (G with the Recall index closed). Hide clears it, so a
// later `/` opens the plain filter.
func (s *Search) SetNotice(notice string) {
	s.notice = notice
}

// SetScopedGroup restricts SetItems to a single group path. Pass "" to clear.
func (s *Search) SetScopedGroup(groupPath string) {
	s.scopedGroup = groupPath
}

// SetSize sets the dimensions of the search overlay
func (s *Search) SetSize(width, height int) {
	s.width = width
	s.height = height
}

// Show opens a fresh search, without retaining the previous query or selection.
func (s *Search) Show() {
	s.input.Reset()
	s.updateResults()
	s.visible = true
	s.input.Focus()
	s.switchToGlobal = false
}

// WantsSwitchToGlobal returns true if user pressed Tab to switch to global search
func (s *Search) WantsSwitchToGlobal() bool {
	if s.switchToGlobal {
		s.switchToGlobal = false
		return true
	}
	return false
}

// Hide hides the search overlay and clears any group scope.
func (s *Search) Hide() {
	s.visible = false
	s.input.Blur()
	s.scopedGroup = ""
	s.notice = ""
	s.localOnly = false
}

// IsVisible returns whether the search overlay is visible
func (s *Search) IsVisible() bool {
	return s.visible
}

// Selected returns the currently selected local session, or nil when
// nothing or a remote session (see SelectedRemote) is selected.
func (s *Search) Selected() *session.Instance {
	item := s.selectedItem()
	if _, remote := s.remoteRefs[item]; remote {
		return nil
	}
	return item
}

// SelectedRemote returns the remote name and session of the selected result
// when it is a remote session.
func (s *Search) SelectedRemote() (string, session.RemoteSessionInfo, bool) {
	ref, ok := s.remoteRefs[s.selectedItem()]
	return ref.remote, ref.info, ok
}

func (s *Search) selectedItem() *session.Instance {
	if len(s.results) == 0 {
		return nil
	}
	if s.cursor >= len(s.results) {
		s.cursor = len(s.results) - 1
	}
	return s.results[s.cursor]
}

// Update handles messages for the search overlay
// Returns the updated Search and any command to execute
func (s *Search) Update(msg tea.Msg) (*Search, tea.Cmd) {
	if !s.visible {
		return s, nil
	}

	switch msg := msg.(type) {
	case tea.KeyMsg:
		switch msg.String() {
		case "esc":
			s.Hide()
			return s, nil

		case "enter":
			if len(s.results) > 0 {
				s.Hide()
				// Parent should handle the selection
			}
			return s, nil

		case "up", "ctrl+k":
			if s.cursor > 0 {
				s.cursor--
			}
			return s, nil

		case "down", "ctrl+j":
			if s.cursor < len(s.results)-1 {
				s.cursor++
			}
			return s, nil

		case "tab":
			// Signal to switch to global search
			s.switchToGlobal = true
			s.Hide()
			return s, nil

		default:
			// Update text input
			var cmd tea.Cmd
			s.input, cmd = s.input.Update(msg)
			s.updateResults()
			return s, cmd
		}
	}

	return s, nil
}

// updateResults filters the items based on the current input. Local and
// remote sessions are filtered in one list, local first and then the remotes
// in name order: FilterByQuery ranks by match distance with a stable sort, so
// a closer remote match comes before a weaker local one, and equal matches
// keep local first, then remote-name order.
//
// A local session is matched on the copy overlayLabels.hold takes here on the
// update loop under a lock that is free right now, never on the Instance's
// fields: a web PATCH (WebMutator.UpdateSession) rewrites the title and tool
// from another goroutine (#3639). The results are the instances themselves,
// so Enter acts on the stored session.
func (s *Search) updateResults() {
	s.labels.hold(s.allItems)
	items := s.allItems
	if len(s.remoteItems) > 0 {
		items = make([]*session.Instance, 0, len(s.allItems)+len(s.remoteItems))
		items = append(append(items, s.allItems...), s.remoteItems...)
	}
	s.results = append([]*session.Instance(nil), session.FilterByQueryFields(items, s.input.Value(), s.searchFields)...)
	s.cursor = 0
}

// searchFields is what the filter matches item on: a remote stand-in's own
// copy (built from a remote listing, never written after), else the local
// session's held copy (overlayLabels.searchFields).
func (s *Search) searchFields(item *session.Instance) session.SearchFields {
	if _, remote := s.remoteRefs[item]; remote {
		return session.SearchFields{Title: item.Title, ProjectPath: item.ProjectPath, Tool: item.Tool, Status: item.Status}
	}
	return s.labels.searchFields(item)
}

// View renders the search overlay
func (s *Search) View() string {
	if !s.visible {
		return ""
	}

	// Header
	header := lipgloss.NewStyle().
		Foreground(ColorAccent).
		Bold(true).
		Render("🔍 Local Search (Agent Deck sessions)")

	// Build search input box at a fixed width. If the box's total width
	// (border + padding) exceeds the overlay's content budget, lipgloss
	// hard-wraps the border line and splits a corner glyph onto its own row.
	overlayWidth := searchOverlayWidth(s.width)
	innerWidth := overlayWidth - overlayStyle.GetHorizontalFrameSize() - searchBoxStyle.GetHorizontalFrameSize()
	innerWidth = max(innerWidth, 10)
	// The field draws its prompt, Width cells of text and the cursor cell
	// inside the box's padding; setTextInputWidth re-windows a long query
	// when the overlay narrows (#3494).
	setTextInputWidth(&s.input, max(innerWidth-searchBoxStyle.GetHorizontalPadding()-cellWidth(s.input.Prompt)-1, 1))
	searchBox := searchBoxStyle.Width(innerWidth).Render(s.input.View())

	// Build results list, one row per result: the ten-row window follows the
	// cursor, and on a short terminal renderFittedDialog scrolls these rows
	// around it.
	const maxResults = 10
	start := 0
	if s.cursor >= maxResults {
		start = s.cursor - maxResults + 1
	}
	end := min(start+maxResults, len(s.results))
	resultRows := make([]string, 0, end-start)
	for i := start; i < end; i++ {
		resultRows = append(resultRows, renderSearchResult(s.resultLabel(s.results[i]), s.results[i], s.remoteRefs[s.results[i]].remote, i == s.cursor, overlayWidth-overlayStyle.GetHorizontalFrameSize()-resultItemStyle.GetHorizontalFrameSize()))
	}
	if len(resultRows) == 0 {
		resultRows = []string{""}
	}

	// Show count
	countStr := lipgloss.NewStyle().
		Foreground(ColorTextDim).
		Render("  " + formatCount(len(s.results)))

	// Show filter hint when search is empty
	hintStr := ""
	if s.input.Value() == "" {
		hintStr = lipgloss.NewStyle().
			Foreground(ColorComment).
			Italic(true).
			Render("  Tip: waiting / running / idle to filter by status")
	}
	// The notice (why G opened this overlay) stays for as long as it is
	// open; the footer would be hidden behind the overlay.
	if s.notice != "" {
		notice := lipgloss.NewStyle().
			Foreground(ColorWarning).
			Width(innerWidth + searchBoxStyle.GetHorizontalFrameSize()).
			Render("⚠ " + s.notice)
		if hintStr != "" {
			hintStr = notice + "\n" + hintStr
		} else {
			hintStr = notice
		}
	}

	// Keyboard shortcuts hint, on at most two rows broken between hints so
	// "[Esc] Cancel" never wraps onto a line of its own; [↑↓] Navigate drops
	// out only when even two rows are too narrow.
	keys := renderDialogFooterRows(overlayWidth-overlayStyle.GetHorizontalPadding(), 2, "  ",
		[]string{"  [Enter] Select", "[↑↓] Navigate", "[Tab] Global", "[Esc] Cancel"}, 1)
	keysHint := lipgloss.NewStyle().
		Foreground(ColorComment).
		Render(glueBracketHintGroups(keys))

	// Combine everything
	head := []string{header, "", searchBox}
	if hintStr != "" {
		head = append(head, hintStr)
	}
	sections := dialogSections{
		head:  append(head, ""),
		body:  resultRows,
		focus: s.cursor - start,
		foot:  []string{countStr, keysHint},
	}

	// Wrap in overlay box - responsive width, never taller than the screen
	overlay := renderFittedDialog(overlayStyle.Width(overlayWidth), centeredDialogHeight(s.height), sections)

	// Center in the screen
	return centerInScreen(overlay, s.width, s.height)
}

// resultLabel is the title and tool a result row draws. A remote stand-in is
// the overlay's own copy, built from a remote listing and never written
// after, so its fields are read as they are; a local session's come from
// overlayLabels, never from the Instance, which a web rename writes from
// another goroutine and a status sweep holds locked (#1753).
func (s *Search) resultLabel(item *session.Instance) overlayLabel {
	if _, remote := s.remoteRefs[item]; remote {
		return overlayLabel{title: termtext.CleanField(item.Title), tool: termtext.CleanField(item.Tool), status: item.Status, path: item.ProjectPath}
	}
	return s.labels.label(item)
}

// renderSearchResult draws one result row from its label (title and tool
// cleaned for the terminal, the path tail cleaned here); remote is the
// remote's name for a remote session ("" for a local one) and ends the name,
// so a middle cut keeps it. The project path comes from the label, never the
// live Instance, which a web PATCH or CLI edit rewrites under its lock. The
// group is read from the item: GroupPath is moved under Home.instancesMu, not
// Instance.mu (out of #3639's scope), and is cleaned here like the path.
func renderSearchResult(lbl overlayLabel, item *session.Instance, remote string, selected bool, width int) string {
	name := lbl.title + " (" + lbl.tool + ")"
	if remote != "" {
		name += " @" + remote
	}
	group := termtext.CleanField(item.GroupPath)
	if group == "" {
		group = session.DefaultGroupPath
	}
	pathTail := termtext.CleanField(filepath.Base(strings.TrimRight(lbl.path, string(filepath.Separator))))
	if lbl.path == "" || pathTail == "" {
		pathTail = "?"
	}
	// Give the title the row first. Metadata uses the remaining space and
	// disappears only when even its shortest useful form cannot fit.
	available := max(1, width-4)
	if cellWidth(name) > available {
		keep := available - 1
		head := keep / 2
		name = ansi.Cut(name, 0, head) + "…" + ansi.Cut(name, cellWidth(name)-(keep-head), cellWidth(name))
	}
	meta := ""
	if budget := available - cellWidth(name); budget >= 5 {
		meta = "  " + cellTruncate(group+" · "+pathTail, budget-2, "…")
	}
	prefix := "  "
	if selected {
		prefix = "› "
		meta = lipgloss.NewStyle().Foreground(ColorBg).Background(ColorAccent).Faint(true).Render(meta)
		return selectedResultStyle.Render(prefix + name + meta)
	}
	meta = lipgloss.NewStyle().Foreground(ColorComment).Render(meta)
	return resultItemStyle.Render(prefix + name + meta)
}

// searchOverlayWidth returns the responsive overlay width for a screen width:
// 60 up to 80 columns, growing on a wider terminal (scaledDialogWidth) so a
// result keeps its group and project on the row.
func searchOverlayWidth(screenWidth int) int {
	preferred := scaledDialogWidth(60, dialogMaxWidth, screenWidth)
	if screenWidth > 0 && screenWidth < preferred+10 {
		return max(screenWidth-10, 30)
	}
	return preferred
}

// formatCount formats the result count
func formatCount(count int) string {
	if count == 0 {
		return "No results"
	}
	if count == 1 {
		return "1 result"
	}
	return lipgloss.NewStyle().Bold(true).Render(fmt.Sprintf("%d", count)) + " results"
}

// centerInScreen centers content in the terminal
func centerInScreen(content string, screenWidth, screenHeight int) string {
	lines := strings.Split(content, "\n")
	contentHeight := len(lines)
	contentWidth := 0
	for _, line := range lines {
		// cellWidth (not len): the box lines carry ANSI styling, so byte length
		// over-counts and the dialog ends up shifted left of true center.
		if w := cellWidth(line); w > contentWidth {
			contentWidth = w
		}
	}

	// Calculate vertical padding
	verticalPad := (screenHeight - contentHeight) / 2
	if verticalPad < 0 {
		verticalPad = 0
	}

	// Calculate horizontal padding
	horizontalPad := (screenWidth - contentWidth) / 2
	if horizontalPad < 0 {
		horizontalPad = 0
	}

	// Add vertical padding
	var result strings.Builder
	for i := 0; i < verticalPad; i++ {
		result.WriteString("\n")
	}

	// Add horizontal padding and content
	padding := strings.Repeat(" ", horizontalPad)
	for _, line := range lines {
		result.WriteString(padding + line + "\n")
	}

	return result.String()
}

// restylePlaceholders re-applies the palette's placeholder colour to the
// inputs this Search keeps, after a live theme switch.
func (s *Search) restylePlaceholders() {
	if s == nil {
		return
	}
	restyleTextInput(&s.input)
}
