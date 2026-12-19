package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

// EditPathsDialog allows editing the repo paths of an existing multi-repo session.
type EditPathsDialog struct {
	visible      bool
	width        int
	height       int
	sessionID    string
	sessionTitle string

	paths         []string // editable path list
	originalPaths []string // snapshot at Show() for change detection
	pathCursor    int
	editing       bool
	pathInput     textinput.Model
	pathCycler    session.CompletionCycler

	pathSuggestions       []string
	allPathSuggestions    []string
	pathSuggestionCursor  int
	suggestionNavigated   bool
	suggestionsLineOffset int

	validationErr string
}

func NewEditPathsDialog() *EditPathsDialog {
	pi := newTextInput()
	pi.Placeholder = "/path/to/repo"
	pi.CharLimit = 512
	return &EditPathsDialog{pathInput: pi}
}

func (d *EditPathsDialog) Show(inst *session.Instance, pathSuggestions []string) {
	d.visible = true
	d.sessionID = inst.ID
	d.sessionTitle = inst.GetTitleThreadSafe() // a web rename writes it under the lock (#3639)
	d.validationErr = ""

	// Resolve symlinks back to original paths for display.
	// MultiRepoTempDir contains symlinks; resolve them for the user.
	var realPaths []string
	// The first path under the session's lock: a web edit writes it (#3639).
	for _, p := range append([]string{inst.GetProjectPathThreadSafe()}, inst.AdditionalPaths...) {
		if target, err := filepath.EvalSymlinks(p); err == nil {
			realPaths = append(realPaths, target)
		} else {
			realPaths = append(realPaths, p)
		}
	}
	// Collapse home dir to ~ for readability
	for i, p := range realPaths {
		realPaths[i] = collapseHome(p)
	}

	d.paths = realPaths
	// Snapshot in the same canonical (resolved, absolute) form that
	// HasChanged compares against, not the "~/..." display form.
	d.originalPaths = d.cleanedPaths()
	d.pathCursor = 0
	d.editing = false
	d.pathInput.Blur()
	d.allPathSuggestions = pathSuggestions
	d.pathSuggestions = nil
	d.pathSuggestionCursor = 0
	d.suggestionNavigated = false
}

// collapseHome shortens a path under $HOME to "~/..." for display. It only
// matches at a path boundary, so HOME=/home/ash leaves /home/ashesh alone.
func collapseHome(p string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return p
	}
	if p == home {
		return "~"
	}
	if strings.HasPrefix(p, home+string(os.PathSeparator)) {
		return "~" + p[len(home):]
	}
	return p
}

func (d *EditPathsDialog) Hide() {
	d.visible = false
	d.editing = false
	d.pathInput.Blur()
	d.validationErr = ""
}

func (d *EditPathsDialog) IsVisible() bool      { return d.visible }
func (d *EditPathsDialog) IsEditing() bool      { return d.editing }
func (d *EditPathsDialog) GetSessionID() string { return d.sessionID }

func (d *EditPathsDialog) SetSize(w, h int) {
	d.width = w
	d.height = h
}

// HasChanged returns true if paths differ from the original set.
func (d *EditPathsDialog) HasChanged() bool {
	cleaned := d.cleanedPaths()
	if len(cleaned) != len(d.originalPaths) {
		return true
	}
	for i, p := range cleaned {
		if p != d.originalPaths[i] {
			return true
		}
	}
	return false
}

// GetPaths returns the validated, expanded, non-empty path list.
func (d *EditPathsDialog) GetPaths() []string {
	return d.cleanedPaths()
}

func (d *EditPathsDialog) cleanedPaths() []string {
	var out []string
	seen := make(map[string]bool)
	for _, p := range d.paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		// #1706: these paths are persisted as project_path / additional_paths,
		// so they must be absolute — a relative entry is validated against the
		// TUI's cwd here but read back by tmux, the Claude slug and the #1731
		// hook-cwd check, which each resolve it differently. Resolving before
		// the dedupe also stops "repo" and "./repo" from becoming two entries
		// for one directory.
		expanded, resErr := session.ResolveProjectPath(p)
		if resErr != nil {
			// Only reachable when this process has no usable cwd, so there is
			// nothing to anchor a relative entry to. Dropping it here surfaces
			// as Validate's "requires at least 2 paths" rather than persisting a
			// path that resolves differently for every reader.
			continue
		}
		if seen[expanded] {
			continue
		}
		seen[expanded] = true
		out = append(out, expanded)
	}
	return out
}

