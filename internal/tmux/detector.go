package tmux

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// =============================================================================
// Prompt Detector - Detects tool-specific prompts (from Claude Squad source)
// =============================================================================

// PromptDetector checks for tool-specific prompts in terminal content
// Based on Claude Squad's exact implementation:
// https://github.com/smtg-ai/claude-squad/blob/main/session/tmux/tmux.go
type PromptDetector struct {
	tool string
}

// NewPromptDetector creates a detector for the specified tool
func NewPromptDetector(tool string) *PromptDetector {
	return &PromptDetector{tool: strings.ToLower(tool)}
}

// HasPrompt checks if the terminal content contains a prompt waiting for input
// These patterns are derived from Claude Squad + additional research for edge cases
func (d *PromptDetector) HasPrompt(content string) bool {
	switch d.tool {
	case "claude":
		return d.hasClaudePrompt(content)

	case "opencode":
		// OpenCode TUI - the UI is always visible (input box, mode tabs, logo),
		// so we MUST check busy indicators first. If opencode is actively working,
		// return false to let the busy detector handle status correctly.
		//
		// Busy indicators (from opencode source: internal/tui/components/chat/list.go):
		//   - Help bar shows "esc" when busy (to cancel), vs "enter" when idle (to send)
		//   - Pulse spinner: █ ▓ ▒ ░ (spinner.Pulse, 125ms cycle)
		//   - Task strings: "Thinking...", "Generating...", "Building tool call...",
		//     "Waiting for tool response...", "Loading..."
		if d.hasOpencodeBusyIndicator(content) {
			return false
		}
		// Idle: check for opencode-specific prompt patterns
		// "press enter to send" only appears when idle (help bar text)
		// "Ask anything" is the input placeholder
		return strings.Contains(content, "press enter to send") ||
			strings.Contains(content, "Ask anything") ||
			strings.Contains(content, "open code") ||
			strings.Contains(content, "enter submit") ||
			strings.Contains(content, "esc dismiss") ||
			d.hasLineEndingWith(content, ">")

	case "gemini":
		return d.hasGeminiPrompt(content)

	case "antigravity":
		content = StripANSI(content)
		return antigravityPrompt.MatchString(content) &&
			!antigravityBusy.MatchString(content) &&
			!antigravityQueued.MatchString(content) &&
			!antigravityMenuAfterFooter(content)

	case "codex":
		// Codex/OpenAI CLI patterns.
		// Busy indicators take priority over prompt markers, but only when the
		// phrase has the shape of Codex's live status UI. Assistant prose and
		// quoted examples remain in the pane above the current composer.
		if codexLiveStatusLine(content) ||
			hasCodexInterruptBusyProvenance(content, codexInterruptPhrases...) {
			return false
		}
		// Direct prompt strings
		if strings.Contains(content, "codex>") ||
			strings.Contains(content, "Continue?") ||
			strings.Contains(content, "How can I help") {
			return true
		}
		// Codex uses › (U+203A) as its prompt marker, similar to Claude's ❯.
		// The prompt appears as "› suggestion text" near the bottom of the pane
		// with a status bar (model · path · branch · usage) below it.
		return d.hasCodexPromptMarker(content)

	case "cursor":
		return d.hasCursorPrompt(content)

	case "deepseek":
		return d.hasDeepSeekPrompt(content)

	case "omp":
		return d.hasOMPPrompt(content)

	case "devin":
		return d.hasDevinPrompt(content)

	default:
		// Generic shell - check for common prompts
		return d.hasShellPrompt(content)
	}
}

// Antigravity places its status footer below the ruled composer. Require the
// footer at the end of the pane: inline mode can leave old frames in view.
// A bare '>' also appears in transcripts and onboarding menus.
const (
	antigravityComposerTop  = `(?m)^[ \t]*─{5,}[ \t]*\n`
	antigravityComposerBody = `[ \t]*>[^\n]*(?:\n[ \t]*(?:[^─ \t\n][^\n]*)?)*\n`
	// While timers, crons or background commands run, Antigravity lists them
	// between the composer and the footer, closed by a second rule:
	//   ● [16:57:58] 25m timer running
	//   ● [16:58:03] sleep 7; make running
	// Only the words of a timer or cron row are accepted, however the row
	// wraps, so nothing else drawn there can read as part of one. A command
	// can hold any words, so its row counts only on one line, stamp to end.
	antigravityTaskRow = `[ \t]*●\s+\[\d{2}:\d{2}:\d{2}\](?:\s+` +
		`(?:(?:\d+[dhms]\s*)+timer|cron\s+\([0-9A-Z*,/?#\s-]+\))\s+|[ \t]+[^\n]*[^ \t\n][ \t]+)running[ \t]*\n`
	// A sub-agent counts only while it generates. "Blocked" waits for an answer.
	antigravityAgentRow  = `[ \t]*●[ \t]+Agent\([^()\n]+\)(?:[ \t]+·[ \t]+[A-Za-z0-9 .()-]+)?[ \t]+Generating(?:[ \t]+·[ \t]+[0-9][0-9dhms ]*)?[ \t]*\n`
	antigravityTaskRows  = `(?:` + antigravityTaskRow + `|` + antigravityAgentRow + `)+[ \t]*─{5,}[ \t]*\n`
	antigravityTaskBlock = `(?:` + antigravityTaskRows + `)?`
	// Every footer pattern below shares this border, so ready, busy and queued
	// agree on where the footer starts.
	antigravityComposerBot = antigravityBottomRule + `\n` + antigravityTaskBlock
	// Usage indicators put a short numeric readout (ctx 6% or ctx 420k/1M)
	// before the final two dashes. Keep prose and box borders out of the rule.
	antigravityBottomRule    = `[ \t]*─{5,}(?: [A-Za-z]{1,16} [0-9][0-9A-Za-z%./:]{0,31} ──)?[ \t]*`
	antigravityComposerFrame = antigravityComposerTop + antigravityComposerBody + antigravityComposerBot + `[^\n]*`
	// A busy footer may have headings like "───── heading" below it.
	// A lone border below "esc to cancel" puts that text inside the
	// draft. A full empty composer can appear during a busy redraw.
	antigravityRedraw    = `\n` + antigravityComposerTop + `[ \t]*>[ \t]*\n` + antigravityBottomRule
	antigravityFooterEnd = `[^\n]*(?:` + antigravityRedraw +
		`|(?:\n[ \t]*(?:[^─ \t\n][^\n]*|─[^\n]*[^─ \t\n][ \t]*)?){0,3})(?:\n[ \t]*)*\z`
	// Same bounded tail, refusing any line starting with a horizontal rule so a
	// stale composer cannot match across a newer composer frame below it.
	antigravityNoRuleFooterEnd = `[^\n]*(?:\n[ \t]*(?:[^─ \t\n][^\n]*)?){0,3}(?:\n[ \t]*)*\z`
	antigravityReadyFooter     = antigravityComposerFrame + `\? for shortcuts\b` + antigravityNoRuleFooterEnd
	antigravityBusyFooter      = antigravityComposerFrame + `(?i:\besc to (?:cancel|interrupt)\b)` + antigravityFooterEnd
	// When a turn is running with follow-up input queued, Antigravity renders
	// "Press up to edit queued messages" in the composer placeholder or in the
	// footer below the composer, even while "? for shortcuts" stays visible in
	// the footer. Lines above the composer's top rule are transcript output and
	// are deliberately excluded so agent prose cannot spoof busy status.
	antigravityQueuedComposer = antigravityComposerTop +
		`[ \t]*>[ \t\x{00a0}]*(?i:Press up to edit queued messages)[ \t\x{00a0}]*(?:\n[ \t]*(?:[^─ \t\n][^\n]*)?)*\n` +
		antigravityComposerBot +
		`[^\n]*` + antigravityNoRuleFooterEnd
	antigravityQueuedFooter = antigravityComposerTop + antigravityComposerBody + antigravityComposerBot +
		`(?:[ \t]*[^─\n][^\n]*\n|[ \t]*\n){0,3}[^\n]*(?i:\bPress up to edit queued messages\b)` +
		antigravityNoRuleFooterEnd
	antigravityQueuedBusy = `(?:` + antigravityQueuedComposer + `|` + antigravityQueuedFooter + `)`
)

