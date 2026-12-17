package ui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// SessionPickerDialog presents a list of sessions for the user to select from.
// Used by the "x" (send output) feature to pick a target session.
type SessionPickerDialog struct {
	visible       bool
	width, height int
	sessions      []*session.Instance // Filtered target sessions (excludes source)
	cursor        int
	sourceSession *session.Instance
	labels        overlayLabels // titles, tools and statuses, never read from an Instance in View
}

// sessionPickerBaseWidth is the picker's width when its rows are short on a
// terminal of up to 80 columns (past that it grows with the terminal,
// scaledDialogWidth); sessionPickerMaxWidth caps how wide it grows, with the
// terminal or to fit a long session title.
const (
	sessionPickerBaseWidth = 44
	sessionPickerMaxWidth  = dialogMaxWidth
)

// NewSessionPickerDialog creates a new session picker dialog.
func NewSessionPickerDialog() *SessionPickerDialog {
	return &SessionPickerDialog{}
}

// Show opens the picker with the source session and its targets (from the
// `x` key, Home.getOtherActiveSessions). It drops the source, and any target
// whose current status is error or stopped. That status is read only if the
// target's lock is free right now, so Show never waits (#1753); a busy
// target stays, and sendOutputToSession checks it again before sending. The
// labels (render snapshot or held copy) give display text only: a status in
// them can be older than the session's, so it never decides a target. The
// source's label is held with the targets', so View names a source the
// snapshot has not seen yet, again without waiting on its lock.
func (d *SessionPickerDialog) Show(source *session.Instance, targets []*session.Instance) {
	d.visible = true
	d.sourceSession = source
	d.cursor = 0
	d.labels.hold(append([]*session.Instance{source}, targets...))

	d.sessions = nil
	for _, inst := range targets {
		if inst == nil || inst.ID == source.ID {
			continue
		}
		if st, ok := inst.TryStatusThreadSafe(); ok && sendTargetInactive(st) {
			continue
		}
		d.sessions = append(d.sessions, inst)
	}
}

// Hide closes the dialog and resets state.
func (d *SessionPickerDialog) Hide() {
	d.visible = false
	d.cursor = 0
	d.sourceSession = nil
	d.sessions = nil
}

// IsVisible returns whether the dialog is currently shown.
func (d *SessionPickerDialog) IsVisible() bool {
	return d.visible
}

// SetSize updates the dialog dimensions for centering.
func (d *SessionPickerDialog) SetSize(w, h int) {
	d.width = w
	d.height = h
}

// GetSelected returns the session at the current cursor position, or nil.
func (d *SessionPickerDialog) GetSelected() *session.Instance {
	if len(d.sessions) == 0 || d.cursor >= len(d.sessions) {
		return nil
	}
	return d.sessions[d.cursor]
}

// GetSource returns the source session.
func (d *SessionPickerDialog) GetSource() *session.Instance {
	return d.sourceSession
}

// Update handles key events for the picker.
func (d *SessionPickerDialog) Update(msg tea.KeyMsg) (*SessionPickerDialog, tea.Cmd) {
	if !d.visible {
		return d, nil
	}

	switch msg.String() {
	case "j", "down":
		if len(d.sessions) > 0 {
			d.cursor = (d.cursor + 1) % len(d.sessions)
		}
	case "k", "up":
		if len(d.sessions) > 0 {
			d.cursor = (d.cursor - 1 + len(d.sessions)) % len(d.sessions)
		}
	case "esc":
		d.Hide()
	case "enter":
		// Selection confirmed: parent handles the action
	}

	return d, nil
}

// View renders the session picker dialog.
func (d *SessionPickerDialog) View() string {
	if !d.visible {
		return ""
	}

	// Styles
	titleStyle := lipgloss.NewStyle().
		Bold(true).
		Foreground(ColorAccent)

	sourceStyle := lipgloss.NewStyle().
		Foreground(ColorTextDim).
		MarginBottom(1)

	selectedStyle := lipgloss.NewStyle().
		Foreground(ColorAccent).
		Bold(true)

	normalStyle := lipgloss.NewStyle().
		Foreground(ColorText)

	footerStyle := lipgloss.NewStyle().
		Foreground(ColorComment).
		Italic(true)

	// Build content
	var lines []string
	lines = append(lines, titleStyle.Render("Send Output To..."))

	sourceName := "unknown"
	if d.sourceSession != nil {
		sourceName = d.labels.label(d.sourceSession).title
	}
	lines = append(lines, sourceStyle.Render(fmt.Sprintf("Source: \"%s\"", sourceName)))
	lines = append(lines, "")

	if len(d.sessions) == 0 {
		lines = append(lines, normalStyle.Render("No sessions available"))
	} else {
		for i, inst := range d.sessions {
			lbl := d.labels.label(inst)
			indicator := statusIndicator(lbl.status)
			tool := ""
			if lbl.tool != "" {
				tool = fmt.Sprintf(" (%s)", lbl.tool)
			}

			label := fmt.Sprintf("%s %s%s", indicator, lbl.title, tool)
			if i == d.cursor {
				lines = append(lines, "> "+selectedStyle.Render(label))
			} else {
				lines = append(lines, "  "+normalStyle.Render(label))
			}
		}
	}

	lines = append(lines, "")
	lines = append(lines, footerStyle.Render("Enter send | Esc cancel | j/k navigate"))

	content := strings.Join(lines, "\n")

	// Dialog box: the terminal-scaled width, or as wide as its widest row
	// (capped) so a descriptive session title does not wrap, then clamped
	// to the terminal.
	base := scaledDialogWidth(sessionPickerBaseWidth, sessionPickerMaxWidth, d.width)
	dialogWidth := fitDialogWidth(contentDialogWidth(base, sessionPickerMaxWidth, lipgloss.Width(content)), 30, d.width)

	box := DialogBoxStyle.
		Width(dialogWidth).
		Render(content)

	return centerInScreen(box, d.width, d.height)
}

// statusIndicator returns the status symbol for a session.
func statusIndicator(status session.Status) string {
	switch status {
	case session.StatusRunning:
		return lipgloss.NewStyle().Foreground(ColorGreen).Render("●")
	case session.StatusWaiting:
		return lipgloss.NewStyle().Foreground(ColorYellow).Render("◐")
	case session.StatusIdle:
		return lipgloss.NewStyle().Foreground(ColorTextDim).Render("○")
	default:
		return lipgloss.NewStyle().Foreground(ColorRed).Render("✕")
	}
}
