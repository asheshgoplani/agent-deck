package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/asheshgoplani/agent-deck/internal/git"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

// overlayDropdown paints `overlay` on top of `base` starting at the given
// row and column (0-indexed). Lines of the overlay replace the characters
// underneath while preserving the rest of each base line. This gives a
// "z-index" effect for floating dropdowns.
func overlayDropdown(base string, overlay string, row, col int) string {
	baseLines := strings.Split(base, "\n")
	overLines := strings.Split(overlay, "\n")

	for i, ol := range overLines {
		targetRow := row + i
		if targetRow < 0 || targetRow >= len(baseLines) {
			continue
		}
		bl := baseLines[targetRow]
		blWidth := lipgloss.Width(bl)

		// Build: [left padding] [overlay line] [right remainder]
		var result strings.Builder

		if col > 0 {
			if col <= blWidth {
				// Truncate base line to col visible chars
				result.WriteString(truncateVisible(bl, col))
			} else {
				// Base line is shorter than col; pad with spaces
				result.WriteString(bl)
				result.WriteString(strings.Repeat(" ", col-blWidth))
			}
		}

		result.WriteString(ol)

		// Append remaining base chars after the overlay
		olWidth := lipgloss.Width(ol)
		afterCol := col + olWidth
		if afterCol < blWidth {
			result.WriteString(sliceVisibleFrom(bl, afterCol))
		}

		baseLines[targetRow] = result.String()
	}

	return strings.Join(baseLines, "\n")
}

// truncateVisible returns the prefix of s that spans exactly n visible columns.
// ANSI escape sequences are preserved for any characters included.
func truncateVisible(s string, n int) string {
	if n <= 0 {
		return ""
	}
	visible := 0
	inEsc := false
	var buf strings.Builder
	for _, r := range s {
		if r == '\x1b' {
			inEsc = true
			buf.WriteRune(r)
			continue
		}
		if inEsc {
			buf.WriteRune(r)
			if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || r == '~' || r == '\\' {
				inEsc = false
			}
			continue
		}
		if visible >= n {
			break
		}
		buf.WriteRune(r)
		visible++
	}
	return buf.String()
}

// sliceVisibleFrom returns the suffix of s starting from visible column n.
// ANSI sequences attached to skipped characters are dropped.
func sliceVisibleFrom(s string, n int) string {
	if n <= 0 {
		return s
	}
	visible := 0
	inEsc := false
	for i, r := range s {
		if r == '\x1b' {
			inEsc = true
			continue
		}
		if inEsc {
			if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || r == '~' || r == '\\' {
				inEsc = false
			}
			continue
		}
		if visible >= n {
			return s[i:]
		}
		visible++
	}
	return ""
}

// focusTarget identifies a focusable element in the new session dialog.
type focusTarget int

const (
	focusName            focusTarget = iota
	focusPath                        // project path input (hidden when multi-repo enabled).
	focusCommand                     // tool/command picker.
	focusModel                       // optional per-session model/version override.
	focusReasoningEffort             // optional per-session reasoning/effort override.
	focusWorktree                    // worktree checkbox.
	focusSandbox                     // sandbox checkbox.
	focusConductor                   // conducting parent dropdown (conditional — only when conductors exist).
	focusMultiRepo                   // multi-repo toggle (transforms path into list when enabled).
	focusInherited                   // inherited Docker settings toggle (conditional).
	focusBranch                      // branch input (conditional — only when worktree enabled).
	focusOptions                     // tool-specific options panel (conditional).
	focusRemoteMCPs                  // MCPs defined on the target remote (conditional, remote targets only).
	focusWhere                       // where the session runs: this machine, a remote, a new sandbox (conditional, local openings only).
	focusCreate                      // explicit "[ Create session ]" button; the one row where Enter submits in walk mode.
	focusHooks                       // the Claude hooks line (conditional: Claude picked, hooks undecided).
	focusMore                        // the "More options" toggle (worktree, Docker sandbox, multi-repo).
)

// New session dialog: outer box and textinput widths stay in sync so long
// project paths are not clipped in the path field.
const (
	newDialogPreferredOuterWidth = 84
	newDialogMinOuterWidth       = 44
	newDialogTerminalGutter      = 10 // margin when shrinking to terminal width
	newDialogInputWidthPad       = 12 // outer width minus indent ≈ textinput width
	newDialogInputMinWidth       = 28
	newDialogInputMaxWidth       = 100
)

// settingDisplay pairs a label with a formatted value for read-only display.
type settingDisplay struct {
	label string
	value string
}

// NewDialog represents the new session creation dialog.
type NewDialog struct {
	nameInput             textinput.Model
	pathInput             textinput.Model
	commandInput          textinput.Model
	modelInput            textinput.Model
	reasoningEffort       string
	claudeOptions         *ClaudeOptionsPanel // Claude-specific options (concrete for value extraction).
	geminiOptions         *YoloOptionsPanel   // Gemini YOLO panel (concrete for value extraction).
	codexOptions          *YoloOptionsPanel   // Codex YOLO panel (concrete for value extraction).
	hermesOptions         *YoloOptionsPanel   // Hermes YOLO panel (concrete for value extraction).
	kimiOptions           *KimiOptionsPanel   // Kimi permission options (concrete for value extraction).
	ompOptions            *OMPOptionsPanel    // Full OMP harness controls.
	toolOptions           OptionsPanel        // Currently active tool options panel (nil if none).
	focusTargets          []focusTarget       // Ordered list of active focusable elements.
	focusIndex            int                 // Index into focusTargets.
	width                 int
	height                int
	visible               bool
	presetCommands        []string
	presetLabels          []string // Resolved at dialog open and when the tool list changes.
	cursorLabel           string   // Last detected local Cursor entrypoint.
	toolProbeGeneration   uint64
	cancelToolProbe       context.CancelFunc
	pendingToolDefault    bool // Discovery may update the automatic tool choice.
	keepCommandOnShow     bool // The form created a session: keep its command for the next opening.
	commandCursor         int
	parentGroupPath       string
	parentGroupName       string
	pathSuggestions       []string // filtered subset of path suggestions shown in dropdown.
	allPathSuggestions    []string // full unfiltered set of path suggestions.
	pathSuggestionCursor  int      // tracks selected entry in dropdown (0 = "Type custom", 1.. = suggestions).
	suggestionNavigated   bool     // tracks if user explicitly navigated suggestions.
	pathSoftSelected      bool     // true when path text is "soft selected" (ready to replace on type).
	suggestionsActive     bool     // true when arrow-key focus is inside the suggestions dropdown.
	suggestionsHidden     bool     // true when the dropdown is explicitly dismissed (e.g. after Enter).
	modelSuggestions      []string // filtered model ID suggestions shown while editing modelInput.
	modelSuggestionCursor int      // tracks selected model entry (0 = type custom, 1.. = suggestions).
	modelSuggestionActive bool     // true when arrow-key focus is inside the model dropdown.
	modelSuggestionHidden bool     // true when the model dropdown is explicitly dismissed.
	modelNavigated        bool     // true when the user explicitly navigated model suggestions.
	modelLineOffset       int      // Content line where model suggestions overlay should appear.
	// Worktree support.
	worktreeEnabled bool
	worktreeToggled bool // true once the user explicitly toggled the worktree checkbox (vs config default_enabled); see #1185.
	branchInput     textinput.Model
	branchAutoSet   bool   // true if branch was auto-derived from session name.
	branchPrefix    string // configured prefix for auto-generated branch names.
	branchPicker    *BranchPickerDialog
	// titleTaken reports whether a session title is already used, by an
	// existing session or one still being created. Home sets it; the derived
	// name (preview and create) skips taken titles (#2913).
	titleTaken func(string) bool
	// Docker sandbox support.
	sandboxEnabled    bool
	inheritedExpanded bool             // whether the inherited settings section is expanded.
	inheritedSettings []settingDisplay // non-default Docker config values to display.
	// Inline validation error displayed inside the dialog.
	validationErr         string
	pathCycler            session.CompletionCycler // Path autocomplete state.
	suggestionsLineOffset int                      // Content line where suggestions overlay should appear.
	// Multi-repo mode.
	multiRepoEnabled    bool
	multiRepoPaths      []string // All paths when multi-repo is active.
	multiRepoPathCursor int      // Selected path index in the stacked list.
	multiRepoEditing    bool     // True when editing a path entry.
	// Recent sessions picker.
	recentSessions      []*statedb.RecentSessionRow
	recentSessionCursor int
	showRecentPicker    bool
	recentSnapshot      *dialogSnapshot // saved state to restore on Esc
	// Conducting parent selector.
	accountSessions   []*session.Instance // local sessions supplying account block evidence
	conductorSessions []*session.Instance // nil when no conductors; populated by ShowInGroup
	conductorLabels   []conductorLabel    // conductorSessions' names and paths, captured at open
	conductorCursor   int                 // 0 = "None", 1..N index into conductorSessions

	// enterAdvances mirrors config.toml [ui] new_session_enter_advances (PR
	// #1295). False (default since ASK-110): Enter creates from any row. True
	// makes Enter walk to the next row, with the Create button or Ctrl+S as the
	// submit. Ctrl+S submits in both modes.
	enterAdvances bool

	// remoteMCPs lists the MCP names defined on the target remote (its
	// `mcp list --quiet`, names only), set only by SetRemoteMCPs for a remote target; a
	// local opening never populates it, so the row is absent for local
	// sessions. remoteMCPChecked marks the picks; remoteMCPCursor is the
	// highlighted name.
	remoteName          string
	remoteTarget        bool
	remoteCatalog       *session.RemoteCreationCatalog
	localPresetCommands []string
	remoteMCPs          []string
	remoteMCPChecked    map[string]bool
	remoteMCPCursor     int
	// whereChoices feeds the "Where" row of a local opening (this machine,
	// configured remotes, new sandbox per provider); whereCursor is the
	// pick. Cleared on every opening; see newdialog_where.go.
	whereChoices []whereChoice
	whereCursor  int

	// Onboarding (ASK-211, newdialog_onboarding.go). toolInstalled maps each
	// local tool to whether it is installed (nil: unknown, all allowed).
	// hooksUndecided/hooksTicked drive the Claude hooks line; moreOptions
	// opens the folded worktree/Docker/multi-repo rows.
	toolInstalled  map[string]bool
	hooksUndecided bool
	hooksTicked    bool
	moreOptions    bool
	// firstSession folds the model rows and the tool's options under
	// "More options" too, for the profile's first session (onboarding).
	firstSession bool
}

// viewportDialogContent keeps the dialog's identity and primary action pinned
// while scrolling the form body around the focused control.  Lip Gloss Place
// does not clip oversized content, so without this an ordinary 100x30 terminal
// loses both ends of the form (#896).
func viewportDialogContent(content string, width, height, focusLogicalLine int) string {
	if width < 1 || height < 1 {
		return content
	}
	wrapped := lipgloss.NewStyle().Width(width).Render(content)
	lines := strings.Split(wrapped, "\n")
	for len(lines) > 0 && strings.TrimSpace(stripAnsi(lines[len(lines)-1])) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) <= height {
		return content
	}
	if len(lines) < 4 {
		return strings.Join(lines, "\n")
	}

	// The title/group pair and the final logical action/help line are stable
	// chrome. The footer can occupy multiple visual rows after wrapping, and all
	// of them must remain pinned so the primary action cannot scroll away.
	logicalLines := strings.Split(content, "\n")
	for len(logicalLines) > 0 && strings.TrimSpace(stripAnsi(logicalLines[len(logicalLines)-1])) == "" {
		logicalLines = logicalLines[:len(logicalLines)-1]
	}
	footerHeight := 1
	if len(logicalLines) > 0 {
		footerHeight = lipgloss.Height(lipgloss.NewStyle().Width(width).Render(logicalLines[len(logicalLines)-1]))
	}
	footerHeight = min(footerHeight, len(lines)-1)
	// The first two logical rows are the dialog identity and group context, but
	// either may wrap. Measure their actual rendered height instead of assuming
	// they consume two terminal rows.
	headerLogicalEnd := min(2, len(logicalLines))
	headerEnd := lipgloss.Height(lipgloss.NewStyle().Width(width).Render(
		strings.Join(logicalLines[:headerLogicalEnd], "\n"),
	))
	headerEnd = min(headerEnd, len(lines)-footerHeight)
	bodyStart, bodyEnd := headerEnd, len(lines)-footerHeight
	footer := lines[bodyEnd:]
	focus := bodyStart
	if focusLogicalLine >= headerLogicalEnd && focusLogicalLine < len(logicalLines)-1 {
		// Resolve the selected logical row to its visual row before slicing. This
		// preserves row identity when picker entries and controls reuse ▶.
		throughFocus := lipgloss.NewStyle().Width(width).Render(
			strings.Join(logicalLines[:focusLogicalLine+1], "\n"),
		)
		focusLine := lipgloss.NewStyle().Width(width).Render(logicalLines[focusLogicalLine])
		focus = lipgloss.Height(throughFocus) - lipgloss.Height(focusLine)
		focus = max(bodyStart, min(focus, bodyEnd-1))
	}

	// Reserve both indicator rows initially. Unused indicators are returned to
	// the body below, maximizing useful content near either edge.
	budget := max(1, height-headerEnd-footerHeight-2)
	start := focus - budget/2
	if start < bodyStart {
		start = bodyStart
	}
	end := start + budget
	if end > bodyEnd {
		end = bodyEnd
		start = max(bodyStart, end-budget)
	}
	showUp, showDown := start > bodyStart, end < bodyEnd
	used := headerEnd + (end - start) + footerHeight
	if showUp {
		used++
	}
	if showDown {
		used++
	}
	for used < height && start > bodyStart {
		start--
		used++
		showUp = start > bodyStart
	}
	for used < height && end < bodyEnd {
		end++
		used++
		showDown = end < bodyEnd
	}

	// A label rendered on its own line (e.g. the Account: pill row) can land
	// exactly on the cutoff, showing the label with none of its values and
	// no hint that it's mid-field rather than genuinely empty. Drop that
	// trailing bare label so the cut falls between whole fields.
	if end > start && end < bodyEnd && isBareFieldLabel(lines[end-1]) {
		end--
		showDown = end < bodyEnd
	}

	dim := lipgloss.NewStyle().Foreground(ColorComment)
	visible := append([]string(nil), lines[:headerEnd]...)
	if showUp {
		visible = append(visible, dim.Render("  ↑ more fields"))
	}
	visible = append(visible, lines[start:end]...)
	if showDown {
		visible = append(visible, dim.Render("  ↓ more fields"))
	}
	visible = append(visible, footer...)
	return strings.Join(visible, "\n")
}

// isBareFieldLabel reports whether a rendered dialog row is nothing but a
// field label — plain words ending in ":" with no value after it, e.g.
// "Account:" or "▶ Account:".
func isBareFieldLabel(line string) bool {
	label := strings.TrimSpace(stripAnsi(line))
	label = strings.TrimSpace(strings.TrimPrefix(label, "▶ "))
	words, ok := strings.CutSuffix(label, ":")
	if !ok || words == "" {
		return false
	}
	for _, r := range words {
		if r != ' ' && !(r >= 'a' && r <= 'z') && !(r >= 'A' && r <= 'Z') {
			return false
		}
	}
	return true
}

// dialogSnapshot captures form state so the recent picker can restore on cancel.
type dialogSnapshot struct {
	name               string
	path               string
	command            string
	pendingToolDefault bool
	commandInput       string
	modelInput         string
	reasoningEffort    string
	sandboxEnabled     bool
	worktreeEnabled    bool
	worktreeToggled    bool
	branch             string
	branchAutoSet      bool
	claudeOptions      *session.ClaudeOptions
	geminiYolo         bool
	codexYolo          bool
	hermesYolo         bool
	kimiPermissionMode string
	multiRepoEnabled   bool
	multiRepoPaths     []string
	conductorCursor    int
}

// displayCommandPreset returns the visible label for a built-in preset slot.
// The stored preset for Cursor remains "cursor" (tool id); the pill shows the
// host-resolved CLI entrypoint (`agent` or `cursor agent`).
func displayCommandPreset(cmd string) string {
	if cmd == "cursor" {
		return session.DefaultCursorCommand()
	}
	return cmd
}

// buildPresetCommands returns the list of commands for the picker,
// including any custom tools from config.toml.
//
// When show_only_installed_tools is on (issue #1259) the list is filtered down
// to tools whose command resolves on PATH; "" (shell) is always kept. With the
// flag off FilterVisibleToolNames is a no-op, so the list is byte-identical to
// before.
func buildPresetCommands() []string {
	presets := []string{"", "claude", "gemini", "opencode", "opencode2", "codex", "pi", "copilot", "crush", "muse", "cursor", "hermes", "deepseek", "omp", "antigravity", "kimi", "devin"}
	if customTools := session.GetCustomToolNames(); len(customTools) > 0 {
		presets = append(presets, customTools...)
	}
	return session.FilterVisibleToolNames(presets)
}

// RefreshPresetCommands rebuilds the tool picker after config changes.
func (d *NewDialog) RefreshPresetCommands() {
	if d.remoteTarget {
		return
	}
	prev := d.GetSelectedCommand()
	d.stopToolProbe()
	d.toolInstalled = nil
	d.presetCommands = buildPresetCommands()
	if d.visible {
		d.presetLabels = toolPillLabelsWithCursor(d.presetCommands, d.cursorLabel)
	}
	d.commandCursor = 0
	for i, cmd := range d.presetCommands {
		if cmd == prev {
			d.commandCursor = i
			break
		}
	}
	d.updateToolOptions()
}

// newSessionEnterAdvancesFromConfig reads config.toml [ui]
// new_session_enter_advances. Enter-creates is the default (ASK-110): when the
// config is missing, unreadable or the key is unset, this returns false so
// Enter creates from any row. A literal `= true` opts into the walk where
// Enter advances and only the Create button or Ctrl+S submits.
func newSessionEnterAdvancesFromConfig() bool {
	cfg, err := session.LoadUserConfig()
	if err != nil || cfg == nil {
		return false
	}
	return cfg.UI.GetNewSessionEnterAdvances()
}

// buildInheritedSettings returns display pairs for non-default Docker config values.
func buildInheritedSettings(docker session.DockerSettings) []settingDisplay {
	var settings []settingDisplay
	if docker.DefaultImage != "" {
		settings = append(settings, settingDisplay{label: "Image", value: docker.DefaultImage})
	}
	if docker.CPULimit != "" {
		settings = append(settings, settingDisplay{label: "CPU Limit", value: docker.CPULimit})
	}
	if docker.MemoryLimit != "" {
		settings = append(settings, settingDisplay{label: "Memory Limit", value: docker.MemoryLimit})
	}
	if docker.MountSSH {
		settings = append(settings, settingDisplay{label: "Mount SSH", value: "yes"})
	}
	if len(docker.VolumeIgnores) > 0 {
		settings = append(
			settings,
			settingDisplay{label: "Volume Ignores", value: fmt.Sprintf("%d items", len(docker.VolumeIgnores))},
		)
	}
	if len(docker.Environment) > 0 {
		settings = append(
			settings,
			settingDisplay{label: "Env Vars", value: fmt.Sprintf("%d items", len(docker.Environment))},
		)
	}
	return settings
}

// NewNewDialog creates a new NewDialog instance
func NewNewDialog() *NewDialog {
	// Create name input
	nameInput := newTextInput()
	nameInput.Placeholder = "session-name"
	nameInput.Focus()
	nameInput.CharLimit = MaxNameLength

	// Create path input
	pathInput := newTextInput()
	pathInput.Placeholder = "~/project/path"
	pathInput.CharLimit = 256
	pathInput.ShowSuggestions = false // we use our own dropdown with filtering

	// Get current working directory for default path
	cwd, err := os.Getwd()
	if err == nil {
		pathInput.SetValue(cwd)
	}

	// Create command input
	commandInput := newTextInput()
	commandInput.Placeholder = "custom command"
	commandInput.CharLimit = 100

	// Optional per-session model/version override for supported tools.
	modelInput := newTextInput()
	modelInput.Placeholder = "tool default"
	modelInput.CharLimit = 128

	// Create branch input for worktree
	branchInput := newTextInput()
	branchInput.Placeholder = "feature/branch-name"
	branchInput.CharLimit = 100

	dlg := &NewDialog{
		nameInput:       nameInput,
		pathInput:       pathInput,
		commandInput:    commandInput,
		modelInput:      modelInput,
		branchInput:     branchInput,
		branchPicker:    NewBranchPickerDialog(),
		claudeOptions:   NewClaudeOptionsPanel(),
		geminiOptions:   NewYoloOptionsPanel("Gemini", "YOLO mode - auto-approve all"),
		codexOptions:    NewYoloOptionsPanel("Codex", "YOLO mode - bypass approvals and sandbox"),
		hermesOptions:   NewYoloOptionsPanel("Hermes", "YOLO mode - auto-approve all tool calls"),
		kimiOptions:     NewKimiOptionsPanel(),
		ompOptions:      NewOMPOptionsPanel(),
		focusIndex:      0,
		visible:         false,
		presetCommands:  buildPresetCommands(),
		commandCursor:   0,
		parentGroupPath: "default",
		parentGroupName: "default",
		worktreeEnabled: false,
		branchPrefix:    "feature/",
		enterAdvances:   newSessionEnterAdvancesFromConfig(),
	}
	dlg.syncInputWidths()
	dlg.updateToolOptions() // Also calls rebuildFocusTargets.
	return dlg
}

