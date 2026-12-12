package ui

import (
	"log/slog"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// WebAccessNotice is the footer line about the web server's owner auth
// (OLD-W-1): the /?token= link to open, or the --no-auth warning. Unlike a
// startup notice it does not share the 5 s footer error line: it has its own
// row until Esc hides it, so the link stays reachable, and no other footer
// message is folded into it.
type WebAccessNotice struct {
	// Text is the whole line ("Web: open http://.../?token=...").
	Text string
	// Secret is the part of Text no log may record (the token). A line
	// holding it is shown whole or not at all, never cut.
	Secret string
	// Short is shown when Text does not fit the row: where the token is.
	// It must not hold the secret.
	Short string
	// Warning draws the line as a warning (--no-auth).
	Warning bool
}

// webAccessDismissHint is appended when it fits.
const webAccessDismissHint = " (Esc hides)"

// SetWebAccessNotice shows n on its own footer row until Esc. Its secret is
// kept out of the debug log for the life of the TUI: every footer error and
// notice logged afterwards has it redacted (redactLog).
func (h *Home) SetWebAccessNotice(n WebAccessNotice) {
	if n.Secret != "" {
		h.logSecrets = append(h.logSecrets, n.Secret)
	}
	n.Text = strings.TrimSpace(n.Text)
	if n.Text == "" {
		return
	}
	h.webAccessNotice = n
	uiLog.Warn("web_access_notice", slog.String("text", h.redactLog(n.Text)))
}

// dismissWebAccessNotice hides the web access row; false when none is shown.
func (h *Home) dismissWebAccessNotice() bool {
	if h.webAccessNotice.Text == "" {
		return false
	}
	h.webAccessNotice = WebAccessNotice{}
	return true
}

// webAccessHeight is the footer rows the web access line takes.
func (h *Home) webAccessHeight() int {
	if h.webAccessNotice.Text == "" {
		return 0
	}
	return 1
}

// redactLog replaces every secret the TUI was given (SetWebAccessNotice) in
// text bound for the debug log.
func (h *Home) redactLog(text string) string {
	for _, secret := range h.logSecrets {
		text = strings.ReplaceAll(text, secret, "<redacted>")
	}
	return text
}

// renderWebAccessLine draws the web access row to fit h.width. The full
// link is shown only when it fits whole: a cut token would be refused by the
// server with no hint why. Otherwise the short line says where the token is.
func (h *Home) renderWebAccessLine() string {
	n := h.webAccessNotice
	if n.Text == "" {
		return ""
	}
	style := lipgloss.NewStyle().Foreground(ColorCyan)
	if n.Warning {
		style = ErrorStyle
	}
	fits := func(s string) bool { return h.width <= 0 || lipgloss.Width(s) <= h.width }
	for _, line := range []string{n.Text + webAccessDismissHint, n.Text, n.Short + webAccessDismissHint, n.Short} {
		if strings.TrimSpace(line) != "" && line != webAccessDismissHint && fits(line) {
			return style.Render(line)
		}
	}
	// Nothing fits whole: cut a line that holds no secret.
	cut := n.Short
	if cut == "" {
		cut = n.Text
	}
	if n.Secret != "" && strings.Contains(cut, n.Secret) {
		cut = "Web: widen the terminal to see the link"
	}
	return style.Render(ansi.Truncate(cut, h.width, "…"))
}