// Validate checks the current paths. Returns error string or "".
func (d *EditPathsDialog) Validate() string {
	cleaned := d.cleanedPaths()
	if len(cleaned) < 2 {
		return "Multi-repo requires at least 2 paths"
	}
	for _, p := range cleaned {
		if info, err := os.Stat(p); err != nil || !info.IsDir() {
			return fmt.Sprintf("Path not found: %s", collapseHome(p))
		}
	}
	return ""
}

// filterPathSuggestions filters the corpus against the current input.
// Matching is fuzzy (shared with NewDialog/GroupDialog); path-shaped queries
// additionally pull live filesystem subdirectory completions.
func (d *EditPathsDialog) filterPathSuggestions() {
	input := strings.TrimSpace(d.pathInput.Value())
	if input == "" {
		d.pathSuggestions = d.allPathSuggestions
		return
	}
	d.pathSuggestions = filterPathSuggestions(d.allPathSuggestions, input)
}

func (d *EditPathsDialog) Update(msg tea.Msg) (*EditPathsDialog, tea.Cmd) {
	if !d.visible {
		return d, nil
	}

	keyMsg, ok := msg.(tea.KeyMsg)
	if !ok {
		return d, nil
	}

	key := keyMsg.String()

	if d.editing {
		switch key {
		case "esc":
			d.editing = false
			d.pathInput.Blur()
			return d, nil

		case "enter":
			d.paths[d.pathCursor] = strings.TrimSpace(d.pathInput.Value())
			d.editing = false
			d.pathInput.Blur()
			d.pathCycler.Reset()
			return d, nil

		case "tab":
			if d.suggestionNavigated && d.pathSuggestionCursor < len(d.pathSuggestions) {
				d.pathInput.SetValue(d.pathSuggestions[d.pathSuggestionCursor])
				d.pathInput.SetCursor(len(d.pathInput.Value()))
				d.suggestionNavigated = false
				d.filterPathSuggestions()
				return d, nil
			}
			// Tab completion via cycler (same logic as newdialog)
			if d.pathCycler.IsActive() {
				d.pathInput.SetValue(d.pathCycler.Next())
				d.pathInput.SetCursor(len(d.pathInput.Value()))
			} else {
				matches, err := session.GetDirectoryCompletions(d.pathInput.Value())
				if err == nil && len(matches) > 0 {
					d.pathCycler.SetMatches(matches)
					d.pathInput.SetValue(d.pathCycler.Next())
					d.pathInput.SetCursor(len(d.pathInput.Value()))
				}
			}
			d.filterPathSuggestions()
			return d, nil

		case "ctrl+n":
			if len(d.pathSuggestions) > 0 {
				d.pathSuggestionCursor = (d.pathSuggestionCursor + 1) % len(d.pathSuggestions)
				d.suggestionNavigated = true
			}
			return d, nil

		case "ctrl+p":
			if len(d.pathSuggestions) > 0 {
				d.pathSuggestionCursor = (d.pathSuggestionCursor - 1 + len(d.pathSuggestions)) % len(d.pathSuggestions)
				d.suggestionNavigated = true
			}
			return d, nil

		case "ctrl+w", "alt+backspace":
			// Path-aware backward word delete; default bubbles behaviour
			// wipes the whole field for spaceless paths. Issue #896.
			deleteWordBackwardPath(&d.pathInput)
			d.pathCycler.Reset()
			d.suggestionNavigated = false
			d.pathSuggestionCursor = 0
			d.filterPathSuggestions()
			return d, nil

		default:
			d.pathInput, _ = d.pathInput.Update(msg)
			d.pathCycler.Reset()
			d.suggestionNavigated = false
			d.pathSuggestionCursor = 0
			d.filterPathSuggestions()
			return d, nil
		}
	}

	// Not editing
	switch key {
	case "down", "j":
		if d.pathCursor < len(d.paths)-1 {
			d.pathCursor++
		}
	case "up", "k":
		if d.pathCursor > 0 {
			d.pathCursor--
		}

	case "enter":
		// Start editing selected path
		d.editing = true
		d.pathInput.SetValue(d.paths[d.pathCursor])
		d.pathInput.SetCursor(len(d.pathInput.Value()))
		d.pathInput.Focus()
		d.pathCycler.Reset()
		d.suggestionNavigated = false
		d.pathSuggestionCursor = 0
		d.filterPathSuggestions()

	case "a":
		// Add new path, pre-fill with parent directory of last path
		defaultPath := ""
		for i := len(d.paths) - 1; i >= 0; i-- {
			if p := strings.TrimSpace(d.paths[i]); p != "" {
				defaultPath = filepath.Dir(session.ExpandPath(p))
				if defaultPath != "" && defaultPath != "." {
					defaultPath = collapseHome(defaultPath)
					defaultPath += string(os.PathSeparator)
				} else {
					defaultPath = ""
				}
				break
			}
		}
		d.paths = append(d.paths, defaultPath)
		d.pathCursor = len(d.paths) - 1
		d.editing = true
		d.pathInput.SetValue(defaultPath)
		d.pathInput.SetCursor(len(defaultPath))
		d.pathInput.Focus()
		d.pathCycler.Reset()
		d.suggestionNavigated = false
		d.pathSuggestionCursor = 0
		d.filterPathSuggestions()

	case "d":
		// Remove path (minimum 2 for multi-repo)
		if len(d.paths) > 2 {
			d.paths = append(d.paths[:d.pathCursor], d.paths[d.pathCursor+1:]...)
			if d.pathCursor >= len(d.paths) {
				d.pathCursor = len(d.paths) - 1
			}
		}
	}

	return d, nil
}