// ShowInGroup shows the local dialog with a pre-selected parent group and optional default path.
// conductors is the list of active conductor sessions available as parent options.
func (d *NewDialog) ShowInGroup(groupPath, groupName, defaultPath string, conductors []*session.Instance, suggestedParentID string) {
	d.showInGroup(groupPath, groupName, defaultPath, conductors, suggestedParentID)
	d.presetLabels = toolPillLabels(d.presetCommands)
}

func (d *NewDialog) showInGroup(groupPath, groupName, defaultPath string, conductors []*session.Instance, suggestedParentID string) {
	d.stopToolProbe()
	d.restoreLocalPresets()
	d.remoteTarget = false
	d.moreOptions = false
	d.firstSession = false
	d.remoteName = ""
	d.remoteCatalog = nil
	d.clearWhere()
	if groupPath == "" {
		groupPath = "default"
		groupName = "default"
	}
	d.parentGroupPath = groupPath
	d.parentGroupName = groupName
	d.visible = true
	d.focusIndex = 0
	d.validationErr = ""
	d.nameInput.SetValue("")
	if !d.keepCommandOnShow {
		d.commandInput.SetValue("") // a cancelled form leaves nothing behind
	}
	d.keepCommandOnShow = false
	d.nameInput.Focus()
	d.suggestionNavigated = false // reset on show
	d.pathSuggestionCursor = 0    // reset cursor too
	d.suggestionsActive = false
	d.suggestionsHidden = false
	d.modelSuggestions = nil
	d.modelSuggestionCursor = 0
	d.modelSuggestionActive = false
	d.modelSuggestionHidden = false
	d.modelNavigated = false
	d.pathCycler.Reset()       // clear stale autocomplete matches from previous show
	d.showRecentPicker = false // reset recent picker
	d.recentSessionCursor = 0
	d.recentSnapshot = nil
	d.conductorSessions = conductors
	d.conductorLabels = captureConductorLabels(conductors, true)
	d.conductorCursor = 0
	for i, c := range conductors {
		if c.ID == suggestedParentID {
			d.conductorCursor = i + 1 // +1 because 0 = "None"
			break
		}
	}
	d.pathInput.Blur()
	d.modelInput.SetValue("")
	d.reasoningEffort = ""
	d.modelInput.Blur()
	d.claudeOptions.Blur()
	d.claudeOptions.ResetStartQuery() // #741: per-session query must not leak across openings
	d.claudeOptions.SetAccount("")    // #924: the account pick is per-session too; #2895 reapplies the default below
	d.geminiOptions.Blur()
	d.codexOptions.Blur()
	d.kimiOptions.Blur()
	if d.branchPicker != nil {
		d.branchPicker.Hide()
	}
	// Keep commandCursor at previously set default (don't reset to 0)
	d.updateToolOptions()
	// Reset worktree fields from global config defaults.
	d.worktreeEnabled = false
	d.worktreeToggled = false
	d.branchInput.SetValue("")
	d.branchAutoSet = false
	d.branchPrefix = "feature/" // default; overridden below if config provides one.
	// Reset multi-repo fields (ephemeral, never pre-filled).
	d.multiRepoEnabled = false
	d.multiRepoPaths = nil
	d.multiRepoPathCursor = 0
	d.multiRepoEditing = false
	// Reset sandbox from global config default.
	d.sandboxEnabled = false
	d.inheritedExpanded = false
	d.inheritedSettings = nil
	// Remote MCPs belong to one opening on one remote; a local opening never
	// sets them, so the row disappears until SetRemoteMCPs runs again.
	d.SetRemoteMCPs(nil)
	// Set path input to group's default path if provided, otherwise use current working directory.
	// Shown with ~ for the home folder (onboarding); GetValues expands it.
	if defaultPath != "" {
		d.pathInput.SetValue(tildePath(defaultPath))
	} else {
		cwd, err := os.Getwd()
		if err == nil {
			d.pathInput.SetValue(tildePath(cwd))
		}
	}
	// #1702: the dialog is a reused singleton, so pathInput still carries the
	// previous open's cursor. bubbles' SetValue only snaps the cursor to the end
	// when the old value was empty or the old cursor sat past the new value's
	// end, so a reopen on a longer path left the cursor stale mid-string and
	// scrolled the path tail out of view. Park it at the end explicitly, as
	// every other pathInput prefill in this file does.
	d.pathInput.CursorEnd()
	d.pathSoftSelected = true // activate soft-select for pre-filled path.
	// Initialize tool options from global config.
	d.geminiOptions.SetDefaults(false)
	d.codexOptions.SetDefaults(false)
	d.hermesOptions.SetDefaults(false)
	d.kimiOptions.SetDefaults(session.KimiPermissionAlwaysAsk)
	d.ompOptions.SetDefaults(nil)
	if userConfig, err := session.LoadUserConfig(); err == nil && userConfig != nil {
		d.geminiOptions.SetDefaults(userConfig.Gemini.YoloMode)
		d.codexOptions.SetDefaults(userConfig.Codex.YoloMode)
		d.hermesOptions.SetDefaults(userConfig.Hermes.YoloMode)
		d.kimiOptions.SetDefaults(userConfig.Kimi.PermissionMode)
		d.ompOptions.SetDefaults(session.NewOMPOptions(userConfig))
		d.claudeOptions.SetDefaults(userConfig)
		// #2895: start on [claude].default_account instead of inherit. Each
		// opening recomputes it from config, so a one-off pick still never
		// reaches the next opening; a group or suggested conductor parent
		// with its own config_dir keeps the dialog on inherit.
		d.prefillAccount(userConfig, groupPath)
		d.sandboxEnabled = userConfig.Docker.DefaultEnabled
		d.worktreeEnabled = userConfig.Worktree.DefaultEnabled
		if d.worktreeEnabled {
			d.branchAutoSet = true
		}
		d.inheritedSettings = buildInheritedSettings(userConfig.Docker)
		d.branchPrefix = userConfig.Worktree.Prefix()
		// #1172: preselect the configured default model so users who set
		// [claude].default_model aren't forced to switch off Sonnet on every
		// new session. Overrides the empty value set above; left empty when
		// no default is configured.
		d.setDefaultModel(userConfig, d.GetSelectedCommand())
	}
	d.branchInput.Placeholder = d.branchPrefix + "branch-name"
	// A worktree on by default with an empty name takes its branch from the
	// derived name, as a toggled one does (#2913).
	if d.worktreeEnabled && d.branchAutoSet {
		d.autoBranchFromName()
	}
	d.rebuildFocusTargets()
}

func (d *NewDialog) setDefaultModel(cfg *session.UserConfig, tool string) {
	d.modelInput.SetValue(modelDisplayName(tool, preselectDefaultModel(cfg, tool)))
}

// restoreLocalPresets puts the local tool row back after a remote opening
// replaced it, so a local opening never starts on a remote's tool list.
func (d *NewDialog) restoreLocalPresets() {
	if d.localPresetCommands != nil {
		d.presetCommands = d.localPresetCommands
		d.localPresetCommands = nil
		d.commandCursor = 0
	}
	d.remoteTarget = false
}

// KeepCommandForNextOpen keeps the command field for the next opening, as
// before: call it when the form created a session, right before it is hidden.
// A cancelled form does not call it, so its command is cleared.
func (d *NewDialog) KeepCommandForNextOpen() {
	d.keepCommandOnShow = true
}

// SetDefaultTool sets the pre-selected command based on tool name
// Call this before Show/ShowInGroup to apply user's preferred default
func (d *NewDialog) SetDefaultTool(tool string) {
	d.pendingToolDefault = false
	if tool == "" || tool == "shell" {
		d.commandCursor = d.shellIndex()
		d.updateToolOptions()
		return
	}

	// Find the tool in preset commands
	for i, cmd := range d.presetCommands {
		if cmd == tool {
			d.commandCursor = i
			d.updateToolOptions()
			return
		}
	}

	// Tool not found in presets, default to shell
	d.commandCursor = d.shellIndex()
	d.updateToolOptions()
}

// shellIndex is the plain shell's slot in the tool row (0 when absent); the
// row is reordered after tool discovery, so it is not always first.
func (d *NewDialog) shellIndex() int {
	for i, cmd := range d.presetCommands {
		if cmd == "" {
			return i
		}
	}
	return 0
}

// GetSelectedGroup returns the parent group path
func (d *NewDialog) GetSelectedGroup() string {
	return d.parentGroupPath
}

// SetParentGroupOverride sets the dialog's displayed and forwarded parent
// group directly, bypassing ShowInGroup's coercion of an empty group path to
// the local "my-sessions" default. Used for a remote's true top level, which
// has no group at all: an empty path means no -g flag reaches the remote's
// own add command (see ssh.go).
func (d *NewDialog) SetParentGroupOverride(path, name string) {
	d.parentGroupPath = path
	d.parentGroupName = name
}

// effectiveDialogWidth is the box's .Width(): newDialogPreferredOuterWidth
// up to 80 columns, growing on a wider terminal (scaledDialogWidth) so a long
// project path fits its field, and shrunk on a narrow one.
func (d *NewDialog) effectiveDialogWidth() int {
	w := scaledDialogWidth(newDialogPreferredOuterWidth, dialogMaxWidth, d.width)
	if d.remoteCatalog != nil && d.remoteCatalog.Legacy {
		w = max(w, len(legacyRemoteCreationNotice)+10)
	}
	if d.width > 0 && d.width < w+newDialogTerminalGutter {
		w = d.width - newDialogTerminalGutter
		if w < newDialogMinOuterWidth {
			w = newDialogMinOuterWidth
		}
	}
	return w
}

func (d *NewDialog) syncInputWidths() {
	iw := d.effectiveDialogWidth() - newDialogInputWidthPad
	if iw < newDialogInputMinWidth {
		iw = newDialogInputMinWidth
	}
	if iw > newDialogInputMaxWidth {
		iw = newDialogInputMaxWidth
	}
	// Name and Path carry their label on the same line (ASK-211); one cell
	// less so the field bar (prompt, text, cursor cell; renderFieldBar)
	// ends inside the box instead of wrapping.
	inline := max(newDialogInputMinWidth/2, iw-(newDialogInlineIndent-2)-1)
	setTextInputWidth(&d.nameInput, inline)
	setTextInputWidth(&d.pathInput, inline)
	setTextInputWidth(&d.commandInput, iw)
	setTextInputWidth(&d.modelInput, iw)
	setTextInputWidth(&d.branchInput, iw)
}

// SetSize sets the dialog dimensions
func (d *NewDialog) SetSize(width, height int) {
	d.width = width
	d.height = height
	d.syncInputWidths()
	if d.branchPicker != nil {
		d.branchPicker.SetSize(width, height)
	}
}

// SetPath replaces the pre-filled project path of an open dialog, keeping the
// cursor at the end and the soft-select a pre-fill gets.
func (d *NewDialog) SetPath(path string) {
	if path == "" {
		return
	}
	if !d.remoteTarget {
		path = tildePath(path) // shown with ~ (ASK-211); GetValues expands it
	}
	d.pathInput.SetValue(path)
	d.pathInput.CursorEnd()
	d.pathSoftSelected = true
}

// SetPathSuggestions sets the available path suggestions for autocomplete
func (d *NewDialog) SetPathSuggestions(paths []string) {
	d.allPathSuggestions = paths
	d.pathSuggestions = paths
	d.pathSuggestionCursor = 0
}

// IsRecentPickerOpen returns whether the recent sessions picker is visible.
func (d *NewDialog) IsRecentPickerOpen() bool {
	return d.showRecentPicker && len(d.recentSessions) > 0
}

// IsBranchPickerOpen returns whether the inline branch result list is visible.
func (d *NewDialog) IsBranchPickerOpen() bool {
	return d.branchPicker != nil && d.branchPicker.IsVisible()
}

// IsSuggestionsActive returns whether arrow-key focus is inside the path
// suggestions dropdown. Used by the parent so it can forward keys to the
// dialog before its own Enter/Esc handlers consume them.
func (d *NewDialog) IsSuggestionsActive() bool {
	return d.suggestionsActive
}

// IsTypeCustomHighlighted returns true when the synthetic "Type custom"
// entry is the highlighted item in the active dropdown.
func (d *NewDialog) IsTypeCustomHighlighted() bool {
	return d.suggestionsActive && d.pathSuggestionCursor == 0
}

// ApplyHighlightedSuggestion applies the currently highlighted real
// suggestion to the path input and exits the active dropdown mode (dropdown
// remains visible). Has no effect on the input when "Type custom" is
// highlighted — only the active mode is exited.
func (d *NewDialog) ApplyHighlightedSuggestion() {
	if d.suggestionsActive && d.pathSuggestionCursor > 0 {
		suggestionIdx := d.pathSuggestionCursor - 1
		if suggestionIdx < len(d.pathSuggestions) {
			d.pathInput.SetValue(d.pathSuggestions[suggestionIdx])
			d.pathInput.SetCursor(len(d.pathInput.Value()))
		}
		d.suggestionNavigated = true
	}
	d.suggestionsActive = false
	d.pathSoftSelected = false
	d.pathInput.Focus()
}

// DismissSuggestions hides the dropdown until the user types in the
// input or focus changes. Used after Enter so the dropdown disappears
// even when the form fails to submit due to validation errors.
func (d *NewDialog) DismissSuggestions() {
	d.suggestionsHidden = true
	d.suggestionsActive = false
}

func (d *NewDialog) IsModelSuggestionsActive() bool {
	return d.modelSuggestionActive
}

// IsModelPickerOpen reports whether the model picker dropdown is currently
// shown: focus is on the model field, the tool supports a model override, and
// the picker has not been explicitly dismissed. The parent (home.go) uses this
// so Esc dismisses only the picker rather than cancelling the whole
// new-session flow (#1162).
func (d *NewDialog) IsModelPickerOpen() bool {
	return d.currentTarget() == focusModel &&
		d.selectedToolSupportsModel() &&
		!d.modelSuggestionHidden
}

func (d *NewDialog) IsModelTypeCustomHighlighted() bool {
	return d.modelSuggestionActive && d.modelSuggestionCursor == 0
}

func (d *NewDialog) shouldHandleEnterLocally() bool {
	// An open dropdown always owns Enter (select / close).
	if d.suggestionsActive || d.modelSuggestionActive {
		return true
	}
	switch d.currentTarget() {
	// The Create button is the one row where Enter means "create now".
	case focusCreate:
		return false
	case focusMultiRepo:
		// Enter edits / commits the highlighted path of the list.
		if d.multiRepoEnabled {
			return true
		}
	}
	// ASK-110 ("it is hard; we have to go to the end to do it"): by default
	// Enter creates from every row, Path included, with the defaults already
	// filled in; Tab/↓ walk the optional rows and Space/→ browse paths. The
	// model list no longer opens on Enter, so the #2239 loop (Enter toggling
	// the list forever) cannot come back. With [ui].new_session_enter_advances
	// = true Enter walks to the next row (Path: advance or browse) and only the
	// Create button or Ctrl+S submits.
	return d.enterAdvances
}

// WantsSubmit reports whether the given key is an explicit "create now"
// shortcut (Ctrl+S) that should submit the form from any field, including the
// free-text Name/Branch fields where Enter now advances focus instead of
// submitting. It is intentionally inert while a sub-picker (recent sessions,
// branch search, path/model dropdowns) is open so the shortcut never fires mid
// selection.
func (d *NewDialog) WantsSubmit(msg tea.KeyMsg) bool {
	if msg.Type != tea.KeyCtrlS {
		return false
	}
	if d.IsRecentPickerOpen() || d.IsBranchPickerOpen() ||
		d.suggestionsActive || d.modelSuggestionActive {
		return false
	}
	return true
}

// CommitInFlightMultiRepoEdit flushes an in-progress multi-repo path edit into
// multiRepoPaths so a Ctrl+S submit uses the edited value rather than the
// previously-committed one. Without this, the in-flight text lives only in
// pathInput (the Enter handler is the sole place that writes it back), so
// submitting mid-edit would persist stale data. Safe to call when not editing:
// it is a no-op unless an active multi-repo path edit is in progress.
//
// After flushing, pathInput is reset to the PRIMARY path (multiRepoPaths[0]).
// The submit path in home.go reads `path` from pathInput via GetValuesWithWorktree
// and runs worktree resolution + the create-directory check against it BEFORE
// path is reassigned to multiRepoPaths[0]. If pathInput were left holding the
// secondary path being edited, those pre-create checks would run against the
// wrong repo. Resetting to the primary keeps pathInput consistent with the
// session that will actually be created.
func (d *NewDialog) CommitInFlightMultiRepoEdit() {
	if !d.multiRepoEnabled || !d.multiRepoEditing {
		return
	}
	if d.multiRepoPathCursor < 0 || d.multiRepoPathCursor >= len(d.multiRepoPaths) {
		return
	}
	d.multiRepoPaths[d.multiRepoPathCursor] = strings.TrimSpace(d.pathInput.Value())
	d.multiRepoEditing = false
	d.pathInput.Blur()
	d.pathCycler.Reset()
	// Reset pathInput to the primary path so the caller's pre-create checks
	// (worktree resolution, create-directory) run against the primary repo, not
	// the secondary entry that was just being edited.
	if len(d.multiRepoPaths) > 0 {
		d.pathInput.SetValue(d.multiRepoPaths[0])
	}
}

func (d *NewDialog) ApplyHighlightedModelSuggestion() {
	if d.modelSuggestionActive && d.modelSuggestionCursor > 0 {
		suggestionIdx := d.modelSuggestionCursor - 1
		if suggestionIdx < len(d.modelSuggestions) {
			d.pendingToolDefault = false
			d.modelInput.SetValue(modelDisplayName(d.GetSelectedCommand(), d.modelSuggestions[suggestionIdx]))
			d.modelInput.SetCursor(len(d.modelInput.Value()))
			d.dropUnsupportedReasoningEffort()
		}
		d.modelNavigated = true
	}
	d.modelSuggestionActive = false
	d.modelInput.Focus()
}

func (d *NewDialog) DismissModelSuggestions() {
	d.modelSuggestionHidden = true
	d.modelSuggestionActive = false
}

// openModelSuggestions steps into the model list (↓ or Space on the model
// row): the list takes the arrow keys and Enter until it is left with Esc,
// Tab, or a pick.
func (d *NewDialog) openModelSuggestions() {
	d.filterModelSuggestions()
	d.modelSuggestionActive = true
	d.modelSuggestionHidden = false
	d.modelInput.Blur()
}

// SetRecentSessions sets the list of recently deleted session configs.
func (d *NewDialog) SetRecentSessions(sessions []*statedb.RecentSessionRow) {
	d.recentSessions = sessions
	d.recentSessionCursor = 0
	d.showRecentPicker = false
}

// saveSnapshot captures current form state so the picker can restore on cancel.
func (d *NewDialog) saveSnapshot() *dialogSnapshot {
	claudeOpts := d.claudeOptions.GetOptions()
	if claudeOpts != nil {
		copy := *claudeOpts
		claudeOpts = &copy
	}

	return &dialogSnapshot{
		name:               d.nameInput.Value(),
		path:               d.pathInput.Value(),
		command:            d.GetSelectedCommand(),
		pendingToolDefault: d.pendingToolDefault,
		commandInput:       d.commandInput.Value(),
		modelInput:         d.modelInput.Value(),
		reasoningEffort:    d.reasoningEffort,
		sandboxEnabled:     d.sandboxEnabled,
		worktreeEnabled:    d.worktreeEnabled,
		worktreeToggled:    d.worktreeToggled,
		branch:             d.branchInput.Value(),
		branchAutoSet:      d.branchAutoSet,
		claudeOptions:      claudeOpts,
		geminiYolo:         d.geminiOptions.GetYoloMode(),
		codexYolo:          d.codexOptions.GetYoloMode(),
		hermesYolo:         d.hermesOptions.GetYoloMode(),
		kimiPermissionMode: d.kimiOptions.GetOptions().PermissionMode,
		multiRepoEnabled:   d.multiRepoEnabled,
		multiRepoPaths:     append([]string{}, d.multiRepoPaths...),
		conductorCursor:    d.conductorCursor,
	}
}

