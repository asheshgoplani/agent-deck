package ui

import (
	"slices"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
	"github.com/charmbracelet/lipgloss"
)

// renderPills owns the entire row: buttons, surface-coloured separators, and
// optional wrapping. Callers provide labels rather than joining styled fragments
// themselves. A plain separator after a button's SGR reset exposes the terminal
// background (the v1.16.11 black-gap regression).
//
// width <= 0 leaves wrapping to the containing dialog. Otherwise whole pills
// wrap with the same indent on every line, without splitting tool names.
func renderPills(labels []string, cursor int, indent string, width int) string {
	if len(labels) == 0 {
		return ""
	}
	selected := lipgloss.NewStyle().Foreground(ColorBg).Background(ColorAccent).Bold(true).Padding(0, 2)
	idle := lipgloss.NewStyle().Foreground(ColorTextDim).Background(ColorSurface).Padding(0, 2)
	buttons := make([]string, len(labels))
	for i, label := range labels {
		style := idle
		if i == cursor {
			style = selected
		}
		// A pill label can be a tool name a session carries (set over
		// the web) or a config icon: clean it where it is drawn.
		buttons[i] = style.Render(termtext.CleanField(label))
	}
	separator := lipgloss.NewStyle().Background(ColorSurface).Render(" ")
	if width > 0 {
		return wrapIndented(buttons, separator, indent, width)
	}
	return indent + strings.Join(buttons, separator)
}

// toolPillLabels resolves tool names and custom icons when a dialog prepares
// its options. Resolving Cursor can scan PATH, so keep this out of View.
func toolPillLabels(presets []string) []string {
	cursorLabel := ""
	if slices.Contains(presets, "cursor") {
		cursorLabel = displayCommandPreset("cursor")
	}
	return toolPillLabelsWithCursor(presets, cursorLabel)
}

func toolPillLabelsWithCursor(presets []string, cursorLabel string) []string {
	labels := make([]string, len(presets))
	for i, cmd := range presets {
		if cmd == "" {
			labels[i] = "shell"
			continue
		}
		labels[i] = cmd
		if cmd == "cursor" && cursorLabel != "" {
			labels[i] = cursorLabel
		}
		if def := session.GetToolDef(cmd); def != nil && def.Icon != "" {
			labels[i] = def.Icon + " " + labels[i]
		}
	}
	return labels
}

func renderLabelPills(labels []string, cursor int) string {
	return renderPills(labels, cursor, "", 0)
}

// renderToolPillsMarked is renderPills for the New Session tool row with
// missing tools (missing[i] true) drawn grey (onboarding, ASK-211). A nil
// missing slice renders exactly like renderPills.
func renderToolPillsMarked(labels []string, cursor int, missing []bool, indent string, width int) string {
	if missing == nil {
		return renderPills(labels, cursor, indent, width)
	}
	if len(labels) == 0 {
		return ""
	}
	selected := lipgloss.NewStyle().Foreground(ColorBg).Background(ColorAccent).Bold(true).Padding(0, 2)
	selectedMissing := lipgloss.NewStyle().Foreground(ColorBg).Background(ColorComment).Bold(true).Padding(0, 2)
	idle := lipgloss.NewStyle().Foreground(ColorText).Background(ColorSurface).Padding(0, 2)
	grey := lipgloss.NewStyle().Foreground(ColorComment).Background(ColorSurface).Faint(true).Padding(0, 2)
	buttons := make([]string, len(labels))
	for i, label := range labels {
		gone := i < len(missing) && missing[i]
		style := idle
		switch {
		case i == cursor && gone:
			style = selectedMissing
		case i == cursor:
			style = selected
		case gone:
			style = grey
		}
		// A pill label can be a tool name a session carries (set over
		// the web) or a config icon: clean it where it is drawn.
		buttons[i] = style.Render(termtext.CleanField(label))
	}
	separator := lipgloss.NewStyle().Background(ColorSurface).Render(" ")
	if width > 0 {
		return wrapIndented(buttons, separator, indent, width)
	}
	return indent + strings.Join(buttons, separator)
}