var (
	antigravityPrompt = regexp.MustCompile(antigravityReadyFooter)
	antigravityBusy   = regexp.MustCompile(antigravityBusyFooter)
	antigravityQueued = regexp.MustCompile(antigravityQueuedBusy)
	// antigravityTasks is a task block under a composer's bottom rule ($1).
	antigravityTasks      = regexp.MustCompile(`(?m)(^` + antigravityBottomRule + `\n)` + antigravityTaskRows)
	antigravityBottomLine = regexp.MustCompile(`^` + antigravityBottomRule + `$`)
	// antigravityMenuRow matches a sign-in, workspace-trust or first-run row.
	antigravityMenuRow = regexp.MustCompile(`(?i)(?:Trust this folder\?|Do you trust the contents of this project\?|Select login method:|\d+\. Google OAuth\b|(?:Choose|Select) (?:your |a )?(?:colou?r scheme|rendering mode)|Rendering mode\b)`)
)

// IsAntigravityBottomRule recognizes the lower composer border with or without a usage indicator.
func IsAntigravityBottomRule(line string) bool {
	return antigravityBottomLine.MatchString(line)
}

// antigravityFrameTail starts at the fifth rule from the bottom, or at the
// highest one when there are fewer: a full frame (two composer rules and one
// drawer rule) plus the two rules of a partial redraw, whatever the drawer's
// height. A pane without a rule has no frame.
func antigravityFrameTail(content string) string {
	start := len(content)
	for scan, rules := len(content), 0; rules < 5; {
		at := strings.LastIndex(content[:scan], "─────")
		if at < 0 {
			break
		}
		scan = strings.LastIndexByte(content[:at], '\n') + 1
		line, _, _ := strings.Cut(content[scan:], "\n")
		// A command, box or draft can contain a run of rule characters.
		if IsAntigravityBottomRule(line) {
			start = scan
			rules++
		}
	}
	return content[start:]
}

// antigravityMenuAfterFooter rejects a matched ready footer when a menu row
// follows it. Inline redraw can leave an old composer and its footer visible
// above a sign-in, workspace-trust or first-run menu, and those rows fit in
// the footer tail; typing into them (Enter selects the highlighted row) can
// grant workspace trust.
func antigravityMenuAfterFooter(content string) bool {
	// The last footer is the live one; an earlier mention may be a quoted
	// transcript line above a stale composer.
	idx := strings.LastIndex(content, "? for shortcuts")
	if idx < 0 {
		return false
	}
	rest := content[idx:]
	if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
		rest = rest[nl+1:]
	} else {
		return false
	}
	seen := 0
	for _, line := range strings.Split(rest, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if antigravityMenuRow.MatchString(line) || agySelection.MatchString(strings.TrimSpace(line)) {
			return true
		}
		if seen++; seen >= 3 {
			// The ready footer allows a toast or status rows, not a menu.
			return false
		}
	}
	return false
}

// WithoutAntigravityTasks returns content (ANSI stripped) without the task
// rows above the footer and the rule that closes them: the pane as Antigravity
// draws it when nothing is scheduled. The input gate reads the bottom two
// rules as the composer, and with task rows those enclose the rows instead.
func WithoutAntigravityTasks(content string) string {
	return antigravityTasks.ReplaceAllString(content, "$1")
}

// AntigravityMenuOpen reports a sign-in, workspace-trust or first-run menu
// at the bottom of an Antigravity pane: a menu row after the live footer, or
// one in the last rows with no composer frame drawn below it. The send
// path's input boundary asks it just before the paste and the Enter.
func AntigravityMenuOpen(content string) bool {
	possible, _ := antigravityMenuState(StripANSI(content))
	return possible
}

// A partial redraw is enough to block a send. Only a complete menu can
// tell the user that Antigravity is waiting for a choice.
func antigravityMenuState(content string) (possible, complete bool) {
	possible = antigravityMenuCue(content)
	return possible, possible && antigravityMenuChoices(content)
}

func antigravityMenuCue(content string) bool {
	if antigravityMenuAfterFooter(content) {
		return true
	}
	if antigravityPrompt.MatchString(content) || antigravityBusy.MatchString(content) || antigravityQueued.MatchString(content) {
		return false
	}
	lines := strings.Split(strings.TrimRight(content, "\n"), "\n")
	seen := 0
	for i := len(lines) - 1; i >= 0 && seen < 6; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		seen++
		if antigravityMenuRow.MatchString(lines[i]) {
			return true
		}
	}
	return false
}

// AntigravityComposerAtBottom reports Antigravity's ruled composer with its
// footer as the bottom of the pane (idle, busy or with queued input), and no
// sign-in, workspace-trust or first-run menu. The send path's input gate
// asks it before every key batch.
func AntigravityComposerAtBottom(content string) bool {
	content = StripANSI(content)
	if !antigravityPrompt.MatchString(content) && !antigravityBusy.MatchString(content) && !antigravityQueued.MatchString(content) {
		return false
	}
	return !antigravityMenuAfterFooter(content)
}

func (d *PromptDetector) hasOMPPrompt(content string) bool {
	if strings.Contains(content, "⟨esc⟩") {
		return false
	}
	if ompApprovalPrompt.MatchString(content) {
		return true
	}
	return d.hasShellPrompt(content)
}

// ompApprovalPattern is OMP's approval question: its frame right on the status
// row over the input box, or the older form without a frame. The same frame
// further up is a part of the conversation.
const ompApprovalPattern = `(?m)^\s*Allow tool:\s|^\s*╭─+ Allow tool:.*\n(?:\s*[│├].*\n)+\s*╰─+╯\s*\n.*▶─`

var ompApprovalPrompt = regexp.MustCompile(ompApprovalPattern)