// restoreSnapshot restores form state from a snapshot.
func (d *NewDialog) restoreSnapshot(s *dialogSnapshot) {
	d.nameInput.SetValue(s.name)
	d.pathInput.SetValue(s.path)
	d.SetDefaultTool(s.command)
	d.commandInput.SetValue(s.commandInput)
	d.modelInput.SetValue(s.modelInput)
	d.reasoningEffort = s.reasoningEffort
	d.sandboxEnabled = s.sandboxEnabled
	d.worktreeEnabled = s.worktreeEnabled
	d.worktreeToggled = s.worktreeToggled
	d.branchInput.SetValue(s.branch)
	d.branchAutoSet = s.branchAutoSet
	if s.claudeOptions != nil {
		d.claudeOptions.SetFromOptions(s.claudeOptions)
	}
	d.geminiOptions.SetDefaults(s.geminiYolo)
	d.codexOptions.SetDefaults(s.codexYolo)
	d.hermesOptions.SetDefaults(s.hermesYolo)
	d.kimiOptions.SetDefaults(s.kimiPermissionMode)
	d.multiRepoEnabled = s.multiRepoEnabled
	d.multiRepoPaths = append([]string{}, s.multiRepoPaths...)
	d.multiRepoPathCursor = 0
	d.multiRepoEditing = false
	d.conductorCursor = s.conductorCursor
	d.updateToolOptions()
	d.rebuildFocusTargets()
	d.pendingToolDefault = s.pendingToolDefault
	if d.cancelToolProbe == nil {
		// Discovery may have finished while the recent session was previewed.
		d.applyAutomaticToolDefault()
	}
}

// previewRecentSession pre-fills the dialog from a recent session row (keeps picker open).
func (d *NewDialog) previewRecentSession(rs *statedb.RecentSessionRow) {
	d.pendingToolDefault = false
	d.nameInput.SetValue(rs.Title)
	d.pathInput.SetValue(rs.ProjectPath)

	// Default to shell/custom command mode.
	d.commandCursor = d.shellIndex()
	d.commandInput.SetValue("")
	d.modelInput.SetValue("")

	// Set command/tool.
	if rs.Tool == "" || rs.Tool == "shell" {
		d.commandInput.SetValue(strings.TrimSpace(rs.Command))
	} else {
		matched := false
		for i, cmd := range d.presetCommands {
			if cmd == rs.Tool {
				d.commandCursor = i
				matched = true
				break
			}
		}
		// If the saved tool no longer exists, fall back to shell/custom command.
		if !matched {
			d.commandCursor = d.shellIndex()
			d.commandInput.SetValue(strings.TrimSpace(rs.Command))
		}
	}
	d.updateToolOptions()

	if rs.Tool == "kimi" {
		permissionMode := session.KimiPermissionAlwaysAsk
		if userConfig, err := session.LoadUserConfig(); err == nil && userConfig != nil {
			permissionMode = userConfig.Kimi.PermissionMode
		}
		d.kimiOptions.SetDefaults(permissionMode)
	}

	// Apply tool-specific options
	if len(rs.ToolOptions) > 0 && string(rs.ToolOptions) != "{}" {
		switch {
		case session.IsClaudeCompatible(rs.Tool):
			var wrapper session.ToolOptionsWrapper
			if err := json.Unmarshal(rs.ToolOptions, &wrapper); err == nil && wrapper.Tool == "claude" {
				var opts session.ClaudeOptions
				if err := json.Unmarshal(wrapper.Options, &opts); err == nil {
					d.claudeOptions.SetFromOptions(&opts)
					if opts.Model != "" {
						d.modelInput.SetValue(opts.Model)
					}
					d.reasoningEffort = opts.Effort
				}
			}
		case rs.Tool == "gemini":
			if rs.GeminiYoloMode != nil {
				d.geminiOptions.SetDefaults(*rs.GeminiYoloMode)
			}
		case rs.Tool == "codex":
			var wrapper session.ToolOptionsWrapper
			if err := json.Unmarshal(rs.ToolOptions, &wrapper); err == nil && wrapper.Tool == "codex" {
				var opts session.CodexOptions
				if err := json.Unmarshal(wrapper.Options, &opts); err == nil {
					if opts.YoloMode != nil {
						d.codexOptions.SetDefaults(*opts.YoloMode)
					}
					if opts.Model != "" {
						d.modelInput.SetValue(opts.Model)
					}
					d.reasoningEffort = opts.ReasoningEffort
				}
			}
		case rs.Tool == "kimi":
			var wrapper session.ToolOptionsWrapper
			if err := json.Unmarshal(rs.ToolOptions, &wrapper); err == nil && wrapper.Tool == "kimi" {
				var opts session.KimiOptions
				if err := json.Unmarshal(wrapper.Options, &opts); err == nil {
					d.kimiOptions.SetFromOptions(&opts)
					if opts.Model != "" {
						d.modelInput.SetValue(modelDisplayName(d.GetSelectedCommand(), opts.Model))
					}
				}
			}
		case rs.Tool == "opencode":
			var wrapper session.ToolOptionsWrapper
			if err := json.Unmarshal(rs.ToolOptions, &wrapper); err == nil && wrapper.Tool == "opencode" {
				var opts session.OpenCodeOptions
				if err := json.Unmarshal(wrapper.Options, &opts); err == nil && opts.Model != "" {
					d.modelInput.SetValue(opts.Model)
				}
			}
		}
	}

	d.sandboxEnabled = rs.SandboxEnabled
	d.filterModelSuggestions()

	// Reset worktree (ephemeral, never pre-filled)
	d.worktreeEnabled = false
	d.worktreeToggled = false
	d.branchInput.SetValue("")
	d.branchAutoSet = false

	// Reset multi-repo (ephemeral, never pre-filled)
	d.multiRepoEnabled = false
	d.multiRepoPaths = nil
	d.multiRepoPathCursor = 0
	d.multiRepoEditing = false

	d.rebuildFocusTargets()
}

// filterPathSuggestions filters allPathSuggestions by the current path input
// value. Matching is fuzzy ("adk" → /home/me/agent-deck), ranked by match
// score; path-shaped queries ("/ho", "~/dev") additionally pull live
// filesystem subdirectory completions.
func (d *NewDialog) filterPathSuggestions() {
	query := strings.TrimSpace(d.pathInput.Value())
	if query == "" {
		d.pathSuggestions = d.allPathSuggestions
	} else {
		d.pathSuggestions = filterPathSuggestions(d.allPathSuggestions, query)
	}
	// Cursor space: 0 = "Type custom", 1..N = pathSuggestions[0..N-1]
	if d.pathSuggestionCursor > len(d.pathSuggestions) {
		d.pathSuggestionCursor = 0
	}
}

func knownModelIDsForTool(tool string) []string { return session.KnownModelIDsForTool(tool) }

// preselectDefaultModel returns the model ID to prefill in the new-session
// model field for the given tool: the per-tool configured default_model,
// trimmed. The model catalog is a suggestion source, not an allowlist
// (#2388): a configured ID the catalog does not know (a model newer than this
// build, or one the probed CLI hides) passes through with a logged warning
// instead of being dropped, so the tool reports a typo itself rather than the
// session silently launching on the tool default. Claude and Kimi prefill
// their configured defaults here; the other tools apply theirs at command-build time.
func preselectDefaultModel(config *session.UserConfig, tool string) string {
	if config == nil {
		return ""
	}
	var configured string
	switch {
	case session.IsClaudeCompatible(tool):
		configured = config.Claude.DefaultModel
	case tool == "kimi":
		configured = config.Kimi.DefaultModel
	default:
		return ""
	}
	if configured = strings.TrimSpace(configured); configured == "" {
		return ""
	}
	if !slices.Contains(knownModelIDsForTool(tool), configured) {
		uiLog.Warn("default_model_not_in_catalog", slog.String("tool", tool), slog.String("model", configured))
	}
	return configured
}

func (d *NewDialog) filterModelSuggestions() {
	all := knownModelIDsForTool(d.GetSelectedCommand())
	if d.remoteTarget {
		all = nil
		if d.remoteCatalog != nil {
			for _, tool := range d.remoteCatalog.Tools {
				if tool.Name == d.GetSelectedCommand() {
					all = tool.Models
					break
				}
			}
		}
	}
	query := strings.ToLower(strings.TrimSpace(d.modelInput.Value()))
	if query == "" {
		d.modelSuggestions = all
	} else {
		filtered := make([]string, 0, len(all))
		for _, modelID := range all {
			display := modelDisplayName(d.GetSelectedCommand(), modelID)
			if strings.Contains(strings.ToLower(modelID), query) || strings.Contains(strings.ToLower(display), query) {
				filtered = append(filtered, modelID)
			}
		}
		d.modelSuggestions = filtered
	}
	if d.modelSuggestionCursor > len(d.modelSuggestions) {
		d.modelSuggestionCursor = 0
	}
}

// Show makes the dialog visible (uses default group)
func (d *NewDialog) Show() {
	d.ShowInGroup("default", "default", "", nil, "")
}

// Hide hides the dialog
func (d *NewDialog) Hide() {
	d.stopToolProbe()
	d.visible = false
	if d.localPresetCommands != nil {
		d.presetCommands = d.localPresetCommands
		d.localPresetCommands = nil
		d.presetLabels = nil
		d.commandCursor = 0
	}
	d.remoteTarget = false
	d.remoteName = ""
	d.remoteCatalog = nil
	if d.branchPicker != nil {
		d.branchPicker.Hide()
	}
}

// ReturnToPath shows the dialog again after a local create was turned back
// before it started (Cancel on "Directory Not Found"), keeping what was
// entered and putting focus on the Path row so a mistyped path can be fixed
// (#2913). name is the Name value to restore: a derived name is not kept, so
// it follows the corrected path.
func (d *NewDialog) ReturnToPath(name string) {
	d.nameInput.SetValue(name)
	d.visible = true
	if idx := d.indexOf(focusPath); idx >= 0 {
		d.focusIndex = idx
		d.updateFocus()
	}
}

// IsVisible returns whether the dialog is visible
func (d *NewDialog) IsVisible() bool {
	return d.visible
}

func (d *NewDialog) sanitizePath(raw string) string {
	path := strings.Trim(strings.TrimSpace(raw), "'\"")
	// Fix malformed paths that have ~ in the middle (e.g., "/some/path~/actual/path")
	// This can happen when textinput suggestion appends instead of replaces.
	if idx := strings.Index(path, "~/"); idx > 0 {
		path = path[idx:]
	}
	return path
}

func (d *NewDialog) resolveCommand() string {
	if d.remoteTarget && d.customCommandSelected() {
		if value := strings.TrimSpace(d.commandInput.Value()); value != "" {
			return value
		}
	}
	if d.commandCursor >= 0 && d.commandCursor < len(d.presetCommands) {
		if command := d.presetCommands[d.commandCursor]; command != "" {
			return command
		}
	}
	return strings.TrimSpace(d.commandInput.Value())
}

// GetValues returns the current dialog values with expanded paths
func (d *NewDialog) GetValues() (name, path, command string) {
	name = strings.TrimSpace(d.nameInput.Value())
	// Fix: sanitize input to remove surrounding quotes that cause path issues
	path = d.sanitizePath(d.pathInput.Value())

	// Expand environment variables and ~ prefix
	path = session.ExpandPath(path)

	// Get command - either from preset or custom input
	command = d.resolveCommand()

	return name, path, command
}

// GetRemoteValues returns dialog values for a remote host. Unlike GetValues,
// it does not expand ~ or environment variables locally because those paths
// belong to the remote machine.
func (d *NewDialog) GetRemoteValues() (name, path, command string) {
	name = strings.TrimSpace(d.nameInput.Value())
	path = d.sanitizePath(d.pathInput.Value())
	command = d.resolveCommand()
	if command == "antigravity" && d.remoteCatalog != nil && d.remoteCatalog.Legacy {
		// Older Agent Deck versions accept a raw command but don't know
		// the Antigravity preset name.
		command = "agy"
	}
	return name, path, command
}

// ToggleWorktree toggles the worktree checkbox.
// When enabling, auto-populates the branch name from the session name.
func (d *NewDialog) ToggleWorktree() {
	d.worktreeEnabled = !d.worktreeEnabled
	d.worktreeToggled = true // user made an explicit choice; see #1185.
	if d.worktreeEnabled {
		d.autoBranchFromName()
	}
	d.rebuildFocusTargets()
}

// IsWorktreeExplicit reports whether the worktree state reflects an explicit
// user choice (the checkbox was toggled) rather than the config default
// (`[worktree] default_enabled`). Used by #1185 to decide whether a worktree on
// a non-repo dir should fail loudly (explicit) or fall back to a normal
// session (default).
func (d *NewDialog) IsWorktreeExplicit() bool {
	return d.worktreeToggled
}

// autoBranchFromName sets the branch input to "<prefix><session-name>" if the
// name field is non-empty and the branch hasn't been manually edited.
func (d *NewDialog) autoBranchFromName() {
	name := strings.TrimSpace(d.nameInput.Value())
	if name == "" && !d.createsOffMachine() {
		// An empty local name becomes the derived name on submit, so the
		// branch follows that name (#2913).
		name = d.DerivedName()
	}
	if name == "" {
		return
	}
	// Run the name through the git sanitizer (same as the fork dialog) so a
	// title with spaces or ':' doesn't prefill a branch the dialog's own
	// ValidateBranchName then refuses. The prefix is user config and may
	// legitimately contain '/', so only the name part is sanitized.
	//
	// The sanitizer can still leave a leading/trailing '.' or '/' (e.g. "*.foo"
	// -> ".foo", "~/x" -> "/x"); git rejects a ref component starting with '.'
	// and an empty one, so trim those before they reach `worktree add`.
	slug := strings.Trim(git.SanitizeBranchName(name), "./")
	branch := d.branchPrefix + slug
	if slug == "" || git.ValidateBranchName(branch) != nil {
		// Nothing usable came out. Clear rather than return, so the field can't
		// keep a branch derived from an earlier name; an empty branch surfaces
		// as "Branch name required for worktree" on submit instead of silently
		// creating the worktree on the wrong branch.
		d.branchInput.SetValue("")
		d.branchAutoSet = true
		return
	}
	d.branchInput.SetValue(branch)
	d.branchAutoSet = true
}

// IsWorktreeEnabled returns whether worktree mode is enabled
func (d *NewDialog) IsWorktreeEnabled() bool {
	return d.worktreeEnabled
}

// GetValuesWithWorktree returns all values including worktree settings
func (d *NewDialog) GetValuesWithWorktree() (name, path, command, branch string, worktreeEnabled bool) {
	name, path, command = d.GetValues()
	branch = strings.TrimSpace(d.branchInput.Value())
	worktreeEnabled = d.worktreeEnabled
	return
}

// IsGeminiYoloMode returns whether YOLO mode is enabled for Gemini
func (d *NewDialog) IsGeminiYoloMode() bool {
	return d.geminiOptions.GetYoloMode()
}

// GetCodexYoloMode returns the Codex YOLO mode state
func (d *NewDialog) GetCodexYoloMode() bool {
	return d.codexOptions.GetYoloMode()
}

// GetHermesYoloMode returns the Hermes YOLO mode state
func (d *NewDialog) GetHermesYoloMode() bool {
	return d.hermesOptions.GetYoloMode()
}

// GetKimiOptions returns the selected Kimi launch options.
func (d *NewDialog) GetKimiOptions() *session.KimiOptions {
	if d.GetSelectedCommand() != "kimi" {
		return nil
	}
	return d.kimiOptions.GetOptions()
}

// IsSandboxEnabled returns whether Docker sandbox mode is enabled.
func (d *NewDialog) IsSandboxEnabled() bool {
	return d.sandboxEnabled
}

// ToggleSandbox toggles Docker sandbox mode.
func (d *NewDialog) ToggleSandbox() {
	d.sandboxEnabled = !d.sandboxEnabled
	d.rebuildFocusTargets()
}

// ToggleMultiRepo toggles multi-repo mode.
// When enabling, initializes multiRepoPaths with the current pathInput value.
// When disabling, collapses back to the first path.
func (d *NewDialog) ToggleMultiRepo() {
	if d.remoteCatalog != nil && d.remoteCatalog.Legacy {
		return
	}
	d.multiRepoEnabled = !d.multiRepoEnabled
	if d.multiRepoEnabled {
		currentPath := strings.TrimSpace(d.pathInput.Value())
		if currentPath != "" {
			d.multiRepoPaths = []string{currentPath}
		} else {
			d.multiRepoPaths = []string{""}
		}
		d.multiRepoPathCursor = 0
		d.multiRepoEditing = false
	} else {
		// Collapse back to the first non-empty path
		if len(d.multiRepoPaths) > 0 {
			d.pathInput.SetValue(d.multiRepoPaths[0])
		}
		d.multiRepoPaths = nil
		d.multiRepoPathCursor = 0
		d.multiRepoEditing = false
	}
	d.rebuildFocusTargets()
}

// GetMultiRepoPaths returns the multi-repo paths and enabled state.
func (d *NewDialog) GetMultiRepoPaths() ([]string, bool) {
	if !d.multiRepoEnabled {
		return nil, false
	}
	// Return non-empty, expanded paths
	var paths []string
	for _, p := range d.multiRepoPaths {
		p = strings.TrimSpace(p)
		if p != "" {
			p = strings.Trim(p, "'\"")
			if idx := strings.Index(p, "~/"); idx > 0 {
				p = p[idx:]
			}
			p = session.ExpandPath(p)
			paths = append(paths, p)
		}
	}
	return paths, true
}

// IsMultiRepoEditing returns true when the user is editing a path in the multi-repo list.
// Used by the parent to prevent enter from submitting the form.
func (d *NewDialog) IsMultiRepoEditing() bool {
	return d.multiRepoEnabled && d.currentTarget() == focusMultiRepo
}

// GetSelectedCommand returns the currently selected command/tool
func (d *NewDialog) GetSelectedCommand() string {
	if d.commandCursor >= 0 && d.commandCursor < len(d.presetCommands) {
		return d.presetCommands[d.commandCursor]
	}
	return ""
}

func (d *NewDialog) selectedToolSupportsModel() bool {
	return session.SupportsLaunchModel(d.toolKind(d.GetSelectedCommand()))
}

func (d *NewDialog) selectedToolSupportsReasoningEffort() bool {
	return session.SupportsLaunchReasoningEffort(d.toolKind(d.GetSelectedCommand()))
}

// reasoningEffortChoices lists "" (tool default) then the efforts the selected
// tool accepts, narrowed to the typed model when the CLI was probed (#2388).
// A remote target uses the lists from that host's -capabilities.
func (d *NewDialog) reasoningEffortChoices() []string {
	model := strings.TrimSpace(d.modelInput.Value())
	if d.remoteTarget {
		if tool := d.remoteCatalogTool(d.GetSelectedCommand()); tool != nil && len(tool.ReasoningEfforts) > 0 {
			efforts := tool.ReasoningEfforts
			if perModel := tool.ModelEfforts[model]; len(perModel) > 0 {
				efforts = perModel
			}
			return append([]string{""}, efforts...)
		}
	}
	return append([]string{""}, session.LaunchReasoningEffortsForModel(d.toolKind(d.GetSelectedCommand()), model)...)
}

// dropUnsupportedReasoningEffort clears a selected effort the current tool and
// model no longer accept, so a model change never submits an effort the
// launch would reject (#2388). A still-valid selection is kept.
func (d *NewDialog) dropUnsupportedReasoningEffort() {
	if !slices.Contains(d.reasoningEffortChoices(), d.reasoningEffort) {
		d.reasoningEffort = ""
	}
}

func (d *NewDialog) remoteCatalogTool(name string) *session.RemoteCreationTool {
	if d.remoteCatalog == nil {
		return nil
	}
	for i := range d.remoteCatalog.Tools {
		if d.remoteCatalog.Tools[i].Name == name {
			return &d.remoteCatalog.Tools[i]
		}
	}
	return nil
}

func (d *NewDialog) cycleReasoningEffort(delta int) {
	choices := d.reasoningEffortChoices()
	if len(choices) <= 1 {
		d.reasoningEffort = ""
		return
	}
	idx := 0
	for i, choice := range choices {
		if choice == d.reasoningEffort {
			idx = i
			break
		}
	}
	idx = (idx + delta + len(choices)) % len(choices)
	d.reasoningEffort = choices[idx]
	d.pendingToolDefault = false
}

func (d *NewDialog) updateModelPlaceholder() {
	// One neutral placeholder for every tool. A per-tool example ID here read
	// as an already-chosen model ("it picked claude-sonnet-4-6 by itself");
	// the examples live on the hint line below the field instead.
	d.modelInput.Placeholder = "tool default (↓ to browse)"
}

func (d *NewDialog) modelInputHint() string {
	if d.remoteTarget {
		return "Model IDs are resolved on the remote host"
	}
	switch cmd := d.GetSelectedCommand(); {
	case session.IsClaudeCompatible(cmd):
		return "Examples: claude-opus-5-5, claude-sonnet-5, claude-haiku-4-5"
	case cmd == "gemini":
		return "Examples: gemini-3.1-pro-preview, gemini-3-flash-preview, gemini-2.5-pro"
	case cmd == "opencode":
		return "Examples: openai/gpt-5.5, openai/gpt-5.4, anthropic/claude-opus-5-5"
	case cmd == "omp":
		return "Primary model; use OMP Options below for multi-model and role routing"
	case session.IsCodexCompatible(cmd):
		return "Examples: gpt-6-sol, gpt-6-luna, gpt-5.6-sol, gpt-5.5"
	default:
		return ""
	}
}