func (d *EditPathsDialog) View() string {
	if !d.visible {
		return ""
	}

	titleStyle := lipgloss.NewStyle().Bold(true).Foreground(ColorCyan).MarginBottom(1)
	labelStyle := lipgloss.NewStyle().Foreground(ColorText)
	activeLabelStyle := lipgloss.NewStyle().Foreground(ColorCyan).Bold(true)
	dimStyle := lipgloss.NewStyle().Foreground(ColorComment)

	// 60 up to 80 columns, wider on a wider terminal so long repo paths
	// are not cut; the path field is sized from it.
	dialogWidth := scaledDialogWidth(60, dialogMaxWidth, d.width)
	if d.width > 0 && d.width < dialogWidth+10 {
		dialogWidth = d.width - 10
		if dialogWidth < 40 {
			dialogWidth = 40
		}
	}

	dialogStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ColorCyan).
		Background(ColorSurface).
		Padding(2, 4).
		Width(dialogWidth)

	// Inner content width: dialogWidth minus border (2) minus padding (8)
	innerWidth := dialogWidth - 10
	if innerWidth < 20 {
		innerWidth = 20
	}

	var content strings.Builder

	content.WriteString(titleStyle.Render("Edit Multi-Repo Paths"))
	content.WriteString("\n")
	sessionLabel := fmt.Sprintf("  session: %s", termtext.CleanField(d.sessionTitle))
	sessionLabel = truncateDisplay(sessionLabel, innerWidth, "…")
	content.WriteString(dimStyle.Render(sessionLabel))
	content.WriteString("\n\n")

	content.WriteString(activeLabelStyle.Render("▶ Paths:"))
	content.WriteString("\n")

	for i, p := range d.paths {
		isSelected := i == d.pathCursor
		prefix := "    "
		if isSelected {
			prefix = "  ▸ "
		}
		labelPrefix := fmt.Sprintf("%s%d. ", prefix, i+1)
		if isSelected && d.editing {
			// Constrain textinput width to fit inside the dialog frame:
			// the field draws its prompt, Width cells and the cursor cell.
			// setTextInputWidth re-windows a long path when the dialog
			// narrows (#3494).
			inputWidth := innerWidth - lipgloss.Width(labelPrefix) - cellWidth(d.pathInput.Prompt) - 1
			if inputWidth < 10 {
				inputWidth = 10
			}
			setTextInputWidth(&d.pathInput, inputWidth)
			content.WriteString(labelPrefix)
			content.WriteString(d.pathInput.View())
			content.WriteString("\n")
		} else {
			display := termtext.CleanField(p)
			if display == "" {
				display = "(empty)"
			}
			// Truncate path to fit within the dialog frame
			display = truncateDisplayLeft(display, innerWidth-lipgloss.Width(labelPrefix), "…")
			if isSelected {
				content.WriteString(lipgloss.NewStyle().Foreground(ColorCyan).Bold(true).Render(
					labelPrefix + display))
			} else {
				content.WriteString(dimStyle.Render(
					labelPrefix + display))
			}
			content.WriteString("\n")
		}
	}
	hint := "    [a: add, d: remove, enter: edit, ↑↓: navigate]"
	hint = truncateDisplay(hint, innerWidth, "")
	content.WriteString(dimStyle.Render(hint))
	content.WriteString("\n")

	// Record line offset for suggestions overlay
	d.suggestionsLineOffset = strings.Count(content.String(), "\n")

	if d.validationErr != "" {
		content.WriteString("\n")
		errStyle := lipgloss.NewStyle().Foreground(ColorRed).Bold(true)
		content.WriteString(errStyle.Render("  ⚠ " + d.validationErr))
	}

	content.WriteString("\n")

	_ = labelStyle // used above

	helpStyle := lipgloss.NewStyle().Foreground(ColorComment).MarginTop(1)
	content.WriteString(helpStyle.Render("Enter confirm │ Esc cancel"))

	dialog := dialogStyle.Render(content.String())

	placed := lipgloss.Place(d.width, d.height, lipgloss.Center, lipgloss.Center, dialog)

	// Overlay path suggestions
	if d.editing && len(d.pathSuggestions) > 0 {
		suggestionsOverlay := d.renderSuggestionsDropdown()
		if suggestionsOverlay != "" {
			dialogHeight := lipgloss.Height(dialog)
			dialogWidth := lipgloss.Width(dialog)
			topRow := (d.height - dialogHeight) / 2
			leftCol := (d.width - dialogWidth) / 2
			overlayRow := topRow + 1 + 2 + d.suggestionsLineOffset
			overlayCol := leftCol + 1 + 4

			placed = overlayDropdown(placed, suggestionsOverlay, overlayRow, overlayCol)
		}
	}

	return placed
}