// hasDevinPrompt detects a Devin CLI pane that is waiting for input.
//
// Without this arm devin fell through to hasShellPrompt, which looks for
// "$ ", "# " and "% " — shell prompt glyphs a devin pane never prints (the
// same failure deepseek had before its own arm). Busy is checked first so a
// live status line ("… (esc twice to interrupt)") is never read as waiting
// while an idle footer hint is still on screen. The waiting strings mirror
// the devin preset's PromptPatterns (patterns.go) so the two cannot drift:
// the idle composer hints, "blocked:kind=" (question/permission/auth), and
// the needs-input banners. Anything unexplained falls through to the generic
// shell heuristic rather than answering a hard "not ready".
func (d *PromptDetector) hasDevinPrompt(content string) bool {
	// Busy only from the live status line or busy composer near the bottom
	// (devinLiveBusyRe), never from a status word in the transcript.
	if devinLiveBusyRe.MatchString(strings.Join(lastNLines(content, 25), "\n")) {
		return false
	}
	lower := strings.ToLower(content)
	for _, marker := range devinWaitingCues {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return d.hasShellPrompt(content)
}

// devinWaitingCues mirror the devin preset's PromptPatterns in patterns.go;
// its BusyPatterns are devinLiveBusyRe. Keep them in sync.
var devinWaitingCues = []string{
	"ask devin to build features, fix bugs, or work on your code",
	"type @ to mention files",
	"use /help to see all available slash commands",
	"use shift+tab to cycle permission modes",
	"send a message first so the agent can start",
	"devin is awaiting instructions",
	"devin finished",
	"devin needs authentication",
	"devin went to sleep",
	"devin crashed. send a message to attempt recovery",
	"devin encountered an error",
	"blocked:kind=",
	"↵ confirm · esc cancel",
}

// hasDeepSeekPrompt detects a DeepSeek Harness pane that is waiting.
//
// Without this arm deepseek fell through to hasShellPrompt, which looks for
// "$ ", "# " and "% " — shell prompt glyphs a dsh pane never prints, so the
// detector and the deepseek pattern preset disagreed about the same pane
// (PR #1942 adversarial review).
//
// "Waiting" for the shipped profiles means the web server has announced itself
// and is serving nothing: `dsh web: http://127.0.0.1:3080`. Busy is checked
// first so a working turn on an installed interactive profile is never read as
// idle. The headless profile has no waiting state at all — it answers and exits.
//
// This arm strictly ADDS to the previous behaviour rather than replacing it. An
// INSTALLED interactive profile brings a prompt glyph agent-deck cannot know in
// advance, so anything the web banner does not explain falls through to the same
// generic heuristic deepseek used before this arm existed. Answering a hard
// "not ready" for those panes would deny the startup-window fast path forever
// and make readiness strictly worse than having no arm at all.
func (d *PromptDetector) hasDeepSeekPrompt(content string) bool {
	lower := strings.ToLower(content)
	if strings.Contains(lower, "esc to interrupt") ||
		strings.Contains(lower, "ctrl+c to interrupt") {
		return false
	}
	if deepSeekWebReadyLine.MatchString(content) {
		return true
	}
	return d.hasShellPrompt(content)
}

// deepSeekWebReadyLine matches the single line `dsh web` prints once it is
// serving. Mirrors the prompt pattern in the deepseek preset (patterns.go) so
// the two cannot drift.
var deepSeekWebReadyLine = regexp.MustCompile(`(?mi)^dsh web:\s+https?://`)

// isHorizontalRuleLine reports whether line is one of the box rules Claude
// draws above and below its input box (optionally carrying the session title
// at the right edge: "──────── account ─").
func isHorizontalRuleLine(line string) bool {
	return strings.HasPrefix(strings.TrimSpace(StripANSI(line)), "─────")
}

// hasClaudePrompt detects if Claude Code is waiting for input
// Handles BOTH normal mode AND --dangerously-skip-permissions mode
//
// Claude Code UI States (from research):
// - BUSY: Shows "ctrl+c to interrupt" (2024+) or "esc to interrupt" (older) with spinner
// - WAITING (normal mode): Shows permission dialogs with Yes/No options
// - WAITING (--dangerously-skip-permissions): Shows just ">" prompt
// - THINKING: Extended reasoning mode with "think"/"think harder" keywords
// - AUTO-ACCEPT: Toggled via Shift+Tab, auto-applies edits
//
// References:
// - Claude Squad: github.com/smtg-ai/claude-squad
// - CCManager state detection
// - cli-spinners: github.com/sindresorhus/cli-spinners (dots spinner)
func (d *PromptDetector) hasClaudePrompt(content string) bool {
	if hasClaudeLiveSpinner(content) {
		return false
	}
	// Get last 15 lines for analysis (increased from 10 for better context)
	lastLines := recentTailLines(content, 15)
	recentContent := strings.Join(lastLines, "\n")
	recentLower := strings.ToLower(recentContent)
	// Preserve wrapped draft rows for prompt detection. Only busy evidence
	// should ignore rows that look like stale ASCII spinners.
	busyLines, filtered := claudeFallbackLines(lastLines)
	busyLower := recentLower
	if filtered {
		busyLower = strings.ToLower(strings.Join(busyLines, "\n"))
	}

	// ═══════════════════════════════════════════════════════════════════════
	// BUSY indicators (if these are present, Claude is NOT waiting)
	// Priority: Check busy state FIRST - if busy, definitely not waiting
	// ═══════════════════════════════════════════════════════════════════════
	busyIndicators := []string{
		"ctrl+c to interrupt", // PRIMARY - current Claude Code (2024+)
		"esc to interrupt",    // FALLBACK - older versions
	}
	for _, indicator := range busyIndicators {
		if strings.Contains(busyLower, indicator) {
			return false // Claude is BUSY, not waiting
		}
	}

	// Check for spinner characters in last 3 lines (indicates active processing)
	// Includes braille spinner chars (cli-spinners "dots") AND asterisk spinners (Claude 2.1.25+)
	spinnerChars := []string{
		"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏",
		"✳", "✽", "✶", "✢", // Claude 2.1.25+ asterisk spinner chars
	}
	// Check last 10 lines (spinner can be further up due to tip lines, borders, status bar)
	last10Lines := busyLines
	if len(last10Lines) > 10 {
		last10Lines = last10Lines[len(last10Lines)-10:]
	}
	for _, line := range last10Lines {
		// Skip lines starting with box-drawing characters (UI borders)
		trimmedLine := strings.TrimSpace(line)
		if len(trimmedLine) > 0 {
			r := []rune(trimmedLine)[0]
			if r == '│' || r == '├' || r == '└' || r == '─' || r == '┌' || r == '┐' || r == '┘' || r == '┤' || r == '┬' || r == '┴' || r == '┼' || r == '╭' || r == '╰' || r == '╮' || r == '╯' {
				continue
			}
		}
		for _, spinner := range spinnerChars {
			if strings.Contains(line, spinner) {
				// Spinner present in recent output = actively working
				return false
			}
		}
	}

	// Check for timing indicators that show Claude is processing
	// Claude 2.1.25+ uses whimsical words (90+ words like "Hullaballooing", "Clauding", etc.)
	// with unicode ellipsis: "✢ Hullaballooing… (53s · ↓ 749 tokens)"
	// The ellipsis and "tokens" must share a LINE: the idle footer carries both
	// on separate lines ("… +24 lines (ctrl+o to expand)" + "new task? /clear
	// to save 380k tokens"), which is not work (status-light audit, defect F).
	if hasSameLineTimingCue(busyLower) {
		return false // Actively processing (any whimsical word with timing info)
	}
	// Legacy patterns (pre-2.1.25)
	if strings.Contains(busyLower, "thinking") && strings.Contains(busyLower, "tokens") {
		return false // Actively thinking
	}
	if strings.Contains(busyLower, "connecting") && strings.Contains(busyLower, "tokens") {
		return false // Connecting state
	}

	// ═══════════════════════════════════════════════════════════════════════
	// WAITING indicators - Permission prompts (normal mode)
	// ═══════════════════════════════════════════════════════════════════════
	permissionPrompts := []string{
		// From Claude Squad (most reliable indicator)
		"No, and tell Claude what to do differently",
		// Permission dialog options
		"Yes, allow once",
		"Yes, allow always",
		"Allow once",
		"Allow always",
		// Box-drawing permission dialogs
		"│ Do you want",
		"│ Would you like",
		"│ Allow",
		// Selection indicators
		"❯ Yes",
		"❯ No",
		"❯ Allow",
		// Trust prompt on startup
		"Do you trust the files in this folder?",
		// MCP permission prompts
		"Allow this MCP server",
		// Tool permission prompts
		"Run this command?",
		"Do you want to proceed?",
		"Execute this?",
		"Action Required",
		"Waiting for user confirmation",
		"Allow execution of",
		// Numbered menu footer (present in all Claude Code permission dialogs)
		"Esc to cancel",
		// AskUserQuestion / interactive question UI
		// Claude Code renders selection options with these indicators
		"Use arrow keys to navigate",
		"Press Enter to select",
		// End-of-session feedback survey ("1: Bad 2: Fine 3: Good 0: Dismiss"):
		// an open picker awaiting a choice (status-light audit, defect D).
		"How is Claude doing this session?",
	}
	for _, prompt := range permissionPrompts {
		if strings.Contains(content, prompt) {
			return true
		}
	}

	// ═══════════════════════════════════════════════════════════════════════
	// WAITING indicators - Input prompt (--dangerously-skip-permissions mode)
	// In this mode, Claude just shows ">" when waiting for next input
	// This is the PRIMARY detection method for skip-permissions mode
	// ═══════════════════════════════════════════════════════════════════════

	// Check if last non-empty line is the input prompt
	if len(lastLines) > 0 {
		lastLine := strings.TrimSpace(lastLines[len(lastLines)-1])

		// Strip ANSI codes from last line for accurate matching
		cleanLastLine := StripANSI(lastLine)
		cleanLastLine = strings.TrimSpace(cleanLastLine)

		// Claude Code shows just ">" or "❯" when waiting for input
		// Note: Claude Code uses "❯" (Unicode U+276F), not ASCII ">"
		// This is the standard prompt in --dangerously-skip-permissions mode
		if cleanLastLine == ">" || cleanLastLine == "❯" {
			return true
		}

		// Also check for "> " or "❯ " (with trailing space/cursor position)
		if cleanLastLine == "> " || cleanLastLine == "❯ " {
			return true
		}

		// Check for prompt with partial user input (user started typing)
		// Pattern: "> some text" or "❯ some text" where user is typing
		if (strings.HasPrefix(cleanLastLine, "> ") || strings.HasPrefix(cleanLastLine, "❯ ")) && !strings.Contains(cleanLastLine, "esc") {
			// Make sure it's not a quote or output line
			// Real prompts are short (user input in progress)
			if len(cleanLastLine) < 100 {
				return true
			}
		}
	}

	// ═══════════════════════════════════════════════════════════════════════
	// WAITING indicators - Prompt in recent lines (not just last line)
	// Claude Code's UI has status bar AFTER the prompt, so check last 8 lines:
	// the footer under the input box runs up to seven lines (rule, status
	// line, mode line, update notice, compaction hint, /rc), as captured on
	// live sessions in the status-light audit.
	// ═══════════════════════════════════════════════════════════════════════
	// A typed draft may wrap across several two-space-indented rows before
	// the lower box rule. Keep that whole box in view while still requiring
	// its closing rule near the live footer.
	if hasClaudeDraftBox(lastLines) {
		return true
	}
	checkLines := lastLines
	if len(checkLines) > 8 {
		checkLines = checkLines[len(checkLines)-8:]
	}
	for _, line := range checkLines {
		cleanLine := strings.TrimSpace(StripANSI(line))
		// Normalize non-breaking spaces (U+00A0) to regular spaces
		// Claude Code uses NBSP after the prompt character
		cleanLine = strings.ReplaceAll(cleanLine, "\u00A0", " ")
		// Check for standalone prompt character (user hasn't typed yet)
		if cleanLine == ">" || cleanLine == "❯" || cleanLine == "> " || cleanLine == "❯ " {
			return true
		}
		// Check for prompt with suggestion (Claude shows "❯ Try..." when waiting)
		// This is Claude's suggestion feature - still means waiting for input
		if strings.HasPrefix(cleanLine, "❯ Try ") || strings.HasPrefix(cleanLine, "> Try ") {
			return true
		}
	}

	// ═══════════════════════════════════════════════════════════════════════
	// WAITING indicators - Completion/question prompts
	// ═══════════════════════════════════════════════════════════════════════
	questionPrompts := []string{
		"Continue?",
		"Proceed?",
		"(Y/n)",
		"(y/N)",
		"[Y/n]",
		"[y/N]",
		"(yes/no)",
		"[yes/no]",
		// Plan mode prompts
		"Approve this plan?",
		"Execute plan?",
	}
	for _, prompt := range questionPrompts {
		if strings.Contains(recentContent, prompt) {
			return true
		}
	}

	// ═══════════════════════════════════════════════════════════════════════
	// WAITING indicators - Task completion signals
	// When Claude finishes a task, it shows summary and waits for next input
	// ═══════════════════════════════════════════════════════════════════════
	completionIndicators := []string{
		"Task completed",
		"Done!",
		"Finished",
		"What would you like",
		"What else",
		"Anything else",
		"Let me know if",
	}
	// Only check completion indicators if we also have the ">" prompt nearby
	hasCompletionIndicator := false
	for _, indicator := range completionIndicators {
		if strings.Contains(recentLower, strings.ToLower(indicator)) {
			hasCompletionIndicator = true
			break
		}
	}
	if hasCompletionIndicator {
		// Check if there's a ">" or "❯" in the last few lines
		completionCheckLines := lastLines
		if len(completionCheckLines) > 3 {
			completionCheckLines = completionCheckLines[len(completionCheckLines)-3:]
		}
		for _, line := range completionCheckLines {
			cleanLine := strings.TrimSpace(StripANSI(line))
			if cleanLine == ">" || cleanLine == "> " || cleanLine == "❯" || cleanLine == "❯ " {
				return true
			}
		}
	}

	return false
}

// hasClaudeDraftBox accepts a live input box even when its typed text wraps.
// The composer glyph must follow an upper rule, continuation rows must keep
// Claude's two-space indent, and the lower rule must be in the recent footer.
func hasClaudeDraftBox(lines []string) bool {
	_, _, ok := claudeDraftBoxBounds(lines)
	return ok
}

func claudeDraftBoxBounds(lines []string) (int, int, bool) {
	for i := 0; i+2 < len(lines); i++ {
		if !isHorizontalRuleLine(lines[i]) {
			continue
		}
		prompt := strings.ReplaceAll(strings.TrimSpace(StripANSI(lines[i+1])), "\u00a0", " ")
		if !strings.HasPrefix(prompt, "❯ ") {
			continue
		}
		for j := i + 2; j < len(lines); j++ {
			if isHorizontalRuleLine(lines[j]) {
				if j >= len(lines)-8 {
					return i, j, true
				}
				break
			}
			if !strings.HasPrefix(StripANSI(lines[j]), "  ") {
				break
			}
		}
	}
	return 0, 0, false
}

// =============================================================================
// Error Banner Detector (issue #1400)
// =============================================================================

// HasErrorBanner reports whether the terminal content shows an error banner
// rendered by the tool itself — NOT conversation text discussing an error.
// Used by status detection to classify a visibly broken session (auth failure,
// dead connection) as "error" instead of "waiting": after such a failure the
// tool redraws its input prompt below the banner, so prompt detection alone
// reports waiting while the session cannot actually make progress (#1400).
//
// Implemented for Claude Code and codex; other tools return false.
func (d *PromptDetector) HasErrorBanner(content string) bool {
	switch d.tool {
	case "claude":
		return hasClaudeErrorBanner(content)
	case "codex":
		kind, _ := scanCodexErrorBanner(content)
		return kind != ""
	case "kimi":
		return kimiErrorBannerRe.MatchString(content)
	default:
		return false
	}
}

// claudeErrorBannerSubstrings are fragments of error banners Claude Code
// actually renders in the pane. Observed shapes (field evidence, #1400):
//
//	Please run /login · API Error: 401 {"type":"error","error":{"type":"authentication_error","message":"Invalid authentication credentials"},...}
//	API Error: 401 ... · Please run /login
//	API Error (Connection error.) · socket connection closed
//
// Patterns are intentionally anchored on the rendered banner text ("API
// Error: 401", the verbatim "Please run /login" instruction, the socket
// failure message) rather than bare tokens like "401", so ordinary
// conversation about errors does not match.
var claudeErrorBannerSubstrings = []string{
	// Auth failure (expired/invalid OAuth token or API key).
	"API Error: 401",
	"API Error (401",
	"Please run /login",
	// Connection failure banner.
	"socket connection closed",
}

// claudeQuotedLinePrefixes mark pane lines that carry QUOTED or user-typed
// content rather than a banner Claude Code itself rendered:
//
//	"⎿"      — tool-result connector: output of a command (e.g. a conductor
//	           reading an errored child's pane via `session output`) may quote
//	           another session's 401 banner verbatim. Genuine API-error retry
//	           notices also render behind "⎿", but those panes show a busy
//	           indicator, which takes precedence over error detection anyway.
//	"❯", ">" — the input prompt: the user typing ABOUT a 401.
//	"│"      — box-drawing UI (dialog/input-box content).
//
// Real banners render at message level (standalone line or assistant-style
// "⏺" line — field evidence shows auth failures stored and rendered as the
// turn's reply), so those stay matchable.
var claudeQuotedLinePrefixes = []string{"⎿", "❯", ">", "│"}

// claudeAssistantLinePrefix marks a line as an assistant-turn reply. Genuine
// auth/connection banners can render on such a line, but so can ordinary
// conversation that merely MENTIONS the banner text (e.g. a conductor
// explaining "the worker showed API Error: 401 · Please run /login"). To avoid
// a false error verdict on prose, an assistant line must ALSO carry a
// structural banner co-signal (see claudeBannerStructuralMarkers) to match;
// standalone banner lines (no assistant glyph) keep matching on the substring
// alone.
const claudeAssistantLinePrefix = "⏺"

// claudeBannerStructuralMarkers are shapes the rendered banner reliably carries
// but conversational prose about an error generally does not: the "·" segment
// separator Claude uses to join banner parts, and the structured error JSON
// payload. Required as a co-signal on assistant-glyph lines.
var claudeBannerStructuralMarkers = []string{" · ", `{"type":"error"`}

// hasClaudeErrorBanner scans the last 15 non-empty lines (same window as
// hasClaudePrompt) for a banner-shaped error line.
func hasClaudeErrorBanner(content string) bool {
	return scanClaudeBannerLines(content, claudeErrorBannerSubstrings) || hasClaudeSyntheticAuthReply(content)
}

// claudeSyntheticAuthReplyPrefix is the text Claude Code (2.1.322) draws as its
// own reply to a message sent while logged out ("/logout" or no credentials).
const claudeSyntheticAuthReplyPrefix = "Not logged in · Please run /login"

// claudeTurnSummaryRe matches the "✻ <verb> for <n>s" line that closes a turn.
var claudeTurnSummaryRe = regexp.MustCompile(`^[✳✽✶✻✢]\s*\S+ for \d`)

// hasClaudeSyntheticAuthReply reports whether the pane tail shows Claude Code's
// own logged-out reply:
//
//	❯ count to 3
//	  ⎿  Not logged in · Please run /login
//
//	✻ Sautéed for 0s · done 7:45 PM
//
// Claude draws it behind "⎿", which scanClaudeBannerLines skips on purpose
// (quoted tool output), so it needs its own, much narrower match. A false hit
// parks a healthy session behind an auth hold, so every part must hold:
//   - the bottom-most "❯" line is the input box (composer), must sit between
//     two "──" rules, and is skipped;
//     the next "❯" line up is the NEWEST submitted prompt, so older history
//     never counts;
//   - that prompt starts at column 0 and carries text, and the "⎿" line is
//     directly under it with exactly two spaces of indent (the TUI indents
//     anything quoted in a reply or code block deeper);
//   - the text after "⎿" starts with the exact reply;
//   - between the reply and the input box there is nothing but the closing
//     turn summary (column 0) and the box rules, so the reply is the whole,
//     newest turn: not a quote followed by more output, not a pasted transcript
//     echoed in a running prompt, and not an older turn above a newer prompt
//     that was mistaken for the input box.
//
// A reply under a "● Tool(...)" line has a "●" line above it, never the prompt.
// When in doubt this returns false: a miss is cheaper than a false hold.
func hasClaudeSyntheticAuthReply(content string) bool {
	type pane struct{ raw, trim string }
	var lines []pane
	for _, r := range strings.Split(content, "\n") {
		r = strings.TrimRight(strings.ReplaceAll(StripANSI(r), "\u00a0", " "), " \t\r")
		if strings.TrimSpace(r) == "" {
			continue
		}
		lines = append(lines, pane{r, strings.TrimSpace(r)})
	}
	if len(lines) > 30 {
		lines = lines[len(lines)-30:]
	}
	composer := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if isPrompt, hasText := isClaudePromptLine(lines[i].trim); !isPrompt {
			continue
		} else if composer < 0 {
			composer = i
			continue
		} else if !hasText || !strings.HasPrefix(lines[i].raw, "❯") {
			return false
		}
		// The input box is drawn between two rules; a newer submitted prompt
		// (seen when a dialog hides the box) is not.
		if i+2 >= composer || composer+1 >= len(lines) ||
			!strings.HasPrefix(lines[composer-1].raw, "──") || !strings.HasPrefix(lines[composer+1].raw, "──") {
			return false
		}
		reply := lines[i+1]
		if !strings.HasPrefix(reply.raw, "  ⎿") || strings.HasPrefix(reply.raw, "   ") {
			return false
		}
		if !strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(reply.trim, "⎿")), claudeSyntheticAuthReplyPrefix) {
			return false
		}
		for j := i + 2; j < composer; j++ {
			if strings.HasPrefix(lines[j].raw, "──") || (j == i+2 && claudeTurnSummaryRe.MatchString(lines[j].raw)) {
				continue
			}
			return false
		}
		return true
	}
	return false
}