// GetLaunchModelID returns the optional model/version override for supported tools.
func (d *NewDialog) GetLaunchModelID() string {
	if !d.selectedToolSupportsModel() {
		return ""
	}
	return modelIDFromDisplay(d.GetSelectedCommand(), strings.TrimSpace(d.modelInput.Value()))
}

// GetLaunchReasoningEffort returns the optional native effort override for
// Claude- and Codex-compatible tools. Empty means tool default.
func (d *NewDialog) GetLaunchReasoningEffort() string {
	if !d.selectedToolSupportsReasoningEffort() {
		return ""
	}
	return d.reasoningEffort
}

// GetClaudeOptions returns the Claude-specific options (only relevant if command is "claude")
func (d *NewDialog) GetClaudeOptions() *session.ClaudeOptions {
	if !d.isClaudeSelected() {
		return nil
	}
	opts := d.claudeOptions.GetOptions()
	opts.Effort = d.GetLaunchReasoningEffort()
	return opts
}

// GetOMPOptions returns every first-class OMP launch control from the dialog.
func (d *NewDialog) GetOMPOptions() *session.OMPOptions {
	if d.GetSelectedCommand() != "omp" {
		return nil
	}
	return d.ompOptions.GetOptions(d.GetLaunchModelID())
}

// GetClaudeExtraArgs returns the user-supplied claude CLI tokens from the
// options panel. Returns nil for non-claude tools. Tokens are whitespace-split;
// for values with embedded spaces, use `ad-fork add --extra-arg`.
func (d *NewDialog) GetClaudeExtraArgs() []string {
	if !d.isClaudeSelected() {
		return nil
	}
	return d.claudeOptions.GetExtraArgs()
}

// GetClaudeStartQuery returns the user-supplied claude startup query from
// the options panel (v1.7.67, #725). Returns "" for non-claude tools. The
// value is a single string — NEVER split on spaces — and is assigned by
// the caller to Instance.StartupQuery for single-shot emission on the
// new-session command line.
func (d *NewDialog) GetClaudeStartQuery() string {
	if !d.isClaudeSelected() {
		return ""
	}
	return d.claudeOptions.GetStartQuery()
}

// GetClaudeAccount returns the named account slot picked in the options
// panel (#924), or "" when the session should inherit the existing
// conductor/group/env chain. Assigned by the caller to Instance.Account.
func (d *NewDialog) GetClaudeAccount() string {
	if !d.isClaudeSelected() {
		return ""
	}
	account := d.claudeOptions.GetAccount()
	if account == "auto" && d.claudeOptions.autoChoice && !d.remoteTarget {
		cfg, err := session.LoadUserConfig()
		if err != nil || cfg == nil {
			return ""
		}
		choice := *cfg
		choice.Claude.DefaultAccount = "auto"
		account, _ = session.NewSessionAccountChoice(&choice, d.parentGroupPath, d.selectedConductor(), d.accountSessions)
	}
	return account
}

// ResetRemoteDefaults clears every option the dialog pre-filled from THIS
// machine's config.toml before a remote target is shown. A remote session is
// created by the server's own `agent-deck add`, which applies the server's
// defaults; the dialog therefore starts from "server default" and forwards
// only what the user switches on. Without this reset a local
// [claude].dangerous_mode or default_model would silently travel to a host
// whose administrator configured otherwise.
//
// The worktree branch prefix is cleared too: the remote's own `add -w` applies
// the server's [worktree].branch_prefix, so an auto-filled branch travels as
// the bare slug and is prefixed exactly once, on the server. A branch the user
// types is forwarded verbatim. The account row is emptied because it listed
// this machine's slots; the server's slots arrive via SetRemoteAccounts.
func (d *NewDialog) ResetRemoteDefaults() {
	d.remoteTarget = true
	d.commandInput.SetValue("")
	d.remoteCatalog = nil
	d.validationErr = "Loading remote creation options..."
	d.localPresetCommands = append([]string(nil), d.presetCommands...)
	d.presetCommands = nil
	d.presetLabels = nil
	d.commandCursor = 0
	d.inheritedSettings = nil
	d.inheritedExpanded = false
	d.conductorSessions = nil
	d.conductorLabels = nil
	d.conductorCursor = 0
	d.modelSuggestions = nil
	d.worktreeEnabled = false
	d.worktreeToggled = false
	d.branchInput.SetValue("")
	d.branchAutoSet = false
	d.branchPrefix = ""
	d.branchInput.Placeholder = "branch-name"
	d.sandboxEnabled = false
	d.multiRepoEnabled = false
	d.multiRepoPaths = nil
	d.modelInput.SetValue("")
	d.reasoningEffort = ""
	d.claudeOptions.SetFromOptions(&session.ClaudeOptions{SessionMode: "new"})
	d.claudeOptions.SetExtraArgs(nil)
	d.claudeOptions.SetAccounts(nil)
	d.claudeOptions.SetDefaultAccount("") // #2895: the local default never travels
	d.geminiOptions.SetDefaults(false)
	d.codexOptions.SetDefaults(false)
	d.hermesOptions.SetDefaults(false)
	d.kimiOptions.SetDefaults(session.KimiPermissionAlwaysAsk)
	d.rebuildFocusTargets()
}

// SetRemoteAccounts populates the account row with the slot names configured
// on the target remote (its `accounts --json`). Only names are offered; the
// server resolves the chosen one against its own config.toml. An empty list
// hides the row, so a remote without named slots (or one too old to report
// them) never shows a control whose value it would reject.
func (d *NewDialog) SetRemoteAccounts(names []string) {
	d.claudeOptions.SetAccounts(names)
	d.rebuildFocusTargets()
}

// SetRemoteMCPs populates the MCP row with the names defined on the target
// remote (its `mcp list --quiet`, names only). Only names are offered; the server resolves
// each pick against its own config.toml when it runs `add --mcp`. An empty
// list hides the row, so a remote without MCPs (or one too old to report
// them) never shows a control whose value it would reject. Earlier picks
// are cleared: they were made against another list.
func (d *NewDialog) SetRemoteMCPs(names []string) {
	d.remoteMCPs = names
	d.remoteMCPChecked = nil
	d.remoteMCPCursor = 0
	d.rebuildFocusTargets()
}

// GetRemoteMCPs returns the picked remote MCP names in the remote's order,
// for RemoteAddOptions.MCPs. A local opening never has any, and neither does
// a tool the remote `add --mcp` would refuse (the row is hidden for those).
func (d *NewDialog) GetRemoteMCPs() []string {
	if !d.hasRemoteMCPRow() {
		return nil
	}
	var picked []string
	for _, name := range d.remoteMCPs {
		if d.remoteMCPChecked[name] {
			picked = append(picked, name)
		}
	}
	return picked
}

// hasRemoteMCPRow reports whether the remote MCP row is rendered and focusable:
// the remote reported MCPs and the selected tool can attach them. The gate is
// the same predicate the local m key uses (ToolSupportsMCPManager); without it
// the remote `add` registers the session and then fails on the MCP write,
// leaving an unstarted session behind on the server.
func (d *NewDialog) hasRemoteMCPRow() bool {
	return len(d.remoteMCPs) > 0 && session.ToolSupportsMCPManager(d.toolKind(d.resolveCommand()))
}

// dropRemoteMCPPicksIfUnsupported clears the picks when the selected tool
// cannot attach MCPs, so a pick made under claude never travels after the
// user switches to shell or another tool without MCP support.
func (d *NewDialog) dropRemoteMCPPicksIfUnsupported() {
	if len(d.remoteMCPs) > 0 && !session.ToolSupportsMCPManager(d.toolKind(d.resolveCommand())) {
		d.remoteMCPChecked = nil
		d.remoteMCPCursor = 0
	}
}

// toggleRemoteMCP flips the pick under the cursor.
func (d *NewDialog) toggleRemoteMCP() {
	if d.remoteMCPCursor < 0 || d.remoteMCPCursor >= len(d.remoteMCPs) {
		return
	}
	if d.remoteMCPChecked == nil {
		d.remoteMCPChecked = make(map[string]bool)
	}
	name := d.remoteMCPs[d.remoteMCPCursor]
	d.remoteMCPChecked[name] = !d.remoteMCPChecked[name]
}

// moveRemoteMCPCursor moves the highlight along the row, wrapping.
func (d *NewDialog) moveRemoteMCPCursor(step int) {
	if n := len(d.remoteMCPs); n > 0 {
		d.remoteMCPCursor = ((d.remoteMCPCursor+step)%n + n) % n
	}
}

// GetRemoteCreateOptions collects everything the dialog forwards to a session
// created on a remote (the TUI counterpart of `remote <name> add ...`). Paths
// and names are passed through untouched for the server to resolve. A field
// the remote `add` command cannot express is refused with a message for the
// dialog instead of being dropped, so what the user sees is what the server
// gets.
func (d *NewDialog) GetRemoteCreateOptions() (session.RemoteAddOptions, string) {
	name, path, command := d.GetRemoteValues()
	opts := session.RemoteAddOptions{
		Tool:    command,
		Title:   name,
		Path:    path,
		Group:   d.GetSelectedGroup(),
		Sandbox: d.IsSandboxEnabled(),
	}
	if d.remoteTarget && (d.remoteCatalog == nil || len(d.presetCommands) == 0) {
		return opts, "Remote creation capabilities are not loaded; wait for the remote catalog or reopen the dialog"
	}
	if d.multiRepoEnabled {
		var paths []string
		for _, value := range d.multiRepoPaths {
			if value = strings.Trim(strings.TrimSpace(value), "'\""); value != "" {
				paths = append(paths, value)
			}
		}
		if len(paths) < 2 {
			return opts, "Multi-repo mode requires at least 2 paths"
		}
		opts.Path, opts.AdditionalPaths = paths[0], paths[1:]
	}
	if d.worktreeEnabled {
		opts.WorktreeBranch = strings.TrimSpace(d.branchInput.Value())
	}

	if d.remoteCatalog != nil && d.remoteCatalog.Legacy {
		if err := d.remoteCatalog.ValidateOptions(opts); err != nil {
			return opts, err.Error()
		}
		return opts, ""
	}
	opts.Model = d.GetLaunchModelID()
	opts.MCPs = d.GetRemoteMCPs()
	opts.ParentID = d.GetParentSessionID()
	opts.ReasoningEffort = d.GetLaunchReasoningEffort()

	switch {
	case d.isClaudeSelected():
		opts.Account = d.GetClaudeAccount()
		opts.StartQuery = d.GetClaudeStartQuery()
		claudeOpts := d.GetClaudeOptions()
		opts.ClaudeOptions = claudeOpts
		if claudeOpts.SessionMode == "resume" && claudeOpts.ResumeSessionID != "" {
			opts.ResumeSessionID = strings.TrimSpace(claudeOpts.ResumeSessionID)
		}
		opts.ExtraArgs = d.GetClaudeExtraArgs()
	case d.toolKind(command) == "codex":
		opts.Yolo = d.GetCodexYoloMode()
	case command == "gemini":
		opts.Yolo = d.IsGeminiYoloMode()
	case command == "hermes":
		opts.Yolo = d.GetHermesYoloMode()
	case command == "kimi":
		opts.KimiPermissionMode = d.GetKimiOptions().PermissionMode
	}
	if d.toolKind(command) == "codex" || command == "gemini" || command == "hermes" {
		value := opts.Yolo
		opts.YoloOverride = &value
	}
	if d.remoteCatalog != nil {
		if err := d.remoteCatalog.ValidateOptions(opts); err != nil {
			return opts, err.Error()
		}
	}

	return opts, ""
}

// isClaudeSelected returns true if the selected command is Claude or a claude-compatible custom tool
func (d *NewDialog) isClaudeSelected() bool {
	if d.commandCursor < 0 || d.commandCursor >= len(d.presetCommands) {
		return false
	}
	return d.toolKind(d.presetCommands[d.commandCursor]) == "claude"
}

// Validate checks if the dialog values are valid and returns an error message if not
func (d *NewDialog) Validate() string {
	msg, _ := d.validate()
	return msg
}

// ShowValidationError shows why the form cannot be created and moves focus to
// the field at fault (ASK-110: Enter creates from any row, so the reason must
// land where the user can fix it).
func (d *NewDialog) ShowValidationError() string {
	msg, target := d.validate()
	if msg == "" {
		return ""
	}
	d.SetError(msg)
	if idx := d.indexOf(target); idx >= 0 {
		d.focusIndex = idx
		d.updateFocus()
	}
	return msg
}

// validate returns the first validation error and the row it belongs to.
func (d *NewDialog) validate() (string, focusTarget) {
	name := strings.TrimSpace(d.nameInput.Value())
	// Fix: sanitize input to remove surrounding quotes that cause path issues
	path := strings.Trim(strings.TrimSpace(d.pathInput.Value()), "'\"")

	// An empty local name is taken from the folder on submit (ASK-110); a
	// remote create (a remote row, or a remote/sandbox picked in the Where
	// row) still needs one, its own add command names nothing.
	if name == "" && d.createsOffMachine() {
		return "Session name cannot be empty", focusName
	}

	// Check name length
	if len(name) > MaxNameLength {
		return fmt.Sprintf("Session name too long (max %d characters)", MaxNameLength), focusName
	}

	// Check for empty path
	if path == "" && !d.multiRepoEnabled {
		return "Project path cannot be empty", focusPath
	}

	// Validate multi-repo paths
	if d.multiRepoEnabled {
		nonEmpty := 0
		seen := make(map[string]bool)
		for _, p := range d.multiRepoPaths {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			expanded := strings.Trim(p, "'\"")
			if !d.remoteTarget {
				expanded = session.ExpandPath(expanded)
			}
			// #1706: submit resolves every declared path to an absolute one, so
			// the duplicate key must be resolved too — otherwise "repo" and
			// "./repo" pass this check and then collapse into the same path.
			// Dedupe key only; the entered values are left untouched.
			if abs, err := filepath.Abs(expanded); !d.remoteTarget && err == nil {
				expanded = abs
			}
			if seen[expanded] {
				return "Duplicate paths in multi-repo mode", focusMultiRepo
			}
			seen[expanded] = true
			nonEmpty++
		}
		if nonEmpty < 2 {
			return "Multi-repo mode requires at least 2 paths", focusMultiRepo
		}
	}

	// Validate worktree branch if enabled
	if d.worktreeEnabled {
		branch := strings.TrimSpace(d.branchInput.Value())
		if branch == "" {
			return "Branch name required for worktree", focusBranch
		}
		if err := git.ValidateBranchName(branch); err != nil {
			return err.Error(), focusBranch
		}
	}

	// Default account on a host whose ~/.claude has no login would open
	// Claude's first-run screen; refuse here, where the user can still act.
	// A sandboxed session logs in through its own credential store, so skip it.
	if !d.createsOffMachine() && !d.sandboxEnabled && d.isClaudeSelected() && d.GetClaudeAccount() == "" && session.AmbientClaudeConfigDir() == "" {
		if cfg, err := session.LoadUserConfig(); err == nil {
			group := d.parentGroupPath
			if group == "" {
				_, projectPath, _ := d.GetValues()
				group = session.GroupPathForProject(projectPath)
			}
			if _, accErr := session.ResolveNewSessionAccount(cfg, d.presetCommands[d.commandCursor], group, d.selectedConductor(), d.accountSessions...); accErr != nil {
				return accErr.Error(), focusName
			}
		}
	}

	return "", focusName // Valid
}

// DerivedName is the session name an empty local Name field gets on submit,
// and the name the empty field previews: the base name of the folder (the
// first path in multi-repo mode) after ~, $VARS and a relative path are
// resolved the way the create resolves them, cut to MaxNameLength and made
// unique against titleTaken (#2913). It is "" when the folder has no usable
// base name (the create then generates one).
func (d *NewDialog) DerivedName() string {
	_, path, _ := d.GetValues()
	if paths, ok := d.GetMultiRepoPaths(); ok {
		path = ""
		if len(paths) > 0 {
			path = paths[0]
		}
	}
	if path == "" {
		return ""
	}
	if abs, err := absLocalProjectPath(path); err == nil {
		path = abs
	}
	base := filepath.Base(path)
	if base == "" || base == "." || base == "/" {
		return ""
	}
	return uniqueTitleWithin(base, MaxNameLength, d.titleTaken)
}

// uniqueTitleWithin returns base, or base with the first free "-N" suffix,
// cut so the result is at most max bytes (the limit the Name field checks).
func uniqueTitleWithin(base string, max int, taken func(string) bool) string {
	base = cutToBytes(base, max)
	if taken == nil || !taken(base) {
		return base
	}
	for i := 2; i < 1000; i++ {
		suffix := fmt.Sprintf("-%d", i)
		candidate := cutToBytes(base, max-len(suffix)) + suffix
		if !taken(candidate) {
			return candidate
		}
	}
	return base
}

// cutToBytes shortens s to at most n bytes without splitting a rune.
func cutToBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := 0
	for i := range s {
		if i > n {
			break
		}
		cut = i // rune start; s[:i] has i <= n bytes
	}
	return s[:cut]
}

// SetError sets an inline validation error displayed inside the dialog
func (d *NewDialog) SetError(msg string) {
	d.validationErr = msg
}

// ClearError clears the inline validation error
func (d *NewDialog) ClearError() {
	d.validationErr = ""
}

// currentTarget returns the focusTarget at the current focusIndex.
func (d *NewDialog) currentTarget() focusTarget {
	if d.focusIndex < 0 || d.focusIndex >= len(d.focusTargets) {
		return focusName
	}
	return d.focusTargets[d.focusIndex]
}

// indexOf returns the index of target in focusTargets, or -1 if absent.
func (d *NewDialog) indexOf(target focusTarget) int {
	for i, t := range d.focusTargets {
		if t == target {
			return i
		}
	}
	return -1
}

// rebuildFocusTargets builds the ordered list of active focusable elements
// based on current dialog state (sandbox, worktree, tool options visibility).
func (d *NewDialog) rebuildFocusTargets() {
	// UX top-3 #3: the hot path is Name -> Tool -> (Model) -> Path. The Model
	// override stays grouped with the tool selector; Path follows. The Multi-repo
	// toggle moves below the common fields ("below the fold") so the 90% flow
	// (type name, tool already right, submit) is never interrupted by an advanced
	// option. In multi-repo mode the single Path field is hidden — its path list
	// lives under focusMultiRepo below the fold instead.
	// Onboarding (ASK-211): Name, Agent and Path come first, one line each,
	// so Path is on screen at 80x24; the model rows follow.
	targets := []focusTarget{focusName, focusCommand}
	if !d.multiRepoEnabled {
		targets = append(targets, focusPath)
	}
	// The hooks line sits right under Path (prototype): it is what the first
	// Enter agrees to, so it stays on screen at 80x24.
	if d.showHooksLine() {
		targets = append(targets, focusHooks)
	}
	modelTargets := func() {
		if d.selectedToolSupportsModel() {
			targets = append(targets, focusModel)
		}
		if d.selectedToolSupportsReasoningEffort() {
			targets = append(targets, focusReasoningEffort)
		}
	}
	if !d.firstSession {
		modelTargets()
	}
	if d.hasWhereRow() {
		targets = append(targets, focusWhere)
	}
	// Onboarding (ASK-211): worktree, Docker sandbox and multi-repo sit
	// behind "More options", closed by default; a setting already on keeps
	// its rows open (advancedShown). For a first session the model rows
	// fold there too (modelRowsFolded).
	targets = append(targets, focusMore)
	if d.firstSession && !d.modelRowsFolded() {
		modelTargets()
	}
	if d.advancedShown() {
		targets = append(targets, focusWorktree, focusSandbox)
		if d.sandboxEnabled && len(d.inheritedSettings) > 0 {
			targets = append(targets, focusInherited)
		}
		if d.worktreeEnabled {
			targets = append(targets, focusBranch)
		}
		// Multi-repo requires a catalog-aware remote parser.
		if d.remoteCatalog == nil || !d.remoteCatalog.Legacy {
			targets = append(targets, focusMultiRepo)
		}
	}
	if len(d.conductorSessions) > 0 {
		targets = append(targets, focusConductor)
	}
	if d.hasRemoteMCPRow() {
		targets = append(targets, focusRemoteMCPs)
	}
	if d.toolOptions != nil && d.toolOptionsShown() {
		targets = append(targets, focusOptions)
	}
	// The Create button is always last: Enter walks the form top to bottom and
	// lands here, so nothing is created until the user asks for it (Ctrl+S
	// remains the create-from-anywhere shortcut).
	targets = append(targets, focusCreate)
	d.focusTargets = targets
	// Clamp focusIndex to valid range.
	if d.focusIndex >= len(d.focusTargets) {
		d.focusIndex = len(d.focusTargets) - 1
	}
	if d.focusIndex < 0 {
		d.focusIndex = 0
	}
}

