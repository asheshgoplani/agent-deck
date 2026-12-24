package ui

import (
	"fmt"
	"sort"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

// sendOutputEndpoint identifies a local session or one session on a
// configured remote, the source or a target of the "x" send-output picker.
type sendOutputEndpoint struct {
	local      *session.Instance
	remoteName string
	remote     *session.RemoteSessionInfo
}

func localOutputEndpoint(inst *session.Instance) sendOutputEndpoint {
	return sendOutputEndpoint{local: inst}
}

func remoteOutputEndpoint(remoteName string, rs *session.RemoteSessionInfo) sendOutputEndpoint {
	if rs == nil {
		return sendOutputEndpoint{remoteName: remoteName}
	}
	copied := *rs
	return sendOutputEndpoint{remoteName: remoteName, remote: &copied}
}

func (e sendOutputEndpoint) isRemote() bool { return e.remote != nil }

func (e sendOutputEndpoint) valid() bool {
	if e.isRemote() {
		return e.remoteName != "" && session.ValidRemoteSessionID(e.remote.ID)
	}
	return e.local != nil
}

func (e sendOutputEndpoint) title() string {
	if e.isRemote() {
		return e.remote.Title
	}
	if e.local != nil {
		return e.local.GetTitleThreadSafe()
	}
	return ""
}

func (d *SessionPickerDialog) endpointLabel(e sendOutputEndpoint) overlayLabel {
	if !e.isRemote() {
		return d.labels.label(e.local)
	}
	return overlayLabel{
		title:  termtext.CleanField(e.remote.Title),
		tool:   termtext.CleanField(e.remote.Tool),
		status: session.Status(strings.ToLower(strings.TrimSpace(e.remote.Status))),
	}
}

// sameSession reports whether both endpoints name the same session. A local
// session and a remote session can share an id; they are different sessions.
func (e sendOutputEndpoint) sameSession(other sendOutputEndpoint) bool {
	if e.isRemote() != other.isRemote() {
		return false
	}
	if e.isRemote() {
		return e.remoteName == other.remoteName && e.remote != nil && other.remote != nil && e.remote.ID == other.remote.ID
	}
	return e.local != nil && other.local != nil && e.local.ID == other.local.ID
}

// SessionPickerDialog presents a list of sessions for the user to select from.
// Used by the "x" (send output) feature to pick a target session.
type SessionPickerDialog struct {
	visible       bool
	width, height int
	sessions      []*session.Instance  // local filtered targets (local-only API/tests)
	targets       []sendOutputEndpoint // all filtered targets (local then remote)
	cursor        int
	sourceSession *session.Instance
	source        sendOutputEndpoint
	labels        overlayLabels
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

// Show opens the picker for local sessions only.
func (d *SessionPickerDialog) Show(source *session.Instance, targets []*session.Instance) {
	d.ShowOutput(localOutputEndpoint(source), targets, nil)
}

// ShowOutput opens the picker for a local or remote source, offering every
// active local session and every active session on the configured remotes.
// Local rows come first, then remotes by name; the source itself and
// error/stopped/queued rows are left out.
func (d *SessionPickerDialog) ShowOutput(source sendOutputEndpoint, localInstances []*session.Instance, remoteSessions map[string][]session.RemoteSessionInfo) {
	d.visible = true
	d.source = source
	d.sourceSession = source.local
	// Labels are for display only. Filter by current status without
	// waiting for a busy session, then recheck off the update loop.
	d.labels.hold(append([]*session.Instance{source.local}, localInstances...))
	d.cursor = 0
	d.sessions = nil
	d.targets = nil
	for _, inst := range localInstances {
		if inst == nil {
			continue
		}
		ep := localOutputEndpoint(inst)
		if source.sameSession(ep) {
			continue
		}
		if st, ok := inst.TryStatusThreadSafe(); ok && sendTargetInactive(st) {
			continue
		}
		if source.isRemote() && !session.SupportsDraftComposer(d.labels.label(inst).tool) {
			continue
		}
		d.sessions = append(d.sessions, inst)
		d.targets = append(d.targets, ep)
	}
	names := make([]string, 0, len(remoteSessions))
	for name := range remoteSessions {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		for _, rs := range remoteSessions[name] {
			if rs.Archived || !session.SupportsDraftComposer(rs.Tool) {
				continue
			}
			ep := remoteOutputEndpoint(name, &rs)
			if !ep.valid() || !validRemoteTargetID(rs.ID) || source.sameSession(ep) || remoteOutputTargetUnavailable(rs.Status) {
				continue
			}
			d.targets = append(d.targets, ep)
		}
	}
}

func remoteOutputTargetUnavailable(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case string(session.StatusError), string(session.StatusStopped), string(session.StatusQueued):
		return true
	}
	return false
}

// Hide closes the dialog and resets state.
func (d *SessionPickerDialog) Hide() {
	d.visible = false
	d.cursor = 0
	d.sourceSession = nil
	d.source = sendOutputEndpoint{}
	d.sessions = nil
	d.targets = nil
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

// GetSelected returns the local session at the current cursor position, or
// nil (including when the selected target is remote).
func (d *SessionPickerDialog) GetSelected() *session.Instance {
	ep, ok := d.GetSelectedEndpoint()
	if !ok {
		return nil
	}
	return ep.local
}

// GetSelectedEndpoint returns the selected local or remote target.
func (d *SessionPickerDialog) GetSelectedEndpoint() (sendOutputEndpoint, bool) {
	if len(d.targets) == 0 || d.cursor < 0 || d.cursor >= len(d.targets) {
		return sendOutputEndpoint{}, false
	}
	return d.targets[d.cursor], true
}

// GetSource returns the local source session, or nil for a remote source.
func (d *SessionPickerDialog) GetSource() *session.Instance {
	return d.sourceSession
}

// GetSourceEndpoint returns the local or remote source.
func (d *SessionPickerDialog) GetSourceEndpoint() (sendOutputEndpoint, bool) {
	return d.source, d.source.valid()
}

// Update handles key events for the picker.
func (d *SessionPickerDialog) Update(msg tea.KeyMsg) (*SessionPickerDialog, tea.Cmd) {
	if !d.visible {
		return d, nil
	}

	switch msg.String() {
	case "j", "down":
		if len(d.targets) > 0 {
			d.cursor = (d.cursor + 1) % len(d.targets)
		}
	case "k", "up":
		if len(d.targets) > 0 {
			d.cursor = (d.cursor - 1 + len(d.targets)) % len(d.targets)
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

	compact := d.height > 0 && d.height <= sessionPickerCompactThreshold

	// Styles
	titleStyle := lipgloss.NewStyle().
		Bold(true).
		Foreground(ColorAccent)

	sourceStyle := lipgloss.NewStyle().
		Foreground(ColorTextDim)
	if !compact {
		sourceStyle = sourceStyle.MarginBottom(1)
	}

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
	if d.source.valid() {
		sourceName = d.endpointLabel(d.source).title
		if d.source.isRemote() {
			sourceName += " @" + termtext.CleanField(d.source.remoteName)
		}
	}
	lines = append(lines, sourceStyle.Render(fmt.Sprintf("Source: \"%s\"", sourceName)))
	if !compact {
		lines = append(lines, "")
	}

	if len(d.targets) == 0 {
		lines = append(lines, normalStyle.Render("No sessions available"))
	} else {
		start, end := windowBounds(d.cursor, len(d.targets), d.visibleRows())
		if start > 0 {
			lines = append(lines, normalStyle.Render(fmt.Sprintf("  ↑ %d more", start)))
		}
		for i := start; i < end; i++ {
			ep := d.targets[i]
			lbl := d.endpointLabel(ep)
			indicator := statusIndicator(lbl.status)
			tool := ""
			if lbl.tool != "" {
				tool = fmt.Sprintf(" (%s)", lbl.tool)
			}

			label := fmt.Sprintf("%s %s%s", indicator, lbl.title, tool)
			if ep.isRemote() {
				label += " @" + termtext.CleanField(ep.remoteName)
			}
			if i == d.cursor {
				lines = append(lines, "> "+selectedStyle.Render(label))
			} else {
				lines = append(lines, "  "+normalStyle.Render(label))
			}
		}
		if end < len(d.targets) {
			lines = append(lines, normalStyle.Render(fmt.Sprintf("  ↓ %d more", len(d.targets)-end)))
		}
	}

	if !compact {
		lines = append(lines, "")
	}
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

// sessionPickerDialogChrome is the non-target vertical chrome of the picker:
// DialogBoxStyle border (2) + padding (2), title (1), source + margin/blank
// (3), worst-case ↑/↓ overflow markers (2), blank before footer (1), footer
// (1), plus centerInScreen's trailing newline (1) = 13. At compact heights
// (<= 15 rows, down to the 12-row terminal minimum) blank spacers are omitted
// so chrome is 10, keeping lipgloss.Height(View()) <= d.height with at least
// 2 target rows at height 12.
const (
	sessionPickerDialogChrome     = 13
	sessionPickerCompactChrome    = 10
	sessionPickerCompactThreshold = 15
)

func (d *SessionPickerDialog) visibleRows() int {
	const def = 12
	if d.height <= 0 {
		return def
	}
	chrome := sessionPickerDialogChrome
	if d.height <= sessionPickerCompactThreshold {
		chrome = sessionPickerCompactChrome
	}
	rows := d.height - chrome
	if rows < 1 {
		return 1
	}
	return rows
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