// scanClaudeBannerLines reports whether any of the last 15 non-empty lines is a
// banner-shaped line containing one of patterns. It carries the over-match
// guards that make banner detection trustworthy — quoted/input lines are
// skipped, and an assistant-turn line must also show a structural banner marker
// so prose merely mentioning the text does not match.
//
// The scan only reads the LAST turn (forEachCurrentTurnLine): it walks up from
// the bottom and stops at the first submitted prompt below which a later turn
// ran, so a banner the session has since moved past is history, not state
// (audit C). A banner inside the last turn — including one printed just above
// that turn's own "✻ Worked for 45s · done" summary, the mid-turn 401 shape
// #1400 exists for — is current and still matches.
//
// Shared by hasClaudeErrorBanner (any tool-rendered failure banner) and the
// auth-specific scan (authFailureBannerPatterns) so the two can never drift
// apart on the guards.
func scanClaudeBannerLines(content string, patterns []string) bool {
	return forEachCurrentTurnLine(content, 15, func(line string) bool {
		if hasAnyPrefix(line, claudeQuotedLinePrefixes) {
			return false
		}
		// On an assistant-turn line, require a structural banner marker so
		// prose mentioning the banner text is not misread as a live banner.
		if strings.HasPrefix(line, claudeAssistantLinePrefix) && !containsAny(line, claudeBannerStructuralMarkers) {
			return false
		}
		return containsAny(line, patterns)
	})
}