// updateToolOptions sets d.toolOptions to the panel matching the current tool selection.
func (d *NewDialog) updateToolOptions() {
	cmd := d.toolKind(d.GetSelectedCommand())
	d.updateModelPlaceholder()
	d.modelSuggestionCursor = 0
	d.modelSuggestionActive = false
	d.modelSuggestionHidden = false
	d.modelNavigated = false
	d.filterModelSuggestions()
	d.dropUnsupportedReasoningEffort()
	switch {
	case session.IsClaudeCompatible(cmd):
		d.toolOptions = d.claudeOptions
	case cmd == "gemini":
		d.toolOptions = d.geminiOptions
	case cmd == "codex":
		d.toolOptions = d.codexOptions
	case cmd == "hermes":
		d.toolOptions = d.hermesOptions
	case cmd == "kimi":
		d.toolOptions = d.kimiOptions
	case cmd == "omp":
		d.toolOptions = d.ompOptions
	default:
		d.toolOptions = nil
	}
	d.dropRemoteMCPPicksIfUnsupported()
	d.rebuildFocusTargets()
}

func (d *NewDialog) updateFocus() {
	d.nameInput.Blur()
	d.pathInput.Blur()
	d.commandInput.Blur()
	d.modelInput.Blur()
	d.branchInput.Blur()
	d.claudeOptions.Blur()
	d.geminiOptions.Blur()
	d.codexOptions.Blur()
	d.hermesOptions.Blur()
	d.kimiOptions.Blur()
	d.ompOptions.Blur()

	// Reset dropdown and soft-select state when focus changes.
	d.pathSoftSelected = false
	d.suggestionsActive = false
	d.suggestionsHidden = false
	d.modelSuggestionActive = false
	d.modelSuggestionHidden = false
	switch d.currentTarget() {
	case focusName:
		d.nameInput.Focus()
	case focusPath:
		if d.pathInput.Value() != "" {
			d.pathSoftSelected = true
			// Keep pathInput blurred — we render custom reverse-video style.
			// pathInput.Focus() is called when soft-select exits.
		} else {
			d.pathInput.Focus()
		}
	case focusCommand:
		if d.customCommandSelected() { // shell.
			d.commandInput.Focus()
		}
	case focusModel:
		d.modelInput.Focus()
	case focusReasoningEffort, focusWorktree, focusSandbox, focusConductor, focusInherited, focusRemoteMCPs, focusWhere, focusCreate, focusHooks, focusMore:
		// Checkbox/toggle rows, conductor dropdown and Create button — no text input to focus.
	case focusBranch:
		d.branchInput.Focus()
	case focusOptions:
		if d.toolOptions != nil {
			// Keep the current agent while its options panel is in use.
			d.pendingToolDefault = false
			d.toolOptions.Focus()
		}
	}
}

func (d *NewDialog) moveFocus(delta int) {
	if len(d.focusTargets) == 0 {
		return
	}
	d.focusIndex += delta
	for d.focusIndex < 0 {
		d.focusIndex += len(d.focusTargets)
	}
	if d.focusIndex >= len(d.focusTargets) {
		d.focusIndex %= len(d.focusTargets)
	}
	d.updateFocus()
	// Moving backwards into the tool options panel enters it at its last row,
	// mirroring the forward walk that leaves from that row.
	if delta < 0 && d.currentTarget() == focusOptions && d.toolOptions != nil {
		d.toolOptions.FocusLast()
	}
}

func isNewDialogTabKey(msg tea.KeyMsg) bool {
	return msg.Type == tea.KeyTab || msg.String() == "tab"
}

func isNewDialogShiftTabKey(msg tea.KeyMsg) bool {
	switch msg.String() {
	case "shift+tab", "shift-tab", "backtab", "btab":
		return true
	default:
		return msg.Type == tea.KeyShiftTab
	}
}

// Update handles key messages.
// isTextInputFocused returns true when a text input field is actively receiving
// keystrokes. Single-letter shortcuts must be suppressed in this state.
func (d *NewDialog) isTextInputFocused() bool {
	switch d.currentTarget() {
	case focusName, focusPath, focusModel, focusBranch:
		return true
	case focusCommand:
		return d.customCommandSelected() // custom command input
	case focusMultiRepo:
		return d.multiRepoEditing
	default:
		return false
	}
}

func (d *NewDialog) Update(msg tea.Msg) (*NewDialog, tea.Cmd) {
	if !d.visible {
		return d, nil
	}

	var cmd tea.Cmd
	maxIdx := len(d.focusTargets) - 1
	cur := d.currentTarget()

	switch msg := msg.(type) {
	case tea.KeyMsg:
		if d.branchPicker != nil && d.branchPicker.IsVisible() {
			if selected, handled := d.branchPicker.Update(msg); handled {
				if d.branchPicker == nil || !d.branchPicker.IsVisible() {
					d.branchInput.Focus()
				}
				if selected != "" {
					d.branchInput.SetValue(selected)
					d.branchInput.SetCursor(len(selected))
					d.branchAutoSet = false
					d.ClearError()
				}
				return d, nil
			}
		}

		// Recent sessions picker handling
		if d.showRecentPicker && len(d.recentSessions) > 0 {
			switch msg.String() {
			case "ctrl+n", "down", "j":
				d.recentSessionCursor = (d.recentSessionCursor + 1) % len(d.recentSessions)
				d.previewRecentSession(d.recentSessions[d.recentSessionCursor])
				return d, nil
			case "ctrl+p", "up", "k":
				d.recentSessionCursor--
				if d.recentSessionCursor < 0 {
					d.recentSessionCursor = len(d.recentSessions) - 1
				}
				d.previewRecentSession(d.recentSessions[d.recentSessionCursor])
				return d, nil
			case "enter":
				// Fields already applied via preview — just close picker.
				d.showRecentPicker = false
				d.recentSnapshot = nil
				d.pathSoftSelected = true
				return d, nil
			case "esc", "ctrl+r":
				// Cancel — restore original form state.
				if d.recentSnapshot != nil {
					d.restoreSnapshot(d.recentSnapshot)
					d.recentSnapshot = nil
				}
				d.showRecentPicker = false
				return d, nil
			}
			return d, nil // Consume all other keys while picker is open
		}

		// Toggle recent sessions picker
		if msg.String() == "ctrl+r" && len(d.recentSessions) > 0 {
			d.recentSnapshot = d.saveSnapshot()
			d.showRecentPicker = true
			d.recentSessionCursor = 0
			d.previewRecentSession(d.recentSessions[0])
			return d, nil
		}

		// Issue #896 sub-bug 4: when the path-suggestions popup is visible
		// and the user is actively editing the path (pathInput focused,
		// not soft-selected), arrow keys auto-activate the popup so the
		// suggestionsActive handler below takes over and home.go's Enter
		// handler can pick the highlighted suggestion (sub-bug 3).
		//
		// Issue #1020 (@JMBattista): in soft-select mode (Tab-landed on a
		// path field with a pre-filled value, pathInput blurred), Up/Down
		// must NOT auto-activate — they must fall through to form-field
		// navigation so the user can escape the path section. Explicit
		// entry into popup-nav stays available via Space or Right, handled
		// in the soft-select block just below.
		if !d.suggestionsActive && d.currentTarget() == focusPath &&
			len(d.pathSuggestions) > 0 && !d.suggestionsHidden &&
			!d.pathSoftSelected {
			if s := msg.String(); s == "down" || s == "up" {
				d.suggestionsActive = true
				d.pathInput.Blur()
				d.suggestionNavigated = true
				// fall through to the suggestionsActive arrow handler below
			}
		}
		if !d.modelSuggestionActive && d.currentTarget() == focusModel &&
			!d.modelSuggestionHidden && d.selectedToolSupportsModel() {
			if s := msg.String(); s == "down" || s == "up" {
				d.openModelSuggestions()
				d.modelNavigated = true
				// fall through to the modelSuggestionActive arrow handler below
			}
		}

		// Suggestions dropdown active: arrow keys navigate, space/enter select,
		// left/esc exit. The dropdown shows a synthetic "Type custom path..."
		// entry at index 0, followed by real suggestions at indices 1..N.
		if d.suggestionsActive && d.currentTarget() == focusPath {
			if isNewDialogTabKey(msg) {
				d.DismissSuggestions()
				d.moveFocus(1)
				return d, nil
			}
			if isNewDialogShiftTabKey(msg) {
				d.DismissSuggestions()
				d.moveFocus(-1)
				return d, nil
			}
			total := len(d.pathSuggestions) + 1 // +1 for the "Type custom" entry
			switch msg.String() {
			case "down", "j", "ctrl+n":
				d.pathSuggestionCursor = (d.pathSuggestionCursor + 1) % total
				return d, nil
			case "up", "k", "ctrl+p":
				d.pathSuggestionCursor--
				if d.pathSuggestionCursor < 0 {
					d.pathSuggestionCursor = total - 1
				}
				return d, nil
			case " ", "enter":
				// Space: apply highlighted entry + close dropdown (stay in form).
				// #1190: selecting the synthetic "✎ Type custom path…" entry
				// (cursor 0) must land the user in the focused path input so they
				// can type — it must NOT advance focus to the next field. Only
				// Enter on a real suggestion (cursor > 0) applies + advances.
				customSelected := d.pathSuggestionCursor == 0
				d.ApplyHighlightedSuggestion()
				d.DismissSuggestions()
				if msg.String() == "enter" && !customSelected {
					d.moveFocus(1)
				}
				return d, nil
			case "left", "h", "esc":
				d.suggestionsActive = false
				d.pathInput.Focus()
				return d, nil
			}
			return d, nil // consume all other keys while dropdown is active
		}

		if d.modelSuggestionActive && d.currentTarget() == focusModel {
			if isNewDialogTabKey(msg) {
				d.DismissModelSuggestions()
				d.moveFocus(1)
				return d, nil
			}
			if isNewDialogShiftTabKey(msg) {
				d.DismissModelSuggestions()
				d.moveFocus(-1)
				return d, nil
			}
			total := len(d.modelSuggestions) + 1 // +1 for the "Type custom" entry
			switch msg.String() {
			case "down", "j":
				d.modelSuggestionCursor = (d.modelSuggestionCursor + 1) % total
				return d, nil
			case "up", "k":
				d.modelSuggestionCursor--
				if d.modelSuggestionCursor < 0 {
					d.modelSuggestionCursor = total - 1
				}
				return d, nil
			case " ", "enter":
				// #1190: selecting the synthetic "✎ Type custom model ID…" entry
				// (cursor 0) keeps focus on the model input so the user can type;
				// only Enter on a real suggestion (cursor > 0) applies + advances.
				customSelected := d.modelSuggestionCursor == 0
				d.ApplyHighlightedModelSuggestion()
				d.DismissModelSuggestions()
				if msg.String() == "enter" && !customSelected {
					d.moveFocus(1)
				}
				return d, nil
			case "left", "h", "esc":
				d.modelSuggestionActive = false
				d.modelInput.Focus()
				return d, nil
			}
			return d, nil
		}

		// Soft-select interception for path field
		if d.currentTarget() == focusPath && d.pathSoftSelected {
			// Space or Right enters the suggestions dropdown.
			if msg.String() == " " || msg.Type == tea.KeyRight {
				d.suggestionsActive = true
				d.pathSuggestionCursor = 0 // start on "Type custom" entry
				d.pathSoftSelected = false
				d.pathInput.Blur()
				return d, nil
			}
			switch msg.Type {
			case tea.KeyRunes:
				// Printable char: clear field, focus textinput, let rune fall through
				d.pathSoftSelected = false
				d.pathInput.SetValue("")
				d.pathInput.SetCursor(0)
				d.pathInput.Focus()
				d.pathCycler.Reset()
				// DON'T return — let the rune reach textinput.Update() below
			case tea.KeyBackspace, tea.KeyDelete:
				d.pathSoftSelected = false
				d.pathInput.SetValue("")
				d.pathInput.SetCursor(0)
				d.pathInput.Focus()
				d.pathCycler.Reset()
				d.filterPathSuggestions()
				return d, nil // consume the key
			case tea.KeyLeft:
				d.pathSoftSelected = false
				d.pathInput.Focus() // exit soft-select, allow editing
			}
			// Tab, Enter, Esc, Ctrl+N, Ctrl+P, Up, Down fall through to existing handlers
		}

		if isNewDialogTabKey(msg) {
			// On path field (or multi-repo path editing): trigger autocomplete or cycle through matches.
			isPathEditing := cur == focusPath || d.multiRepoEditing
			if isPathEditing && !d.remoteTarget {
				path := d.pathInput.Value()
				// The form shows the start folder as ~/... (ASK-211): stat the
				// expanded path, or a complete folder reads as partial and Tab
				// re-completes it instead of moving on.
				info, err := os.Stat(session.ExpandPath(path))
				isDir := err == nil && info.IsDir()
				isPartial := !isDir || strings.HasSuffix(path, string(os.PathSeparator))

				if d.pathCycler.IsActive() || isPartial {
					if d.pathCycler.IsActive() {
						d.pathInput.SetValue(d.pathCycler.Next())
						d.pathInput.SetCursor(len(d.pathInput.Value()))
						return d, nil
					}
					matches, err := session.GetDirectoryCompletions(path)
					if err == nil && len(matches) > 0 {
						d.pathCycler.SetMatches(matches)
						d.pathInput.SetValue(d.pathCycler.Next())
						d.pathInput.SetCursor(len(d.pathInput.Value()))
						return d, nil
					}
				}
			}

			// On path field: apply selected suggestion ONLY if user explicitly navigated.
			// Cursor 0 = "Type custom" (no-op); cursor 1..N maps to pathSuggestions[0..N-1].
			if isPathEditing && d.suggestionNavigated && d.pathSuggestionCursor > 0 {
				suggestionIdx := d.pathSuggestionCursor - 1
				if suggestionIdx < len(d.pathSuggestions) {
					d.pathInput.SetValue(d.pathSuggestions[suggestionIdx])
					d.pathInput.SetCursor(len(d.pathInput.Value()))
				}
			}
			// When editing a multi-repo path, Tab is only for autocomplete — don't move focus.
			if d.multiRepoEditing {
				return d, nil
			}
			if cur == focusModel {
				if d.modelNavigated && d.modelSuggestionCursor > 0 {
					d.ApplyHighlightedModelSuggestion()
				}
				d.DismissModelSuggestions()
			}
			// Walk the tool options rows one at a time; Tab used to jump from
			// the panel's first row straight back to Name, leaving Skip
			// permissions / Extra args / Start query / Account reachable only
			// via ↓.
			if cur == focusOptions && d.toolOptions != nil && !d.toolOptions.AtBottom() {
				return d, d.toolOptions.Update(msg)
			}
			// Issue #896 (problem 1): don't advance focus from a non-empty path
			// that doesn't point to an existing directory. Tab should stick to
			// the input until the user has a usable path; otherwise it silently
			// jumps to the agent selector and the typed path is left dangling.
			if isPathEditing && !d.remoteTarget {
				v := strings.Trim(strings.TrimSpace(d.pathInput.Value()), "'\"")
				if d.remoteTarget && v != "" {
					d.moveFocus(1)
					return d, nil
				}
				if v != "" {
					expanded := session.ExpandPath(v)
					if info, err := os.Stat(expanded); err != nil || !info.IsDir() {
						return d, nil
					}
				}
			}
			// Move to next field.
			d.moveFocus(1)
			// Reset navigation flag when leaving path field.
			if d.currentTarget() != focusPath {
				d.suggestionNavigated = false
			}
			return d, cmd
		}

		if isNewDialogShiftTabKey(msg) {
			d.DismissSuggestions()
			d.DismissModelSuggestions()
			if cur == focusOptions && d.toolOptions != nil && !d.toolOptions.AtTop() {
				return d, d.toolOptions.Update(msg)
			}
			d.moveFocus(-1)
			return d, nil
		}

		switch msg.String() {
		case "ctrl+n":
			// Next suggestion (cursor space includes synthetic "Type custom" at 0).
			if (cur == focusPath || d.multiRepoEditing) && len(d.pathSuggestions) > 0 {
				d.pathSoftSelected = false
				d.pathInput.Focus() // exit soft-select, focus for future input.
				d.pathSuggestionCursor = (d.pathSuggestionCursor + 1) % (len(d.pathSuggestions) + 1)
				d.suggestionNavigated = true
				return d, nil
			}
			// Emacs fallback: advance to next form field (mirrors "down").
			if cur == focusConductor {
				total := len(d.conductorSessions) + 1
				if d.conductorCursor < total-1 {
					d.conductorCursor++
					d.reapplyDefaultAccount()
					return d, nil
				}
			}
			if cur == focusMultiRepo && d.multiRepoEnabled && !d.multiRepoEditing {
				if d.multiRepoPathCursor < len(d.multiRepoPaths)-1 {
					d.multiRepoPathCursor++
					return d, nil
				}
			}
			if cur == focusOptions && d.toolOptions != nil && !d.toolOptions.AtBottom() {
				return d, d.toolOptions.Update(tea.KeyMsg{Type: tea.KeyDown})
			}
			if d.focusIndex < maxIdx {
				d.focusIndex++
				d.updateFocus()
			}
			return d, nil

		case "ctrl+p":
			// Previous suggestion (cursor space includes synthetic "Type custom" at 0).
			if (cur == focusPath || d.multiRepoEditing) && len(d.pathSuggestions) > 0 {
				d.pathSoftSelected = false
				d.pathInput.Focus() // exit soft-select, focus for future input.
				d.pathSuggestionCursor--
				if d.pathSuggestionCursor < 0 {
					d.pathSuggestionCursor = len(d.pathSuggestions)
				}
				d.suggestionNavigated = true
				return d, nil
			}
			// Emacs fallback: retreat to previous form field (mirrors "shift+tab"/"up").
			if cur == focusConductor {
				if d.conductorCursor > 0 {
					d.conductorCursor--
					d.reapplyDefaultAccount()
					return d, nil
				}
			}
			if cur == focusMultiRepo && d.multiRepoEnabled && !d.multiRepoEditing {
				if d.multiRepoPathCursor > 0 {
					d.multiRepoPathCursor--
					return d, nil
				}
			}
			if cur == focusOptions && d.toolOptions != nil && !d.toolOptions.AtTop() {
				return d, d.toolOptions.Update(tea.KeyMsg{Type: tea.KeyUp})
			}
			// Same walk as ↑/Shift+Tab, so moving back into the options
			// panel lands on its last row.
			d.moveFocus(-1)
			return d, nil

		case "ctrl+w", "alt+backspace":
			// Path-aware backward word delete: stop at '/', not just whitespace.
			// Default bubbles textinput behaviour wipes the entire field for
			// path values that contain no spaces. Issue #896.
			switch {
			case cur == focusPath || (cur == focusMultiRepo && d.multiRepoEditing):
				d.pathSoftSelected = false
				d.pathInput.Focus()
				deleteWordBackwardPath(&d.pathInput)
				d.suggestionNavigated = false
				d.suggestionsActive = false
				d.suggestionsHidden = false
				d.pathSuggestionCursor = 0
				d.pathCycler.Reset()
				d.filterPathSuggestions()
				return d, nil
			case cur == focusBranch:
				deleteWordBackwardPath(&d.branchInput)
				d.branchAutoSet = false
				return d, nil
			}

		case "ctrl+f":
			if cur == focusBranch {
				if d.remoteTarget {
					d.SetError("Remote branch names are validated on creation; type the branch name")
					return d, nil
				}
				if d.branchPicker == nil {
					d.branchPicker = NewBranchPickerDialog()
				}
				d.branchPicker.SetSize(d.width, d.height)
				if err := d.branchPicker.Show(strings.Trim(strings.TrimSpace(d.pathInput.Value()), "'\""), d.branchInput.Value()); err != nil {
					d.SetError(err.Error())
				} else {
					d.ClearError()
					d.branchInput.Focus()
				}
				return d, nil
			}

		case "down":
			if cur == focusConductor {
				total := len(d.conductorSessions) + 1 // +1 for "None"
				if d.conductorCursor < total-1 {
					d.conductorCursor++
					d.reapplyDefaultAccount()
					return d, nil
				}
			}
			if cur == focusMultiRepo && d.multiRepoEnabled && !d.multiRepoEditing {
				if d.multiRepoPathCursor < len(d.multiRepoPaths)-1 {
					d.multiRepoPathCursor++
					return d, nil
				}
			}
			if cur == focusOptions && d.toolOptions != nil && !d.toolOptions.AtBottom() {
				return d, d.toolOptions.Update(msg)
			}
			if d.focusIndex < maxIdx {
				d.focusIndex++
				d.updateFocus()
			}
			return d, nil

		case "up":
			if cur == focusConductor {
				if d.conductorCursor > 0 {
					d.conductorCursor--
					d.reapplyDefaultAccount()
					return d, nil
				}
			}
			if cur == focusMultiRepo && d.multiRepoEnabled && !d.multiRepoEditing {
				if d.multiRepoPathCursor > 0 {
					d.multiRepoPathCursor--
					return d, nil
				}
			}
			if cur == focusOptions && d.toolOptions != nil && !d.toolOptions.AtTop() {
				return d, d.toolOptions.Update(msg)
			}
			d.moveFocus(-1)
			return d, nil

		case "esc":
			if d.multiRepoEditing {
				// Cancel editing, revert to the stored value
				d.multiRepoEditing = false
				d.pathInput.Blur()
				return d, nil
			}
			// #1162 bug 2: Esc inside the model picker dismisses ONLY the picker
			// and keeps the form alive with focus on the model field, instead of
			// cancelling the entire new-session flow. A second Esc (picker already
			// dismissed) falls through to Hide(). The parent forwards Esc here
			// whenever IsModelPickerOpen() is true.
			if d.IsModelPickerOpen() {
				d.DismissModelSuggestions()
				d.modelInput.Focus()
				return d, nil
			}
			d.Hide()
			return d, nil

		case "enter":
			if cur == focusPath {
				// Issue #1536: Enter on a path that already resolves to an
				// existing directory advances to the next field instead of
				// re-opening the browse dropdown. Previously Enter here
				// unconditionally re-activated suggestions, so after typing a
				// custom path Enter looped straight back into browse and only
				// Ctrl+S proceeded. This mirrors the #896 Tab guard. The
				// soft-selected pre-fill (the group default / cwd) advances the
				// same way — browsing it is Space or → — so a plain Enter walk
				// never stalls on an already-usable path. Enter still opens
				// browse for empty or not-yet-existing paths (where the
				// dropdown is genuinely useful).
				v := strings.Trim(strings.TrimSpace(d.pathInput.Value()), "'\"")
				if d.remoteTarget && v != "" {
					d.moveFocus(1)
					return d, nil
				}
				if v != "" {
					expanded := session.ExpandPath(v)
					if info, err := os.Stat(expanded); err == nil && info.IsDir() {
						d.moveFocus(1)
						if d.currentTarget() != focusPath {
							d.suggestionNavigated = false
						}
						return d, nil
					}
				}
				d.suggestionsActive = true
				d.suggestionsHidden = false
				d.pathSoftSelected = false
				d.pathInput.Blur()
				return d, nil
			}
			if cur == focusModel {
				// Enter accepts whatever is in the field (empty = tool default)
				// and moves on. Opening the list is ↓ or Space; Enter used to
				// open it, and Enter on the list's default "Type custom" entry
				// closed it again, so Enter never left this row.
				d.moveFocus(1)
				return d, nil
			}
			if cur == focusMultiRepo && d.multiRepoEnabled {
				if d.multiRepoEditing {
					// Save the edited path back
					d.multiRepoPaths[d.multiRepoPathCursor] = strings.TrimSpace(d.pathInput.Value())
					d.multiRepoEditing = false
					d.pathInput.Blur()
					d.pathCycler.Reset()
				} else {
					// Start editing: load path into pathInput
					d.multiRepoEditing = true
					d.pathInput.SetValue(d.multiRepoPaths[d.multiRepoPathCursor])
					d.pathInput.SetCursor(len(d.pathInput.Value()))
					d.pathInput.Focus()
					d.pathCycler.Reset()
					d.suggestionNavigated = false
					d.pathSuggestionCursor = 0
					d.filterPathSuggestions()
				}
				return d, nil
			}
			// Enter-advances mode: every remaining row (name, branch, tool,
			// effort, checkboxes, conductor, tool options) steps to the next
			// field, so typing a name + Enter no longer silently creates a
			// session with all defaults. Inside the tool options panel that
			// means the next option row; past its last row focus leaves for the
			// Create button. Only focusCreate reaches home.go's submit path
			// (shouldHandleEnterLocally); with the toggle off home.go never
			// forwards Enter here, and the guard keeps it correct regardless.
			if d.enterAdvances && cur != focusCreate {
				if cur == focusOptions && d.toolOptions != nil && !d.toolOptions.AtBottom() {
					return d, d.toolOptions.Update(tea.KeyMsg{Type: tea.KeyTab})
				}
				d.moveFocus(1)
			}
			return d, nil

		case "left":
			if cur == focusCommand {
				if len(d.presetCommands) == 0 {
					return d, nil
				}
				d.pendingToolDefault = false
				d.commandCursor--
				if d.commandCursor < 0 {
					d.commandCursor = len(d.presetCommands) - 1
				}
				d.modelInput.SetValue("")
				d.updateToolOptions()
				d.updateFocus()
				return d, nil
			}
			if cur == focusReasoningEffort {
				d.cycleReasoningEffort(-1)
				return d, nil
			}
			if cur == focusWhere {
				d.cycleWhere(-1)
				return d, nil
			}
			if cur == focusRemoteMCPs {
				d.moveRemoteMCPCursor(-1)
				return d, nil
			}
			if cur == focusOptions && d.toolOptions != nil {
				return d, d.toolOptions.Update(msg)
			}

		case "right":
			if cur == focusCommand {
				if len(d.presetCommands) == 0 {
					return d, nil
				}
				d.pendingToolDefault = false
				d.commandCursor = (d.commandCursor + 1) % len(d.presetCommands)
				d.modelInput.SetValue("")
				d.updateToolOptions()
				d.updateFocus()
				return d, nil
			}
			if cur == focusReasoningEffort {
				d.cycleReasoningEffort(1)
				return d, nil
			}
			if cur == focusWhere {
				d.cycleWhere(1)
				return d, nil
			}
			if cur == focusRemoteMCPs {
				d.moveRemoteMCPCursor(1)
				return d, nil
			}
			if cur == focusOptions && d.toolOptions != nil {
				return d, d.toolOptions.Update(msg)
			}

		case "w":
			if cur == focusCommand && !d.isTextInputFocused() {
				d.ToggleWorktree()
				d.rebuildFocusTargets()
				if d.worktreeEnabled {
					if idx := d.indexOf(focusBranch); idx >= 0 {
						d.focusIndex = idx
					}
					d.updateFocus()
				}
				return d, nil
			}

		case "s":
			if cur == focusCommand && !d.isTextInputFocused() {
				d.ToggleSandbox()
				if !d.sandboxEnabled {
					d.inheritedExpanded = false
				}
				d.rebuildFocusTargets()
				return d, nil
			}

		case "m":
			if cur == focusCommand && !d.isTextInputFocused() {
				d.ToggleMultiRepo()
				d.rebuildFocusTargets()
				return d, nil
			}

		case "a":
			if cur == focusMultiRepo && d.multiRepoEnabled && !d.multiRepoEditing {
				// Pre-fill with parent directory of the last path
				defaultPath := ""
				for i := len(d.multiRepoPaths) - 1; i >= 0; i-- {
					if p := strings.TrimSpace(d.multiRepoPaths[i]); p != "" {
						if d.remoteTarget {
							defaultPath = filepath.Dir(p)
						} else {
							defaultPath = filepath.Dir(session.ExpandPath(p))
						}
						if defaultPath != "" && defaultPath != "." {
							// Collapse home dir back to ~
							if home, err := os.UserHomeDir(); !d.remoteTarget && err == nil && strings.HasPrefix(defaultPath, home) {
								defaultPath = "~" + defaultPath[len(home):]
							}
							defaultPath += string(os.PathSeparator)
						} else {
							defaultPath = ""
						}
						break
					}
				}
				d.multiRepoPaths = append(d.multiRepoPaths, defaultPath)
				d.multiRepoPathCursor = len(d.multiRepoPaths) - 1
				// Auto-enter edit mode for the new path
				d.multiRepoEditing = true
				d.pathInput.SetValue(defaultPath)
				d.pathInput.SetCursor(len(defaultPath))
				d.pathInput.Focus()
				d.pathCycler.Reset()
				d.suggestionNavigated = false
				d.pathSuggestionCursor = 0
				d.filterPathSuggestions()
				return d, nil
			}

		case "d":
			if cur == focusMultiRepo && d.multiRepoEnabled && !d.multiRepoEditing && len(d.multiRepoPaths) > 1 {
				d.multiRepoPaths = append(d.multiRepoPaths[:d.multiRepoPathCursor], d.multiRepoPaths[d.multiRepoPathCursor+1:]...)
				if d.multiRepoPathCursor >= len(d.multiRepoPaths) {
					d.multiRepoPathCursor = len(d.multiRepoPaths) - 1
				}
				return d, nil
			}

		case "y":
			if !d.isTextInputFocused() {
				selectedCmd := d.GetSelectedCommand()
				if cur == focusCommand && (selectedCmd == "gemini" || selectedCmd == "codex" || selectedCmd == "hermes" || selectedCmd == "kimi") && d.toolOptions != nil {
					d.pendingToolDefault = false
					d.toolOptions.Update(msg)
					return d, nil
				}
				if cur == focusOptions && d.toolOptions != nil {
					d.toolOptions.Update(msg)
					return d, nil
				}
			}

		case " ":
			if cur == focusModel && !d.modelSuggestionActive {
				// Space (like ↓) steps into the model list; a model ID never
				// contains a space, so the input loses nothing.
				d.openModelSuggestions()
				return d, nil
			}
			if cur == focusReasoningEffort {
				d.cycleReasoningEffort(1)
				return d, nil
			}
			if cur == focusWhere {
				d.cycleWhere(1)
				return d, nil
			}
			if cur == focusHooks {
				d.hooksTicked = !d.hooksTicked
				d.pendingToolDefault = false
				return d, nil
			}
			if cur == focusMore {
				d.toggleMoreOptions()
				return d, nil
			}
			if cur == focusWorktree {
				d.ToggleWorktree()
				d.rebuildFocusTargets()
				if d.worktreeEnabled {
					if idx := d.indexOf(focusBranch); idx >= 0 {
						d.focusIndex = idx
					}
					d.updateFocus()
				}
				return d, nil
			}
			if cur == focusSandbox {
				d.ToggleSandbox()
				if !d.sandboxEnabled {
					d.inheritedExpanded = false
				}
				d.rebuildFocusTargets()
				return d, nil
			}
			if cur == focusMultiRepo {
				d.ToggleMultiRepo()
				d.rebuildFocusTargets()
				return d, nil
			}
			if cur == focusInherited {
				d.inheritedExpanded = !d.inheritedExpanded
				return d, nil
			}
			if cur == focusRemoteMCPs {
				d.toggleRemoteMCP()
				return d, nil
			}
			if cur == focusOptions && d.toolOptions != nil {
				return d, d.toolOptions.Update(msg)
			}
		}
	}

	// Update focused input.
	switch cur {
	case focusName:
		oldName := d.nameInput.Value()
		d.nameInput, cmd = d.nameInput.Update(msg)
		if d.worktreeEnabled && d.branchAutoSet && d.nameInput.Value() != oldName {
			d.autoBranchFromName()
		}
	case focusPath:
		oldValue := d.pathInput.Value()
		d.pathInput, cmd = d.pathInput.Update(msg)
		if d.pathInput.Value() != oldValue {
			// A branch derived from an empty name follows the folder (#2913).
			if d.worktreeEnabled && d.branchAutoSet && strings.TrimSpace(d.nameInput.Value()) == "" {
				d.autoBranchFromName()
			}
			d.suggestionNavigated = false
			d.suggestionsActive = false
			d.suggestionsHidden = false // typing re-opens the dropdown
			d.pathSuggestionCursor = 0
			d.pathCycler.Reset()
			d.filterPathSuggestions()
		}
	case focusCommand:
		if d.customCommandSelected() {
			d.commandInput, cmd = d.commandInput.Update(msg)
		}
	case focusModel:
		oldValue := d.modelInput.Value()
		d.modelInput, cmd = d.modelInput.Update(msg)
		if d.modelInput.Value() != oldValue {
			d.pendingToolDefault = false
			d.modelSuggestionActive = false
			d.modelSuggestionHidden = false
			d.modelSuggestionCursor = 0
			d.modelNavigated = false
			d.filterModelSuggestions()
			d.dropUnsupportedReasoningEffort()
		}
	case focusMultiRepo:
		// When editing a multi-repo path, forward keystrokes to pathInput.
		if d.multiRepoEditing {
			oldValue := d.pathInput.Value()
			d.pathInput, cmd = d.pathInput.Update(msg)
			if d.pathInput.Value() != oldValue {
				d.suggestionNavigated = false
				d.pathSuggestionCursor = 0
				d.pathCycler.Reset()
				d.filterPathSuggestions()
			}
		}
	case focusWorktree, focusSandbox, focusConductor, focusInherited, focusRemoteMCPs, focusWhere, focusHooks, focusMore:
		// Checkbox/toggle rows and conductor dropdown — no text input to update.
	case focusBranch:
		oldBranch := d.branchInput.Value()
		d.branchInput, cmd = d.branchInput.Update(msg)
		if d.branchInput.Value() != oldBranch {
			d.branchAutoSet = false
			if d.branchPicker != nil && d.branchPicker.IsVisible() {
				d.branchPicker.SetQuery(d.branchInput.Value())
			}
		}
	case focusOptions:
		if d.toolOptions != nil {
			cmd = d.toolOptions.Update(msg)
		}
	}

	return d, cmd
}