func (d *EditPathsDialog) renderSuggestionsDropdown() string {
	if !d.editing || len(d.pathSuggestions) == 0 {
		return ""
	}

	menuBg := dropdownMenuBg()
	suggestionStyle := lipgloss.NewStyle().Foreground(ColorComment).Background(menuBg)
	selectedStyle := lipgloss.NewStyle().Foreground(ColorCyan).Bold(true).Background(menuBg)

	maxShow := 5
	total := len(d.pathSuggestions)
	startIdx := 0
	endIdx := total
	if total > maxShow {
		startIdx = d.pathSuggestionCursor - maxShow/2
		if startIdx < 0 {
			startIdx = 0
		}
		endIdx = startIdx + maxShow
		if endIdx > total {
			endIdx = total
			startIdx = endIdx - maxShow
		}
	}

	var b strings.Builder

	if startIdx > 0 {
		b.WriteString(suggestionStyle.Render(fmt.Sprintf("  ↑ %d more above", startIdx)))
		b.WriteString("\n")
	}

	for i := startIdx; i < endIdx; i++ {
		if i > startIdx {
			b.WriteString("\n")
		}
		style := suggestionStyle
		prefix := "  "
		if i == d.pathSuggestionCursor {
			style = selectedStyle
			prefix = "▶ "
		}
		b.WriteString(style.Render(prefix + d.pathSuggestions[i]))
	}

	if endIdx < total {
		b.WriteString("\n")
		b.WriteString(suggestionStyle.Render(fmt.Sprintf("  ↓ %d more below", total-endIdx)))
	}

	var footerText string
	if len(d.pathSuggestions) < len(d.allPathSuggestions) {
		footerText = fmt.Sprintf(" %d/%d matching │ ^N/^P cycle │ Tab accept ",
			len(d.pathSuggestions), len(d.allPathSuggestions))
	} else {
		footerText = " ^N/^P cycle │ Tab accept "
	}
	b.WriteString("\n")
	b.WriteString(lipgloss.NewStyle().Foreground(ColorBorder).Background(menuBg).Render(footerText))

	menuStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ColorBorder).
		Background(menuBg).
		Padding(0, 1)

	return menuStyle.Render(b.String())
}

// restylePlaceholders re-applies the palette's placeholder colour to the
// inputs this EditPathsDialog keeps, after a live theme switch.
func (d *EditPathsDialog) restylePlaceholders() {
	if d == nil {
		return
	}
	restyleTextInput(&d.pathInput)
}