// containsAny reports whether s contains any of the given substrings.
func containsAny(s string, subs []string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// hasAnyPrefix reports whether s starts with any of the given prefixes.
func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// hasCodexPromptMarker detects the › (U+203A) prompt marker used by Codex CLI.
// Codex renders its prompt as:
//
//	› Run /review on my current changes
//	  gpt-5.4 · ~/path/to/project · branch · 100% left · 0% used
//
// The marker appears at (or near) the start of a line in the last few lines.
func (d *PromptDetector) hasCodexPromptMarker(content string) bool {
	lines := strings.Split(content, "\n")
	// Check last 10 non-empty lines (prompt may not be the very last line
	// due to the status bar below it).
	var lastLines []string
	for i := len(lines) - 1; i >= 0 && len(lastLines) < 10; i-- {
		line := strings.TrimSpace(lines[i])
		if line != "" {
			lastLines = append(lastLines, line)
		}
	}
	for _, line := range lastLines {
		clean := strings.TrimSpace(StripANSI(line))
		if clean == "›" || clean == "› " ||
			strings.HasPrefix(clean, "› ") {
			return true
		}
	}
	return false
}

var codexInterruptPhrases = []string{"esc to interrupt", "ctrl+c to interrupt"}

const codexLegacySpinnerGlyphs = "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏"

// hasCodexInterruptBusyProvenance reports whether a recent line is a live
// Codex busy status rather than assistant/user prose that merely repeats an
// interrupt phrase. Codex renders either an older standalone instruction
// ("esc to interrupt" / "press esc to interrupt") or an activity label with
// a parenthesized elapsed/interrupt status, optionally followed by inline
// context ("Working (3s • esc to interrupt) · 1 background terminal running").
//
// Current Codex renders this structure in status_indicator_widget.rs: a
// user-facing header, fmt_elapsed_compact output, a bullet and interrupt hint,
// then optional ` · `-prefixed inline messages. A legacy braille-spinner form
// without elapsed time is retained. Requiring one of those structures avoids
// treating arbitrary "-ing" prose as activity.
func hasCodexInterruptBusyProvenance(content string, phrases ...string) bool {
	return hasCodexInterruptBusyProvenanceLines(lastNLines(content, 3), phrases...)
}

func hasCodexInterruptBusyProvenanceLines(lines []string, phrases ...string) bool {
	for _, line := range lines {
		clean := strings.ToLower(strings.TrimSpace(StripANSI(line)))
		if clean == "" {
			continue
		}

		for _, phrase := range phrases {
			phrase = strings.ToLower(strings.TrimSpace(phrase))
			if phrase == "" || !strings.Contains(clean, phrase) {
				continue
			}
			if clean == phrase || clean == "press "+phrase {
				return true
			}

			for searchFrom := 0; searchFrom < len(clean); {
				phraseStart := strings.Index(clean[searchFrom:], phrase)
				if phraseStart < 0 {
					break
				}
				phraseStart += searchFrom
				phraseEnd := phraseStart + len(phrase)
				searchFrom = phraseEnd

				if phraseEnd >= len(clean) || clean[phraseEnd] != ')' {
					continue
				}
				remainder := clean[phraseEnd+1:]
				if remainder != "" && !strings.HasPrefix(remainder, " · ") {
					continue
				}

				openParen := strings.LastIndex(clean[:phraseStart], "(")
				if openParen <= 0 {
					continue
				}
				lead := strings.TrimSpace(clean[:openParen])
				if lead == "" {
					continue
				}
				interruptPrefix := strings.TrimSpace(clean[openParen+1 : phraseStart])
				if isCodexElapsedInterruptPrefix(interruptPrefix) {
					return true
				}

				first, _ := utf8.DecodeRuneInString(lead)
				if strings.ContainsRune(codexLegacySpinnerGlyphs, first) &&
					strings.TrimSpace(strings.TrimPrefix(lead, string(first))) != "" &&
					interruptPrefix == "" {
					return true
				}
			}
		}
	}
	return false
}

func isCodexElapsedInterruptPrefix(prefix string) bool {
	prefix = strings.TrimSpace(prefix)
	separator := strings.LastIndexAny(prefix, "•·")
	if separator <= 0 {
		return false
	}
	if trailing := strings.TrimSpace(prefix[separator:]); trailing != "•" && trailing != "·" {
		return false
	}

	elapsed := strings.TrimSpace(prefix[:separator])
	first, rest, found := strings.Cut(elapsed, " ")
	if !found {
		return isCodexElapsedPart(first, 's', 0)
	}
	second, third, found := strings.Cut(rest, " ")
	if !found {
		return isCodexElapsedPart(first, 'm', 0) &&
			isCodexElapsedPart(second, 's', 2)
	}
	return !strings.Contains(third, " ") &&
		isCodexElapsedPart(first, 'h', 0) &&
		isCodexElapsedPart(second, 'm', 2) &&
		isCodexElapsedPart(third, 's', 2)
}

func isCodexElapsedPart(part string, unit byte, exactDigits int) bool {
	if len(part) < 2 || part[len(part)-1] != unit {
		return false
	}
	digits := part[:len(part)-1]
	if exactDigits > 0 && len(digits) != exactDigits {
		return false
	}
	for i := range len(digits) {
		if digits[i] < '0' || digits[i] > '9' {
			return false
		}
	}
	return true
}

// hasCursorPrompt detects when the Cursor Agent CLI is waiting for input.
// Patterns mirror internal/tmux/patterns.go (cursor tool defaults).
func (d *PromptDetector) hasCursorPrompt(content string) bool {
	lower := strings.ToLower(content)
	if strings.Contains(lower, "esc to interrupt") ||
		strings.Contains(lower, "ctrl+c to interrupt") {
		return false
	}
	if strings.Contains(content, "How can I help") ||
		strings.Contains(content, "Ask questions") ||
		strings.Contains(content, "Plan mode") ||
		strings.Contains(content, "Switch modes") {
		return true
	}
	return d.hasCodexPromptMarker(content)
}

// hasGeminiPrompt detects if Gemini CLI is waiting for input.
// Checks last 10 non-blank lines for known Gemini prompt patterns.
func (d *PromptDetector) hasGeminiPrompt(content string) bool {
	lines := strings.Split(content, "\n")
	var lastLines []string
	for i := len(lines) - 1; i >= 0 && len(lastLines) < 10; i-- {
		line := strings.TrimSpace(lines[i])
		if line != "" {
			lastLines = append([]string{line}, lastLines...)
		}
	}

	for _, line := range lastLines {
		// Direct prompt patterns
		if line == "gemini>" || strings.Contains(line, "gemini>") {
			return true
		}
		if strings.Contains(line, "Yes, allow once") {
			return true
		}
		if strings.Contains(line, "Type your message") {
			return true
		}
		// Generic trailing ">" prompt (common Gemini waiting state)
		if strings.HasSuffix(line, ">") {
			return true
		}
	}

	return false
}

// hasLineEndingWith checks if any recent line ends with the given suffix
func (d *PromptDetector) hasLineEndingWith(content string, suffix string) bool {
	lines := strings.Split(content, "\n")
	// Check last 5 lines
	start := len(lines) - 5
	if start < 0 {
		start = 0
	}
	for i := len(lines) - 1; i >= start; i-- {
		line := strings.TrimSpace(lines[i])
		if line == suffix || strings.HasSuffix(line+" ", suffix+" ") {
			return true
		}
	}
	return false
}

// hasShellPrompt checks for generic shell prompts
func (d *PromptDetector) hasShellPrompt(content string) bool {
	// Check last few lines for shell prompt patterns
	lines := strings.Split(content, "\n")
	if len(lines) == 0 {
		return false
	}

	// Get last non-empty line
	var lastLine string
	for i := len(lines) - 1; i >= 0; i-- {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed != "" {
			lastLine = trimmed
			break
		}
	}

	// Common shell prompt endings
	shellPrompts := []string{"$ ", "# ", "% ", "❯ ", "➜ ", "> "}
	for _, prompt := range shellPrompts {
		if strings.HasSuffix(lastLine+" ", prompt) {
			return true
		}
	}

	// Yes/No confirmation prompts anywhere in recent output
	confirmPatterns := []string{
		"(Y/n)", "[Y/n]", "(y/N)", "[y/N]",
		"(yes/no)", "[yes/no]",
		"Continue?", "Proceed?",
	}
	// Check last 5 lines for confirmation prompts
	checkLines := lines
	if len(checkLines) > 5 {
		checkLines = checkLines[len(checkLines)-5:]
	}
	recentContent := strings.Join(checkLines, "\n")
	for _, pattern := range confirmPatterns {
		if strings.Contains(recentContent, pattern) {
			return true
		}
	}

	return false
}

// hasOpencodeBusyIndicator checks if opencode's TUI shows signs of active processing.
// OpenCode uses a Bubble Tea TUI with these busy signals:
//   - Help bar: "esc interrupt" / "esc to exit" (only during processing)
//   - Pulse spinner: █ ▓ ▒ ░ (cycles at 125ms)
//   - Task text: "Thinking...", "Generating...", etc.
func (d *PromptDetector) hasOpencodeBusyIndicator(content string) bool {
	// Authoritative busy indicators: always override prompt detection.
	if strings.Contains(content, "esc interrupt") || strings.Contains(content, "esc to exit") {
		return true
	}
	// Authoritative busy task text.
	busyStrings := []string{
		"Thinking...",
		"Generating...",
		"Building tool call...",
		"Waiting for tool response...",
	}
	for _, s := range busyStrings {
		if strings.Contains(content, s) {
			return true
		}
	}
	// Pulse spinner chars: only indicate busy when no prompt-indicating strings
	// are present. This prevents false positives when pulse chars appear in
	// static UI elements (progress bars, decorative borders) alongside
	// question tool prompts. (#255)
	hasPromptIndicator := strings.Contains(content, "enter submit") ||
		strings.Contains(content, "esc dismiss") ||
		strings.Contains(content, "press enter to send") ||
		strings.Contains(content, "Ask anything")
	if !hasPromptIndicator {
		pulseChars := []string{"█", "▓", "▒", "░"}
		for _, ch := range pulseChars {
			if strings.Contains(content, ch) {
				return true
			}
		}
	}
	return false
}

// =============================================================================
// ANSI Stripping Utility
// =============================================================================

// StripANSI removes ANSI escape codes from content using O(n) single-pass algorithm.
// This is important because terminal output contains color codes.
//
// PERFORMANCE: Uses strings.Builder with pre-allocation for O(n) time complexity.
// Previous implementation used string concatenation in loops which was O(n²)
// and caused 2-11 second UI freezes on large terminal output (Issue #39).
//
// NOTE: We intentionally avoid regex here because complex ANSI regex patterns
// can cause catastrophic backtracking on malformed escape sequences.
func StripANSI(content string) string {
	// Fast path: if no escape chars, return as-is
	// Note: Using IndexByte instead of ContainsAny to avoid UTF-8 validation issues
	// \x1b is ESC, \x9B is CSI (C1 control character)
	if strings.IndexByte(content, '\x1b') < 0 && strings.IndexByte(content, '\x9B') < 0 {
		return content
	}

	var b strings.Builder
	b.Grow(len(content)) // Pre-allocate to avoid reallocations

	i := 0
	for i < len(content) {
		// Check for ESC character
		if content[i] == '\x1b' {
			// CSI sequence: ESC [ ... letter
			if i+1 < len(content) && content[i+1] == '[' {
				j := i + 2
				// Skip until we find the terminating letter
				for j < len(content) {
					c := content[j]
					if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') {
						j++
						break
					}
					j++
				}
				i = j
				continue
			}
			// OSC sequence: ESC ] ... BEL or ST (ESC \), whichever comes first.
			// Preferring a later BEL over an earlier ST would swallow the
			// visible text between them.
			if i+1 < len(content) && content[i+1] == ']' {
				rest := content[i:]
				bellPos := strings.IndexByte(rest, '\x07')
				// Look for ST only before the BEL so a BEL-terminated
				// sequence never rescans the rest of the content.
				stScope := rest
				if bellPos != -1 {
					stScope = rest[:bellPos]
				}
				if stPos := strings.Index(stScope, "\x1b\\"); stPos != -1 {
					i += stPos + 2
					continue
				}
				if bellPos != -1 {
					i += bellPos + 1
					continue
				}
			}
			// Other escape sequence: ESC followed by single char
			if i+1 < len(content) {
				i += 2
				continue
			}
		}
		// Check for CSI without ESC (8-bit CSI: 0x9B)
		if content[i] == '\x9B' {
			j := i + 1
			for j < len(content) {
				c := content[j]
				if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') {
					j++
					break
				}
				j++
			}
			i = j
			continue
		}
		// Copy a whole UTF-8 character so a continuation byte such as 0x9B
		// cannot be mistaken for a standalone 8-bit CSI introducer. ASCII
		// takes the byte path: decoding every rune costs ~40% on ANSI-heavy
		// captures that are almost entirely ASCII.
		if content[i] < utf8.RuneSelf {
			b.WriteByte(content[i])
			i++
			continue
		}
		_, size := utf8.DecodeRuneInString(content[i:])
		b.WriteString(content[i : i+size])
		i += size
	}

	return b.String()
}