// Returns the screen row/col where a dialog of the given size, in a terminal
// of (termWidth x termHeight), begins.
func dialogOrigin(termWidth, termHeight, dialogWidth, dialogHeight int) (row, col int) {
	return max(0, (termHeight-dialogHeight)/2), max(0, (termWidth-dialogWidth)/2)
}

// View renders the dialog.
// --- new-session field renderers (UX top-3 #3: Name -> Tool -> Path order) ---
// These render one logical field block each into content, so View() can lay
// them out in the hot-path order with the Multi-repo toggle below the fold.

// renderCommandSection renders the Tool (command) pill selector, the
// show_only_installed_tools fallback hint, and the custom-command input (shell).
// renderRemoteMCPRow draws the remote's MCP names as a row of checkboxes;
// the highlighted name is the one Space toggles.
func (d *NewDialog) renderRemoteMCPRow(focused bool) string {
	activeStyle := lipgloss.NewStyle().Foreground(ColorAccent).Bold(true)
	labelStyle := lipgloss.NewStyle().Foreground(ColorText)
	var b strings.Builder
	if focused {
		b.WriteString(activeStyle.Render("▶ ") + labelStyle.Render("MCPs (remote):"))
	} else {
		b.WriteString("  " + labelStyle.Render("MCPs (remote):"))
	}
	for i, name := range d.remoteMCPs {
		b.WriteString(" ")
		b.WriteString(renderCheckboxMark(d.remoteMCPChecked[name], focused && i == d.remoteMCPCursor))
		b.WriteString(" ")
		if focused && i == d.remoteMCPCursor {
			b.WriteString(activeStyle.Render(name))
		} else {
			b.WriteString(labelStyle.Render(name))
		}
	}
	b.WriteString("\n")
	return b.String()
}

func (d *NewDialog) renderCommandSection(content *strings.Builder, cur focusTarget, dialogWidth int) {
	labelStyle := lipgloss.NewStyle().Foreground(ColorText)
	activeLabelStyle := lipgloss.NewStyle().Foreground(ColorCyan).Bold(true)

	label := "  " + newDialogInlineLabel("Agent:")
	if cur == focusCommand {
		label = activeLabelStyle.Render("▶ " + newDialogInlineLabel("Agent:"))
	} else {
		label = labelStyle.Render(label)
	}

	// The shared pill renderer owns spacing and wraps whole tool names with
	// the same indent on continuation lines. The label sits in front of the
	// first row (onboarding, ASK-211: one line per field); missing tools are
	// grey.
	innerWidth := dialogWidth - 8 // Padding(2,4) → 4 columns each side.
	indent := strings.Repeat(" ", newDialogInlineIndent)
	var missing []bool
	anyMissing := false
	if d.hasLocalToolAvailability() {
		missing = make([]bool, len(d.presetCommands))
		for i, cmd := range d.presetCommands {
			missing[i] = !d.toolIsInstalled(cmd)
			anyMissing = anyMissing || missing[i]
		}
	}
	pills := renderToolPillsMarked(d.presetLabels, d.commandCursor, missing, indent, innerWidth)
	content.WriteString(label + strings.TrimPrefix(pills, indent))
	content.WriteString("\n")
	if d.awaitingFirstToolDefault() && d.validationErr != checkingInstalledAgents {
		dim := lipgloss.NewStyle().Foreground(ColorComment)
		content.WriteString(indent + "  " + dim.Render(checkingInstalledAgents) + "\n")
	} else if anyMissing {
		dim := lipgloss.NewStyle().Foreground(ColorComment)
		content.WriteString(indent + "  " + dim.Render("←→ change   grey = not installed"))
		content.WriteString("\n")
	}
	if lines := d.missingToolLines(); len(lines) > 0 {
		warn := lipgloss.NewStyle().Foreground(ColorYellow)
		for _, l := range lines {
			content.WriteString(indent + "  " + warn.Render(l))
			content.WriteString("\n")
		}
	}

	// show_only_installed_tools empty-fallback hint (issue #1259).
	if !d.remoteTarget && session.ToolFilterFallbackActive() {
		hintStyle := lipgloss.NewStyle().Foreground(ColorTextDim).Italic(true)
		content.WriteString("  ")
		content.WriteString(hintStyle.Render("No tools matched PATH; showing all. Set show_only_installed_tools = false to silence."))
		content.WriteString("\n")
	}
	content.WriteString("\n")

	// Custom command input (only if shell is selected).
	if d.customCommandSelected() {
		if cur == focusCommand {
			content.WriteString(activeLabelStyle.Render("  ▸ Custom:"))
		} else {
			content.WriteString(labelStyle.Render("    Custom:"))
		}
		content.WriteString("\n    ")
		content.WriteString(d.commandInput.View())
		content.WriteString("\n\n")
	}
}

// renderModelSection renders the optional per-session model override for tools
// that support it, recording the dropdown overlay offset.
func (d *NewDialog) renderModelSection(content *strings.Builder, cur focusTarget, dialogWidth int) {
	if !d.selectedToolSupportsModel() {
		return
	}
	labelStyle := lipgloss.NewStyle().Foreground(ColorText)
	activeLabelStyle := lipgloss.NewStyle().Foreground(ColorCyan).Bold(true)
	if cur == focusModel {
		content.WriteString(activeLabelStyle.Render("▶ Model ID:"))
	} else {
		content.WriteString(labelStyle.Render("  Model ID:"))
	}
	content.WriteString("\n  ")
	content.WriteString(d.modelInput.View())
	// #1162 bug 1: position the dropdown overlay using the *visual* (wrapped)
	// line count, not the raw newline count, because the command-button row above
	// the model field wraps at narrow widths.
	innerWidth := dialogWidth - 8 // Padding(2,4) → 4 columns each side.
	if innerWidth < 1 {
		innerWidth = 1
	}
	wrapped := lipgloss.NewStyle().Width(innerWidth).Render(content.String())
	d.modelLineOffset = lipgloss.Height(wrapped)
	if hint := d.modelInputHint(); hint != "" {
		dimStyle := lipgloss.NewStyle().Foreground(ColorComment)
		content.WriteString("\n  ")
		content.WriteString(dimStyle.Render(hint))
	}
	content.WriteString("\n\n")
}

func reasoningEffortLabel(effort string) string {
	switch effort {
	case "":
		return "Tool default"
	case "xhigh":
		return "Extra high (xhigh)"
	case "max":
		return "Max"
	default:
		return strings.ToUpper(effort[:1]) + effort[1:]
	}
}

func (d *NewDialog) renderReasoningEffortSection(content *strings.Builder, cur focusTarget) {
	if !d.selectedToolSupportsReasoningEffort() {
		return
	}
	labelStyle := lipgloss.NewStyle().Foreground(ColorText)
	activeLabelStyle := lipgloss.NewStyle().Foreground(ColorCyan).Bold(true)
	valueStyle := lipgloss.NewStyle().Foreground(ColorTextDim)
	if cur == focusReasoningEffort {
		content.WriteString(activeLabelStyle.Render("▶ Reasoning effort:"))
		content.WriteString(" ")
		content.WriteString(activeLabelStyle.Render("← " + reasoningEffortLabel(d.reasoningEffort) + " →"))
	} else {
		content.WriteString(labelStyle.Render("  Reasoning effort:"))
		content.WriteString(" ")
		content.WriteString(valueStyle.Render(reasoningEffortLabel(d.reasoningEffort)))
	}
	content.WriteString("\n\n")
}

// renderSinglePathSection renders the single project-path input (the common
// case). In multi-repo mode this is skipped — the path list renders under the
// Multi-repo toggle below the fold instead.
func (d *NewDialog) renderSinglePathSection(content *strings.Builder, cur focusTarget, dialogWidth int) {
	labelStyle := lipgloss.NewStyle().Foreground(ColorText)
	activeLabelStyle := lipgloss.NewStyle().Foreground(ColorCyan).Bold(true)
	if cur == focusPath {
		content.WriteString(activeLabelStyle.Render("▶ " + newDialogInlineLabel("Path:")))
	} else {
		content.WriteString(labelStyle.Render("  " + newDialogInlineLabel("Path:")))
	}
	if cur == focusPath && d.pathSoftSelected && d.pathInput.Value() != "" {
		// Soft-select highlight: render the textinput's own View() with reverse
		// colors so the blinking cursor is preserved (#765).
		savedTextStyle := d.pathInput.TextStyle
		d.pathInput.TextStyle = lipgloss.NewStyle().
			Background(ColorAccent).
			Foreground(ColorBg)
		content.WriteString(renderFieldBar(d.pathInput.View(), d.pathInput.Width))
		d.pathInput.TextStyle = savedTextStyle
	} else {
		content.WriteString(renderFieldBar(d.pathInput.View(), d.pathInput.Width))
	}
	content.WriteString("\n")

	// Record line offset for the path suggestions overlay. The Tool pills above
	// can wrap at narrow widths, so use the visual (wrapped) height rather than a
	// raw newline count (mirrors the model field).
	innerWidth := dialogWidth - 8
	if innerWidth < 1 {
		innerWidth = 1
	}
	wrapped := lipgloss.NewStyle().Width(innerWidth).Render(content.String())
	d.suggestionsLineOffset = lipgloss.Height(wrapped)
	content.WriteString("\n")
}

// renderMultiRepoSection renders the Multi-repo toggle and, when enabled, the
// path list. It lives below the common fields (below the fold).
func (d *NewDialog) renderMultiRepoSection(content *strings.Builder, cur focusTarget) {
	labelStyle := lipgloss.NewStyle().Foreground(ColorText)
	activeLabelStyle := lipgloss.NewStyle().Foreground(ColorCyan).Bold(true)

	multiRepoLabel := "Multi-repo mode"
	if cur == focusCommand {
		multiRepoLabel = "Multi-repo mode (m)"
	}
	content.WriteString(renderCheckboxLine(multiRepoLabel, d.multiRepoEnabled, cur == focusMultiRepo))
	if !d.multiRepoEnabled {
		return
	}

	dimStyle := lipgloss.NewStyle().Foreground(ColorComment)
	pathFocused := cur == focusMultiRepo
	if pathFocused {
		content.WriteString(activeLabelStyle.Render("▶ Paths:"))
	} else {
		content.WriteString(labelStyle.Render("  Paths:"))
	}
	content.WriteString("\n")
	if pathFocused {
		for i, p := range d.multiRepoPaths {
			isSelected := i == d.multiRepoPathCursor
			prefix := "    "
			if isSelected {
				prefix = "  ▸ "
			}
			if isSelected && d.multiRepoEditing {
				content.WriteString(fmt.Sprintf("%s%d. ", prefix, i+1))
				content.WriteString(d.pathInput.View())
				content.WriteString("\n")
			} else {
				display := p
				if display == "" {
					display = "(empty)"
				}
				if isSelected {
					content.WriteString(lipgloss.NewStyle().Foreground(ColorCyan).Bold(true).Render(
						fmt.Sprintf("%s%d. %s", prefix, i+1, display)))
				} else {
					content.WriteString(dimStyle.Render(
						fmt.Sprintf("%s%d. %s", prefix, i+1, display)))
				}
				content.WriteString("\n")
			}
		}
		content.WriteString(dimStyle.Render("    [a: add, d: remove, enter: edit, ↑↓: navigate]"))
		content.WriteString("\n")
		// Record line offset for suggestions overlay (rendered after dialog is placed).
		d.suggestionsLineOffset = strings.Count(content.String(), "\n")
	} else {
		for i, p := range d.multiRepoPaths {
			display := p
			if display == "" {
				display = "(empty)"
			}
			content.WriteString(dimStyle.Render(fmt.Sprintf("    %d. %s", i+1, display)))
			content.WriteString("\n")
		}
	}
	content.WriteString("\n")
}

func (d *NewDialog) View() string {
	if !d.visible {
		return ""
	}

	cur := d.currentTarget()

	// Styles
	titleStyle := lipgloss.NewStyle().
		Bold(true).
		Foreground(ColorCyan).
		MarginBottom(1)

	labelStyle := lipgloss.NewStyle().
		Foreground(ColorText)

	dialogWidth := d.effectiveDialogWidth()

	// The first session's short form (ASK-211) uses one row of vertical
	// padding so it fits 80x24 whole, More options included.
	padY := 2
	if d.firstSession {
		padY = 1
	}
	dialogStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ColorCyan).
		Background(ColorSurface).
		Padding(padY, 4).
		Width(dialogWidth)

	// Active field indicator style
	activeLabelStyle := lipgloss.NewStyle().
		Foreground(ColorCyan).
		Bold(true)

	// Build content
	var content strings.Builder
	focusLogicalLine := -1
	writeActiveLabel := func(label string) {
		focusLogicalLine = strings.Count(content.String(), "\n")
		content.WriteString(activeLabelStyle.Render(label))
	}
	markFocusedRow := func(target focusTarget) {
		if cur == target {
			focusLogicalLine = strings.Count(content.String(), "\n")
		}
	}

	// Title with parent group info
	title := "New Session"
	if d.remoteName != "" {
		title += " (remote: " + d.remoteName + ")"
	}
	content.WriteString(titleStyle.Render(title))
	content.WriteString("\n")
	groupInfoStyle := lipgloss.NewStyle().Foreground(ColorPurple) // Purple for group context
	content.WriteString(groupInfoStyle.Render("  in group: " + termtext.CleanField(d.parentGroupName)))
	content.WriteString("\n")

	if d.remoteCatalog != nil && d.remoteCatalog.Legacy {
		content.WriteString("\n")
		// Wrapped here at the box's inner width: left to the box, the wrap
		// would see the surface fill's codes (ASK-211 round 2) and break the
		// sentence at "agent-".
		content.WriteString(lipgloss.NewStyle().Foreground(ColorComment).Width(max(1, dialogWidth-8)).Render("  " + legacyRemoteCreationNotice))
		content.WriteString("\n")
	}

	// Recent sessions picker
	if d.showRecentPicker && len(d.recentSessions) > 0 {
		pickerHeaderStyle := lipgloss.NewStyle().Foreground(ColorComment)
		pickerSelectedStyle := lipgloss.NewStyle().Foreground(ColorCyan).Bold(true)
		pickerItemStyle := lipgloss.NewStyle().Foreground(ColorComment)

		content.WriteString("\n")
		content.WriteString(pickerHeaderStyle.Render(
			fmt.Sprintf("─ Recent Sessions (%d) ─ ↑↓ navigate │ Enter apply │ Esc close ─", len(d.recentSessions)),
		))
		content.WriteString("\n")

		maxShow := 5
		total := len(d.recentSessions)
		startIdx := 0
		endIdx := total
		if total > maxShow {
			startIdx = d.recentSessionCursor - maxShow/2
			if startIdx < 0 {
				startIdx = 0
			}
			endIdx = startIdx + maxShow
			if endIdx > total {
				endIdx = total
				startIdx = endIdx - maxShow
			}
		}

		if startIdx > 0 {
			content.WriteString(pickerItemStyle.Render(fmt.Sprintf("    ↑ %d more above", startIdx)))
			content.WriteString("\n")
		}

		for i := startIdx; i < endIdx; i++ {
			rs := d.recentSessions[i]
			// Format: Name  (tool @ ~/shortened/path)
			shortPath := rs.ProjectPath
			if home, err := os.UserHomeDir(); err == nil {
				shortPath = strings.Replace(shortPath, home, "~", 1)
			}
			toolLabel := rs.Tool
			if toolLabel == "" {
				toolLabel = "shell"
			}
			entry := termtext.CleanField(fmt.Sprintf("%s  (%s @ %s)", rs.Title, toolLabel, shortPath))

			if i == d.recentSessionCursor {
				content.WriteString(pickerSelectedStyle.Render("  ▶ " + entry))
			} else {
				content.WriteString(pickerItemStyle.Render("    " + entry))
			}
			content.WriteString("\n")
		}

		if endIdx < total {
			content.WriteString(pickerItemStyle.Render(fmt.Sprintf("    ↓ %d more below", total-endIdx)))
			content.WriteString("\n")
		}
	}
	content.WriteString("\n")

	// Name input
	// Onboarding (ASK-211): Name, Agent and Path are one line each.
	if cur == focusName {
		writeActiveLabel("▶ " + newDialogInlineLabel("Name:"))
	} else {
		content.WriteString(labelStyle.Render("  " + newDialogInlineLabel("Name:")))
	}
	// ASK-110: an empty local name is taken from the folder on submit; show
	// that name so Enter is not a guess.
	d.nameInput.Placeholder = "session-name"
	if !d.createsOffMachine() {
		if derived := d.DerivedName(); derived != "" {
			d.nameInput.Placeholder = derived
		}
	}
	content.WriteString(renderFieldBar(d.nameInput.View(), d.nameInput.Width))
	content.WriteString("\n\n")

	// Hot path: Agent -> Path right after Name (one line each, so Path shows
	// at 80x24 without scrolling), then the optional model rows. The
	// Multi-repo toggle and its path list sit under "More options"; in
	// multi-repo mode the single Path field is hidden.
	markFocusedRow(focusCommand)
	d.renderCommandSection(&content, cur, dialogWidth)
	if !d.multiRepoEnabled {
		markFocusedRow(focusPath)
		d.renderSinglePathSection(&content, cur, dialogWidth)
	}
	// The Claude hooks line (replaces the Claude Code Hooks box), right under
	// Path so the consent the first Enter gives is on screen at 80x24.
	if d.showHooksLine() {
		markFocusedRow(focusHooks)
		content.WriteString(d.renderHooksLine(cur == focusHooks, max(1, dialogWidth-8)))
		content.WriteString("\n")
	}
	modelRows := func() {
		markFocusedRow(focusModel)
		d.renderModelSection(&content, cur, dialogWidth)
		markFocusedRow(focusReasoningEffort)
		d.renderReasoningEffortSection(&content, cur)
	}
	if !d.firstSession {
		modelRows()
	}

	markFocusedRow(focusWhere)
	d.renderWhereSection(&content, cur)

	// "More options": worktree, Docker sandbox and multi-repo (and, for a
	// first session, the model rows and the tool's options).
	markFocusedRow(focusMore)
	content.WriteString(d.renderMoreOptionsLine(cur == focusMore))
	if d.firstSession && !d.modelRowsFolded() {
		content.WriteString("\n")
		modelRows()
	}
	if d.advancedShown() {
		// Worktree checkbox — individually focusable.
		worktreeLabel := "Create in worktree"
		if cur == focusCommand {
			worktreeLabel = "Create in worktree (w)"
		}
		markFocusedRow(focusWorktree)
		content.WriteString(renderCheckboxLine(worktreeLabel, d.worktreeEnabled, cur == focusWorktree))

		// Docker sandbox checkbox — individually focusable.
		sandboxLabel := "Run in Docker sandbox"
		if cur == focusCommand {
			sandboxLabel = "Run in Docker sandbox (s)"
		}
		markFocusedRow(focusSandbox)
		content.WriteString(renderCheckboxLine(sandboxLabel, d.sandboxEnabled, cur == focusSandbox))

		// Inherited Docker settings (only visible when sandbox is enabled).
		if d.sandboxEnabled && len(d.inheritedSettings) > 0 {
			focused := cur == focusInherited
			dimStyle := lipgloss.NewStyle().Foreground(ColorComment)
			settingStyle := lipgloss.NewStyle().Foreground(ColorTextDim)

			// Render toggle line.
			arrow := "▸"
			if d.inheritedExpanded {
				arrow = "▾"
			}
			summary := fmt.Sprintf("%d active", len(d.inheritedSettings))
			toggleLine := fmt.Sprintf("%s Docker Settings (%s)", arrow, summary)
			if focused {
				writeActiveLabel("▶ " + toggleLine)
			} else {
				content.WriteString("  " + dimStyle.Render(toggleLine))
			}
			content.WriteString("\n")

			// Render expanded settings.
			if d.inheritedExpanded {
				for _, s := range d.inheritedSettings {
					content.WriteString(settingStyle.Render(fmt.Sprintf("    %s: %s", s.label, s.value)))
					content.WriteString("\n")
				}
			}
		} else if d.sandboxEnabled {
			// Sandbox enabled but all defaults — show informational line.
			dimStyle := lipgloss.NewStyle().Foreground(ColorComment)
			content.WriteString("  " + dimStyle.Render("Docker Settings (all defaults)"))
			content.WriteString("\n")
		}

		// Branch input (only visible when worktree is enabled).
		if d.worktreeEnabled {
			content.WriteString("\n")
			if cur == focusBranch {
				writeActiveLabel("▶ Branch:")
			} else {
				content.WriteString(labelStyle.Render("  Branch:"))
			}
			content.WriteString("\n")
			content.WriteString("  ")
			content.WriteString(d.branchInput.View())
			content.WriteString("\n")
			if d.branchPicker != nil && d.branchPicker.IsVisible() {
				content.WriteString("  ")
				content.WriteString(strings.ReplaceAll(d.branchPicker.View(), "\n", "\n  "))
				content.WriteString("\n")
			}
		}

		// Multi-repo toggle (below the fold, UX top-3 #3). Its path list renders
		// here when enabled; in the common single-repo case it's just a checkbox.
		if d.remoteCatalog == nil || !d.remoteCatalog.Legacy {
			content.WriteString("\n")
			markFocusedRow(focusMultiRepo)
			d.renderMultiRepoSection(&content, cur)
		}

	}

	// Remote MCP picks (only for a remote target that reported MCPs).
	if d.hasRemoteMCPRow() {
		markFocusedRow(focusRemoteMCPs)
		content.WriteString(d.renderRemoteMCPRow(cur == focusRemoteMCPs))
	}

	// Conducting parent selector (only visible when conductor sessions exist).
	if len(d.conductorSessions) > 0 {
		focused := cur == focusConductor
		if focused {
			writeActiveLabel("▶ Conducting parent:")
		} else {
			content.WriteString(labelStyle.Render("  Conducting parent:"))
		}
		content.WriteString("\n")

		selectedStyle := lipgloss.NewStyle().Foreground(ColorCyan).Bold(true)
		itemStyle := lipgloss.NewStyle().Foreground(ColorComment)

		// Build item list: "None" + one entry per conductor session.
		type conductorItem struct {
			label string
			idx   int // 0 = None, 1..N = session index
		}
		items := make([]conductorItem, 0, len(d.conductorSessions)+1)
		items = append(items, conductorItem{label: "None", idx: 0})
		for i, cl := range conductorLabelsFor(d.conductorSessions, &d.conductorLabels) {
			name := termtext.CleanField(cl.name)
			shortPath := termtext.CleanField(cl.path)
			if home, err := os.UserHomeDir(); err == nil {
				shortPath = strings.Replace(shortPath, home, "~", 1)
			}
			label := name
			if shortPath != "" {
				label = fmt.Sprintf("%s  (%s)", name, shortPath)
			}
			items = append(items, conductorItem{label: label, idx: i + 1})
		}

		for _, item := range items {
			if item.idx == d.conductorCursor {
				content.WriteString(selectedStyle.Render("  ▶ " + item.label))
			} else {
				content.WriteString(itemStyle.Render("    " + item.label))
			}
			content.WriteString("\n")
		}
	}

	// Tool options panel
	if d.toolOptions != nil && d.toolOptionsShown() {
		content.WriteString("\n")
		panelStart := strings.Count(content.String(), "\n")
		if cur == focusOptions {
			focusLogicalLine = panelStart + d.toolOptions.FocusedLine()
		}
		content.WriteString(d.toolOptions.View())
	}

	// Create button: the explicit end of the Enter walk. Ctrl+S still creates
	// from any row.
	content.WriteString("\n")
	markFocusedRow(focusCreate)
	if cur == focusCreate {
		content.WriteString(activeLabelStyle.Render("▶ [ Create session ]"))
	} else {
		content.WriteString(labelStyle.Render("  [ Create session ]"))
	}
	content.WriteString("\n")

	// Inline validation error
	if d.validationErr != "" {
		errStyle := lipgloss.NewStyle().Foreground(ColorRed).Bold(true)
		content.WriteString("\n")
		content.WriteString(errStyle.Render("  ⚠ " + d.validationErr))
	}

	content.WriteString("\n")

	// Help text with better contrast
	helpStyle := lipgloss.NewStyle().
		Foreground(ColorComment). // Use consistent theme color
		MarginTop(1)
	recentPrefix := ""
	if len(d.recentSessions) > 0 {
		recentPrefix = "^R recent │ "
	}
	// Every row's footer says what Enter does there. By default (ASK-110)
	// Enter creates from any row; in the opt-in Enter-advances mode Enter
	// steps to the next field and only the Create button or Ctrl+S creates.
	rowHint := "Enter next │ ^S create"
	if !d.enterAdvances {
		rowHint = "Enter create"
	}
	helpText := recentPrefix + "Tab next │ ↑↓ navigate │ " + rowHint + " │ Esc cancel"
	if d.firstSession && !d.enterAdvances {
		// The first session's form, as in Sharjeel's prototype.
		helpText = "Tab next │ ←→ agent │ Space tick │ Enter create │ Esc cancel"
	}
	if cur == focusPath {
		if d.suggestionsActive {
			helpText = "↑/↓ navigate │ Space/Enter select │ Tab next │ Esc back"
		} else if !d.enterAdvances {
			if d.pathSoftSelected {
				helpText = "Type to replace │ Enter create │ Space/→ browse │ ← edit │ Esc cancel"
			} else {
				helpText = "Tab autocomplete │ Enter create │ Esc cancel"
			}
		} else if d.pathSoftSelected {
			helpText = "Type to replace │ Enter next │ Space/→ browse │ ← edit │ Esc cancel"
		} else {
			// Issue #1536: on a path that resolves to an existing directory,
			// Enter advances to the next field; otherwise it opens the browse
			// list. Advertise both so the typed-custom-path flow is discoverable.
			helpText = "Tab autocomplete │ Enter next/browse │ Esc cancel"
		}
	} else if cur == focusBranch {
		if d.branchPicker != nil && d.branchPicker.IsVisible() {
			helpText = "Type filter │ ↑↓ navigate │ Enter select │ Esc close"
		} else if d.enterAdvances {
			helpText = "^F branch search │ Tab/Enter next │ ^S create │ Esc cancel"
		} else {
			helpText = "^F branch search │ Tab next │ Enter create │ Esc cancel"
		}
	} else if cur == focusCommand {
		// The form calls this row "agent" (ASK-211 round 3). w/s/y are
		// left out on the first form (those options sit under More
		// options) and whenever the line would not fit on one row.
		selectedCmd := d.GetSelectedCommand()
		extras := []string{"w worktree", "s sandbox"}
		if selectedCmd == "gemini" || selectedCmd == "codex" || selectedCmd == "hermes" || selectedCmd == "kimi" {
			extras = append(extras, "y yolo")
		}
		if d.firstSession {
			extras = nil
		}
		for {
			items := append(append([]string{"←→ agent"}, extras...), rowHint, "Esc cancel")
			helpText = strings.Join(items, " │ ")
			if len(extras) == 0 || lipgloss.Width(helpText) <= max(1, dialogWidth-8) {
				break
			}
			extras = extras[:len(extras)-1]
		}
	} else if cur == focusModel {
		if d.modelSuggestionActive {
			helpText = "↑/↓ navigate │ Space/Enter select │ Esc back │ ^S create"
		} else if d.IsModelPickerOpen() {
			helpText = "Type an ID │ ↓/Space browse IDs │ " + rowHint + " │ Esc back"
		} else {
			helpText = "Type an ID │ ↓/Space browse IDs │ " + rowHint + " │ Esc cancel"
		}
	} else if cur == focusReasoningEffort {
		helpText = "←→/Space choose effort │ Tab next │ " + rowHint + " │ Esc cancel"
	} else if cur == focusWhere {
		helpText = "←→/Space choose where │ Tab next │ " + rowHint + " │ Esc cancel"
	} else if cur == focusConductor {
		helpText = "↑↓ select parent │ Tab next │ " + rowHint + " │ Esc cancel"
	} else if cur == focusHooks {
		helpText = "Space tick │ Tab next │ " + rowHint + " │ Esc cancel"
	} else if cur == focusMore {
		helpText = "Space open/close │ Tab next │ " + rowHint + " │ Esc cancel"
	} else if cur == focusWorktree || cur == focusSandbox {
		helpText = "Space toggle │ ↑↓ navigate │ " + rowHint + " │ Esc cancel"
	} else if cur == focusInherited {
		helpText = "Space expand/collapse │ ↑↓ navigate │ " + rowHint + " │ Esc cancel"
	} else if cur == focusRemoteMCPs {
		helpText = "←→ choose MCP │ Space attach/detach │ ↑↓ navigate │ " + rowHint + " │ Esc cancel"
	} else if cur == focusOptions && d.toolOptions != nil {
		helpText = "Space/y toggle │ Tab/↑↓ navigate │ " + rowHint + " │ Esc cancel"
	} else if cur == focusCreate {
		helpText = "Enter create │ Shift+Tab back │ ↑↓ navigate │ Esc cancel"
	}
	content.WriteString(helpStyle.Render(helpText))

	// Border plus Padding(padY, 4) consume 2+2*padY terminal rows. At constrained
	// heights, viewport only the form body; wide/tall dialogs remain byte-for-
	// byte on the original rendering path.
	innerWidth := max(1, dialogWidth-8)
	maxContentHeight := d.height - 2 - 2*padY
	fullContent := content.String()
	viewported := viewportDialogContent(fullContent, innerWidth, maxContentHeight, focusLogicalLine)

	// Dropdown anchors are based on visual lines. Recompute them after the
	// viewport has wrapped/scrolled so a picker follows its focused input.
	if viewported != fullContent {
		for i, line := range strings.Split(viewported, "\n") {
			plain := stripAnsi(line)
			if strings.Contains(plain, "▶ Model ID:") {
				d.modelLineOffset = i + 3 // title margin + label + input
			}
			if strings.Contains(plain, "▶ Path:") {
				d.suggestionsLineOffset = i + 2 // title margin + the one-line label/input row
			}
		}
	}

	// Wrap in dialog box. Keep the surface fill uniform: every inline
	// segment and textinput part resets SGR state, which would otherwise let
	// the terminal background show through the box (#2449; dark theme too
	// since ASK-211 round 2, where it left strips through the first form).
	viewported = fillSurfaceAfterResets(trimPaddingOverflow(viewported, innerWidth), surfaceBackgroundSGR())
	dialog := dialogStyle.Render(viewported)

	// Center the dialog
	placed := lipgloss.Place(
		d.width,
		d.height,
		lipgloss.Center,
		lipgloss.Center,
		dialog,
	)

	// Overlay path suggestions dropdown if visible.
	// Rendered as a floating bordered menu over the placed dialog so it
	// doesn't shift the layout when it appears/disappears.
	if suggestionsOverlay := d.renderSuggestionsDropdown(); suggestionsOverlay != "" {
		// Anchor the floating menu to the dialog's top-left, then add the line
		// offset down to the path input.
		topRow, leftCol := dialogOrigin(d.width, d.height, lipgloss.Width(dialog), lipgloss.Height(dialog))

		// suggestionsLineOffset is the content line where the dropdown should appear.
		// Add border (1) + top padding (2) to get the actual row within the dialog box.
		overlayRow := topRow + 1 + padY + d.suggestionsLineOffset
		// Align with the path input: border (1) + padding (4) + the inline
		// "Path:" label column (ASK-211).
		overlayCol := leftCol + 1 + 4 + newDialogInlineIndent
		// The hooks line right under Path is the consent Enter gives: open
		// the menu above the Path row instead of over it (ASK-211 round 2).
		if d.showHooksLine() && !d.multiRepoEnabled {
			overlayRow = max(0, overlayRow-1-lipgloss.Height(suggestionsOverlay))
		}

		placed = overlayDropdown(placed, suggestionsOverlay, overlayRow, overlayCol)
	}

	if modelOverlay := d.renderModelSuggestionsDropdown(); modelOverlay != "" {
		topRow, leftCol := dialogOrigin(d.width, d.height, lipgloss.Width(dialog), lipgloss.Height(dialog))

		overlayRow := topRow + 1 + padY + d.modelLineOffset
		overlayCol := leftCol + 1 + 4

		placed = overlayDropdown(placed, modelOverlay, overlayRow, overlayCol)
	}

	return placed
}