// claudeFooterMaxLines bounds the footer Claude Code draws under its
// composer: the status line, the mode line and one row per background agent
// or workflow ("← for agents"). Longer is not a footer.
const claudeFooterMaxLines = 64

// claudeFooterBelow reports whether lines (everything under the composer's
// lower rule) are only Claude Code's own footer: each non-blank line indented
// the way Claude draws it, no further rule, and not more than
// claudeFooterMaxLines (ASK-201: a conductor running many agents lists them
// all there, which pushed the composer out of the 8-line window). Program
// output after Claude exited, a shell prompt or a dialog under another rule
// is not a footer.
func claudeFooterBelow(lines []string) bool {
	if len(lines) > claudeFooterMaxLines {
		return false
	}
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if isHorizontalRuleLine(line) || (!strings.HasPrefix(line, " ") && !strings.HasPrefix(line, " ")) {
			return false
		}
	}
	return true
}

// AgentComposerVisible reports whether the pane shows the input composer of
// an agent that reads pasted image paths (Claude Code, Gemini, OpenCode).
// Remote attach turns Ctrl+V with a clipboard image into an upload only then,
// not in an editor, shell, or dialog that happens to run in the pane. For Claude the
// composer is its prompt line (❯, or > on older builds; empty or with a draft)
// between two horizontal rules, the lower one in the pane's last 8 lines;
// a busy turn keeps the composer, so a paste then queues as typed text does.
func AgentComposerVisible(tool, content string) bool {
	content = StripANSI(content)
	switch tool {
	case "claude":
		lines := strings.Split(strings.TrimRight(content, "\n "), "\n")
		for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
			lines = lines[:len(lines)-1]
		}
		for i := 0; i+2 < len(lines); i++ {
			if !isHorizontalRuleLine(lines[i]) {
				continue
			}
			prompt := strings.TrimSpace(strings.ReplaceAll(lines[i+1], " ", " "))
			if prompt != "❯" && prompt != ">" && !strings.HasPrefix(prompt, "❯ ") && !strings.HasPrefix(prompt, "> ") {
				continue
			}
			for j := i + 2; j < len(lines); j++ {
				if isHorizontalRuleLine(lines[j]) {
					if j >= len(lines)-8 || claudeFooterBelow(lines[j+1:]) {
						return true
					}
					break
				}
			}
		}
		return false
	case "gemini":
		return NewPromptDetector("gemini").HasPrompt(content)
	case "opencode", "opencode2":
		return hasOpenCodeComposer(content)
	}
	return false
}