// trimPaddingOverflow cuts the trailing blank cells of a line wider than
// width. A text input's padding can run a cell past the box; lipgloss used
// to drop those spaces when it wrapped, but once the surface fill puts SGR
// codes between them the wrap breaks the line inside the typed text instead
// (a model ID "qwen3-custom-" + "zzz" on the next row).
func trimPaddingOverflow(s string, width int) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		w := ansi.StringWidth(l)
		if w <= width {
			continue
		}
		if strings.TrimSpace(ansi.Strip(ansi.Cut(l, width, w))) == "" {
			lines[i] = ansi.Truncate(l, width, "")
		}
	}
	return strings.Join(lines, "\n")
}

// renderFieldBar draws a one-line text input on a field background of one
// width, so Name and Path are two equal bars (Sharjeel's prototype) instead
// of a bar that ends where the text or the placeholder ends (ASK-211 round 2).
// inputWidth is the textinput's Width; the bar is the prompt, that width and
// the cursor cell.
func renderFieldBar(view string, inputWidth int) string {
	bg := dropdownMenuBg()
	sgr := ""
	if c := lipgloss.ColorProfile().Color(string(bg)); c != nil {
		if seq := c.Sequence(true); seq != "" {
			sgr = "\x1b[" + seq + "m"
		}
	}
	width := max(lipgloss.Width(view), lipgloss.Width("> ")+inputWidth+1)
	return lipgloss.NewStyle().Background(bg).Width(width).Render(fillSurfaceAfterResets(view, sgr))
}

// sgrResetRE matches an SGR sequence that resets every attribute, the form
// lipgloss and the bubbles textinput end each styled segment with, or only
// the background (49, the end of an inner Background style).
var sgrResetRE = regexp.MustCompile(`\x1b\[(0*|49)m`)

// surfaceBackgroundSGR returns the SGR sequence that sets ColorSurface as the
// background in the active colour profile, or "" when colours are disabled.
func surfaceBackgroundSGR() string {
	c := lipgloss.ColorProfile().Color(string(ColorSurface))
	if c == nil {
		return ""
	}
	seq := c.Sequence(true)
	if seq == "" {
		return ""
	}
	return "\x1b[" + seq + "m"
}

// fillSurfaceAfterResets re-establishes the surface background after every
// SGR reset in s. lipgloss v1 applies a box's Background only up to the first
// reset emitted by inner content, so without this each styled label, pill,
// placeholder or cursor punches a hole through to the terminal background
// for the rest of its line (#2449).
func fillSurfaceAfterResets(s, surface string) string {
	if surface == "" {
		return s
	}
	return sgrResetRE.ReplaceAllStringFunc(s, func(reset string) string {
		return reset + surface
	})
}

// renderSurfaceBox renders content in a box style whose Background is
// ColorSurface, with the surface fill re-established after every inner
// reset, so names, details and footers sit on the box colour instead of
// punching through to the terminal background (ASK-211 review).
func renderSurfaceBox(style lipgloss.Style, content string) string {
	return style.Render(fillSurfaceAfterResets(content, surfaceBackgroundSGR()))
}

// renderSuggestionsDropdown renders the path suggestions as a standalone block
// for overlay positioning. Returns empty string if no suggestions to show.
// dropdownMenuBg returns a slightly elevated background color for floating
// menus and input fields: one step off Surface toward Text (see colorDropdownBg).
func dropdownMenuBg() lipgloss.Color {
	return colorDropdownBg
}

func (d *NewDialog) renderSuggestionsDropdown() string {
	cur := d.currentTarget()

	// The dropdown shows whenever the path field is focused — even with no
	// real suggestions, the synthetic "✎ Type custom path…" entry is always
	// available at the top. Hidden after explicit dismiss (e.g. Enter).
	showSingle := !d.multiRepoEnabled && cur == focusPath
	showMulti := d.multiRepoEnabled && cur == focusMultiRepo && d.multiRepoEditing

	if (!showSingle && !showMulti) || d.suggestionsHidden {
		return ""
	}

	// While Tab-completion is cycling through multiple filesystem matches,
	// show those matches instead of the recent-path suggestions so the user
	// can see what Tab is cycling through (terminal-style menu completion).
	if len(d.pathCycler.Matches()) > 1 {
		return d.renderCompletionDropdown()
	}

	menuBg := dropdownMenuBg()
	suggestionStyle := lipgloss.NewStyle().Foreground(ColorComment).Background(menuBg)
	customStyle := lipgloss.NewStyle().Foreground(ColorPurple).Italic(true).Background(menuBg)
	customSelectedStyle := lipgloss.NewStyle().Foreground(ColorCyan).Bold(true).Italic(true).Background(menuBg)
	selectedStyle := lipgloss.NewStyle().Foreground(ColorCyan).Bold(true).Background(menuBg)

	var b strings.Builder

	// Synthetic "Type custom path" entry — always pinned at the top.
	{
		label := "✎ Type custom path…"
		prefix := "  "
		style := customStyle
		if d.pathSuggestionCursor == 0 {
			prefix = "▶ "
			style = customSelectedStyle
		}
		b.WriteString(style.Render(prefix + label))
	}

	// Real suggestions below, with paginated scrolling around the selected one.
	maxShow := 5
	if d.height > 0 && d.height <= 30 {
		maxShow = 3
	}
	total := len(d.pathSuggestions)
	if total > 0 {
		// Cursor 1..N maps to suggestions 0..N-1; -1 means "Type custom" is selected.
		suggCursor := d.pathSuggestionCursor - 1
		startIdx := 0
		endIdx := total
		if total > maxShow {
			anchor := suggCursor
			if anchor < 0 {
				anchor = 0
			}
			startIdx = anchor - maxShow/2
			if startIdx < 0 {
				startIdx = 0
			}
			endIdx = startIdx + maxShow
			if endIdx > total {
				endIdx = total
				startIdx = endIdx - maxShow
			}
		}

		b.WriteString("\n")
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
			if i+1 == d.pathSuggestionCursor {
				style = selectedStyle
				prefix = "▶ "
			}
			b.WriteString(style.Render(prefix + d.pathSuggestions[i]))
		}

		if endIdx < total {
			b.WriteString("\n")
			b.WriteString(suggestionStyle.Render(fmt.Sprintf("  ↓ %d more below", total-endIdx)))
		}
	}

	// Footer with keybinding hints — different text when actively browsing.
	var footerText string
	if d.suggestionsActive {
		footerText = " ↑/↓ navigate │ Space select │ Enter select & close "
	} else {
		footerText = " →/Space browse "
	}
	b.WriteString("\n")
	b.WriteString(lipgloss.NewStyle().Foreground(ColorBorder).Background(menuBg).Render(footerText))

	// Wrap in a bordered menu box — accent border when actively browsing.
	borderColor := ColorBorder
	if d.suggestionsActive {
		borderColor = ColorCyan
	}
	menuStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(borderColor).
		Background(menuBg).
		Padding(0, 1)

	return menuStyle.Render(b.String())
}

// sanitizeMatchForDisplay neutralizes control characters in a
// filesystem-derived name before it is rendered. Directory names may carry
// ESC/BEL/CR/LF and OSC sequences (repo checkouts, extracted archives), which
// would otherwise become live terminal escape sequences inside the dropdown —
// able to alter terminal state or forge menu contents. Each control rune is
// replaced with U+FFFD for display only; callers keep the raw name for
// selection so completion still targets the real directory.
func sanitizeMatchForDisplay(name string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return '�'
		}
		return r
	}, name)
}

// renderCompletionDropdown renders the active Tab-completion matches as a
// menu, highlighting the match currently applied to the path input.
func (d *NewDialog) renderCompletionDropdown() string {
	menuBg := dropdownMenuBg()
	matchStyle := lipgloss.NewStyle().Foreground(ColorComment).Background(menuBg)
	selectedStyle := lipgloss.NewStyle().Foreground(ColorCyan).Bold(true).Background(menuBg)

	matches := d.pathCycler.Matches()
	cursor := d.pathCycler.Index()
	total := len(matches)

	// Paginated scrolling window around the selected match.
	maxShow := 5
	startIdx := 0
	endIdx := total
	if total > maxShow {
		anchor := cursor
		if anchor < 0 {
			anchor = 0
		}
		startIdx = anchor - maxShow/2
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
		b.WriteString(matchStyle.Render(fmt.Sprintf("  ↑ %d more above", startIdx)))
		b.WriteString("\n")
	}
	for i := startIdx; i < endIdx; i++ {
		if i > startIdx {
			b.WriteString("\n")
		}
		style := matchStyle
		prefix := "  "
		if i == cursor {
			style = selectedStyle
			prefix = "▶ "
		}
		b.WriteString(style.Render(prefix + sanitizeMatchForDisplay(matches[i])))
	}
	if endIdx < total {
		b.WriteString("\n")
		b.WriteString(matchStyle.Render(fmt.Sprintf("  ↓ %d more below", total-endIdx)))
	}

	b.WriteString("\n")
	footerText := fmt.Sprintf(" %d matches │ Tab cycle │ type to edit ", total)
	b.WriteString(lipgloss.NewStyle().Foreground(ColorBorder).Background(menuBg).Render(footerText))

	menuStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ColorCyan).
		Background(menuBg).
		Padding(0, 1)

	return menuStyle.Render(b.String())
}

func (d *NewDialog) renderModelSuggestionsDropdown() string {
	if d.currentTarget() != focusModel || d.modelSuggestionHidden || !d.selectedToolSupportsModel() {
		return ""
	}

	if d.modelSuggestions == nil {
		d.filterModelSuggestions()
	}

	menuBg := dropdownMenuBg()
	suggestionStyle := lipgloss.NewStyle().Foreground(ColorComment).Background(menuBg)
	customStyle := lipgloss.NewStyle().Foreground(ColorPurple).Italic(true).Background(menuBg)
	customSelectedStyle := lipgloss.NewStyle().Foreground(ColorCyan).Bold(true).Italic(true).Background(menuBg)
	selectedStyle := lipgloss.NewStyle().Foreground(ColorCyan).Bold(true).Background(menuBg)

	var b strings.Builder

	label := "✎ Type custom model ID…"
	prefix := "  "
	style := customStyle
	if d.modelSuggestionCursor == 0 {
		prefix = "▶ "
		style = customSelectedStyle
	}
	b.WriteString(style.Render(prefix + label))

	maxShow := 6
	if d.height > 0 && d.height <= 30 {
		// Leave room for both the dropdown footer and the dialog's pinned
		// create action; a six-row menu overwrote that action at 100x30.
		maxShow = 3
	}
	total := len(d.modelSuggestions)
	if total > 0 {
		suggCursor := d.modelSuggestionCursor - 1
		startIdx := 0
		endIdx := total
		if total > maxShow {
			anchor := suggCursor
			if anchor < 0 {
				anchor = 0
			}
			startIdx = anchor - maxShow/2
			if startIdx < 0 {
				startIdx = 0
			}
			endIdx = startIdx + maxShow
			if endIdx > total {
				endIdx = total
				startIdx = endIdx - maxShow
			}
		}

		b.WriteString("\n")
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
			if i+1 == d.modelSuggestionCursor {
				style = selectedStyle
				prefix = "▶ "
			}
			b.WriteString(style.Render(prefix + modelDisplayName(d.GetSelectedCommand(), d.modelSuggestions[i])))
		}

		if endIdx < total {
			b.WriteString("\n")
			b.WriteString(suggestionStyle.Render(fmt.Sprintf("  ↓ %d more below", total-endIdx)))
		}
	}

	footerText := " ↑/↓ navigate │ Space select │ Esc back "
	if d.modelSuggestionActive {
		footerText = " ↑/↓ navigate │ Space/Enter select │ Esc back "
	}
	b.WriteString("\n")
	b.WriteString(lipgloss.NewStyle().Foreground(ColorBorder).Background(menuBg).Render(footerText))

	borderColor := ColorBorder
	if d.modelSuggestionActive {
		borderColor = ColorCyan
	}
	menuStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(borderColor).
		Background(menuBg).
		Padding(0, 1)

	return menuStyle.Render(b.String())
}

// GetParentSessionID returns the selected conducting parent session ID, or "" for None.
func (d *NewDialog) GetParentSessionID() string {
	if d.conductorCursor == 0 || len(d.conductorSessions) == 0 {
		return ""
	}
	return d.conductorSessions[d.conductorCursor-1].ID
}

// GetParentProjectPath returns the selected conductor's project path, or "".
func (d *NewDialog) GetParentProjectPath() string {
	if d.conductorCursor == 0 || d.conductorCursor > len(d.conductorSessions) {
		return ""
	}
	return conductorParentPath(d.conductorSessions[d.conductorCursor-1])
}

// reapplyDefaultAccount re-runs the #2895 default after the Parent row
// moved, so a conductor with its own config_dir keeps the session on
// inherit and moving off it restores the default. A pick the user made on
// the Account row in this opening stays.
func (d *NewDialog) reapplyDefaultAccount() {
	if d.remoteTarget || d.claudeOptions.AccountTouched() {
		return
	}
	userConfig, err := session.LoadUserConfig()
	if err != nil || userConfig == nil {
		return
	}
	d.prefillAccount(userConfig, d.parentGroupPath)
}

func (d *NewDialog) prefillAccount(cfg *session.UserConfig, group string) {
	account, note := session.NewSessionAccountChoice(cfg, group, d.selectedConductor(), d.accountSessions)
	d.claudeOptions.SetAccount(account)
	d.claudeOptions.autoNote = note
}

// selectedConductor returns the selected conductor parent, or nil.
func (d *NewDialog) selectedConductor() *session.Instance {
	if d.conductorCursor <= 0 || d.conductorCursor > len(d.conductorSessions) {
		return nil
	}
	return d.conductorSessions[d.conductorCursor-1]
}

// toolKind uses only the owning host's compatibility catalog for remote tools.
func (d *NewDialog) toolKind(name string) string {
	if !d.remoteTarget {
		if session.IsClaudeCompatible(name) {
			return "claude"
		}
		if session.IsCodexCompatible(name) {
			return "codex"
		}
		return name
	}
	if d.remoteCatalog != nil {
		for _, tool := range d.remoteCatalog.Tools {
			if tool.Name == name {
				return tool.Kind
			}
		}
	}
	return ""
}

// walk defect #6: a legacy catalog (no capability catalog at all, #2275's
// fallback) used to collapse the Command picker to shell-only ({Name: ""}),
// hiding claude/codex/pi/etc even though the remote's bare -c/--cmd flag
// happily runs any of them (agent-deck just execs the tool). Degrade
// gracefully instead: offer the same built-in tool list the local dialog
// does. Their *kind* is still unverified (Legacy's Tools stays
// [{Name: ""}], so toolKind() returns "" for all of them), which is what
// correctly keeps the catalog-dependent rows — model ids, account slots,
// MCPs, worktree/sandbox availability — hidden.
const legacyRemoteCreationNotice = "Remote runs an older agent-deck; options are not verified on the remote (model, account, MCP and worktree options hidden)."

func (d *NewDialog) SetRemoteCreationCatalog(catalog *session.RemoteCreationCatalog) {
	d.remoteCatalog = catalog
	d.claudeOptions.SetFromOptions(&session.ClaudeOptions{SessionMode: "new", SkipPermissions: catalog.Defaults["skip_permissions"], AutoMode: catalog.Defaults["auto_mode"], UseChrome: catalog.Defaults["chrome"], UseTeammateMode: catalog.Defaults["teammate_mode"]})
	d.codexOptions.SetDefaults(catalog.Defaults["codex_yolo"])
	d.geminiOptions.SetDefaults(catalog.Defaults["gemini_yolo"])
	d.hermesOptions.SetDefaults(catalog.Defaults["hermes_yolo"])
	d.kimiOptions.SetDefaults(catalog.KimiPermissionMode)
	d.presetCommands = nil
	if catalog.Legacy {
		d.presetCommands = buildPresetCommands()
	} else {
		for _, tool := range catalog.Tools {
			d.presetCommands = append(d.presetCommands, tool.Name)
		}
	}
	d.presetLabels = toolPillLabels(d.presetCommands)
	d.commandCursor = 0
	d.SetDefaultTool(catalog.DefaultTool)
	// The model field is deliberately left as PrepareForRemoteTarget cleared
	// it. Unlike preselectDefaultModel, which prefills only from the *local
	// user's own* configured default_model, the catalog's tool.DefaultModel
	// is the remote host's config — never a choice this user made here — so
	// seeding from it silently pinned a concrete model (e.g. "fable") before
	// any tool was even chosen. Leaving it empty shows the same "tool
	// default (↓ to browse)" placeholder the local dialog shows.
	d.SetRemoteAccounts(catalog.Accounts)
	d.SetRemoteMCPs(catalog.MCPs)
	d.conductorSessions = nil
	d.conductorLabels = nil
	for _, parent := range catalog.Conductors {
		d.conductorSessions = append(d.conductorSessions, &session.Instance{ID: parent.ID, Title: parent.Title})
		d.conductorLabels = append(d.conductorLabels, conductorLabel{name: parent.Title})
	}
	d.validationErr = ""
	d.updateToolOptions()
}

func (d *NewDialog) customCommandSelected() bool {
	// Both local presets and the remote producer represent shell with an empty name.
	// An absent catalog also reads as an empty command, so require a valid entry.
	return d.commandCursor >= 0 && d.commandCursor < len(d.presetCommands) && d.presetCommands[d.commandCursor] == ""
}

// SetRemoteName labels the owning host of a remote creation dialog.
func (d *NewDialog) SetRemoteName(name string) { d.remoteName = name }

// restylePlaceholders re-applies the palette's placeholder colour to the
// inputs this NewDialog keeps, after a live theme switch.
func (d *NewDialog) restylePlaceholders() {
	if d == nil {
		return
	}
	restyleTextInput(&d.nameInput)
	restyleTextInput(&d.pathInput)
	restyleTextInput(&d.commandInput)
	restyleTextInput(&d.modelInput)
	restyleTextInput(&d.branchInput)
	d.claudeOptions.restylePlaceholders()
	d.ompOptions.restylePlaceholders()
}