// OpenCode keeps this frame and a footer below it even when the placeholder
// has been replaced by a draft. Require the intact frame near the bottom: a
// dialog can leave fragments of the composer visible behind it.
func hasOpenCodeComposer(content string) bool {
	// A dialog leaves the composer visible behind its semi-transparent
	// backdrop, and the transcript beside it keeps its text, so match the
	// close label anywhere on the row rather than at the line start.
	if OpenCodeDialogOpen(content) {
		return false
	}
	lines := recentTailLines(content, 8)
	// The home screen may show a version (including prereleases) below the frame.
	if n := len(lines); n > 0 && openCodeVersionLine.MatchString(strings.TrimSpace(lines[n-1])) {
		lines = lines[:n-1]
	}
	// The hints under the frame are optional: OpenCode hides them below 44
	// columns and when the usage readout leaves no room, and either the
	// readout or nothing at all can be the last line instead.
	if n := len(lines); n > 1 && !openCodeFrameBorder(lines[n-1]) {
		if !openCodeComposerFooterLine(lines[n-1]) {
			return false
		}
		lines = lines[:n-1]
	}
	n := len(lines)
	if n < 2 || !openCodeFrameBorder(lines[n-1]) {
		return false
	}
	// A real composer draws at least three consecutive spine rows above the
	// guide (blank, draft, blank, "Build · …"). A dialog can leave the guide
	// and footer visible while covering all but one or two rows above it, so
	// counting the spine keeps that pane closed to a paste.
	spines := 0
	for i := n - 2; i >= 0 && strings.HasPrefix(strings.TrimSpace(lines[i]), "┃"); i-- {
		spines++
	}
	return spines >= 3
}

// OpenCodeDialogOpen reports a dialog drawn over content (ANSI stripped), with
// the composer possibly still visible around it. The dialog takes the keys.
func OpenCodeDialogOpen(content string) bool {
	return openCodeModalHeader.MatchString(content)
}

// openCodeFrameBorder matches the composer's bottom rule: a left spine and
// then only the upper-half block, with nothing after it.
func openCodeFrameBorder(line string) bool {
	rule := strings.TrimSpace(line)
	return strings.HasPrefix(rule, "╹▀▀▀▀▀") &&
		strings.Trim(strings.TrimPrefix(rule, "╹"), "▀") == ""
}

// openCodeComposerFooterLine reports whether a line below the frame is
// compatible with the composer's footer. The command-palette shortcut is
// user-configurable and the hint may be absent, so only what proves the pane
// is somewhere else is rejected: shell mode, an interrupted turn, or a shell
// prompt where the agent used to be.
func openCodeComposerFooterLine(line string) bool {
	return !openCodeFooterElsewhere.MatchString(line)
}

var (
	openCodeVersionLine = regexp.MustCompile(`^\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?$`)
	// A dialog title or footer row: the close label sits a few columns right
	// of some text, followed by padding or the end of the line. Shell mode
	// reads "esc exit shell mode", which the optional label does not match.
	openCodeModalHeader = regexp.MustCompile(`(?m)\S {4,}esc(?:/enter| close)?(?: {2,}| *$)`)
	// Footers that mean the pane is not sitting at an idle composer. Shell
	// prompts count even when the frame above them survived: a footerless
	// pane can end on `❯`, `➜` or `bash-5.2$` after OpenCode exits.
	openCodeFooterElsewhere = regexp.MustCompile(`(?i)\besc (?:again to interrupt|interrupt|exit shell mode|shell)\b|^\s*[$%#❯➜>](?:\s|$)|^\s*[\w.-]+@[\w.-]+:|[$#❯➜>]\s*$`)
)
