package tmux

import (
	"regexp"
	"slices"
	"strings"
)

// Substate is an ADDITIVE refinement of the coarse session status (Honest
// Status v2). It never changes the canonical status string ("running",
// "waiting", "idle", "error", "stopped"); it explains WHY a session is in that
// status so a supervisor (human or Maestro) can act precisely.
//
// The motivating failure: a Fable no-op loop ("X is currently unavailable" /
// "Crunched for 0s") looked alive to a coarse observer. Distinguishing
// model-unavailable from a genuinely-running session makes "running"
// trustworthy.
type Substate string

const (
	// SubstateNone means no distinct refinement applies (the coarse status is
	// already the whole story, e.g. a session making real progress).
	SubstateNone Substate = ""

	// SubstateRunning marks a session actively working (spinner /
	// "esc|ctrl+c to interrupt" present). Pairs with status "running".
	SubstateRunning Substate = "running"

	// SubstateIdleAtEmptyPrompt marks a session sitting at its input prompt
	// with no activity — genuinely idle, distinct from a session that LOOKS
	// idle but is actually wedged. Pairs with status "idle"/"waiting". Does
	// NOT apply when an interactive menu is open (see SubstateInteractiveMenu).
	SubstateIdleAtEmptyPrompt Substate = "idle-at-empty-prompt"

	// SubstateInteractiveMenu marks a session sitting at an open selection
	// menu (an AskUserQuestion picker or a Yes/No permission dialog) awaiting
	// the operator's choice. Pairs with status "waiting". Before this
	// substate existed, an open menu satisfied the same pane-text checks as a
	// bare empty prompt and was misreported as idle-at-empty-prompt, which
	// reads as "nothing happening" when work is in fact blocked on a pending
	// answer (#2185).
	SubstateInteractiveMenu Substate = "interactive-menu"

	// SubstateBackgroundWork marks a Claude session whose foreground turn is
	// over (empty prompt, Stop hook fired) while work it started is still in
	// flight: a Workflow ("◯ name ▰▰▱ 3/5 · 18m32s" under the footer), background
	// agents ("Waiting for N background agents to finish"), run_in_background
	// shells ("· 2 shells ·" in the footer), or the
	// same evidence in the transcript. Pairs with status "running" (issue
	// #2473: a running workflow means a running session); the session settles
	// to waiting only once nothing is in flight. See background_work.go.
	SubstateBackgroundWork Substate = "background-work"

	// SubstateWatching is an idle prompt with an armed watcher.
	SubstateWatching Substate = "watching"

	// SubstateModelUnavailable marks the Fable-down no-op loop: the model
	// reports unavailable ("X is currently unavailable", "Crunched for 0s")
	// and the session cannot make progress despite looking alive. The single
	// most important new signal. Pairs with status "error".
	SubstateModelUnavailable Substate = "model-unavailable"

	// SubstateAuth401 marks an auth/connection failure banner ("Please run
	// /login", "API Error: 401", "socket connection closed"). Pairs with
	// status "error". Built on the #1400 error-banner detection.
	SubstateAuth401 Substate = "auth-401"

	// SubstateUsageLimit marks a session whose plan usage window is exhausted:
	// the pane is healthy and accepts input, but every submitted turn is
	// rejected until the window resets. Pairs with status "idle"/"waiting" —
	// which is precisely why it needs its own signal, since "idle" is the state
	// periodic senders treat as safe to send into.
	//
	// Unlike its neighbours this substate is NOT derived from pane text. The
	// rejection is structured data in the agent's transcript, so the verdict is
	// formed there (see internal/session/usagelimit.go, #1802) and surfaced
	// through Instance.Substate rather than ClassifySubstate.
	SubstateUsageLimit Substate = "usage-limit"

	// SubstateModelLimit marks a session whose CURRENT MODEL has its own cap
	// exhausted while the account may still have room: a 429 rate_limit
	// rejection whose text names a model ("You've reached your Fable limit",
	// "... keep using Fable 5.1 or /model to switch models"). Distinct from
	// usage-limit because the fix differs — switch the session's model rather
	// than wait for the plan window or move accounts. Transcript-derived like
	// usage-limit (internal/session/usagelimit.go); never from pane text.
	SubstateModelLimit Substate = "model-limit"

	// SubstateAccountBlocked marks a session whose account has been refused
	// outright: the API returns error "oauth_org_not_allowed" (403, "Your
	// organization has disabled Claude subscription access for Claude Code").
	// Unlike usage-limit this does not clear when a window resets — the
	// session must move to another account. Transcript-derived like
	// usage-limit (internal/session/usagelimit.go); never from pane text.
	SubstateAccountBlocked Substate = "account-blocked"

	// SubstateUnknownExit marks a terminated-pane classification made with NO
	// evidence at all: the tmux pane vanished without a captured exit code
	// (no remain-on-exit), and this hook-emitting session never recorded a
	// single hook status either. classifyTerminatedPane still reports the
	// coarse status as "error" (unchanged, historical default — see #2091),
	// but that verdict is a GUESS, not a fact: a crash and a clean exit that
	// raced pane teardown look identical here. This substate is what keeps
	// the guess from rendering as confirmed fact (see
	// pattern_unknown_as_first_class_state) — callers that gate on substate
	// (self-heal, auto-restart) must treat it like auth-401/model-unavailable
	// and hold off rather than act on an unverified crash.
	SubstateUnknownExit Substate = "unknown-exit"

	// SubstateProcessExited records the observed exit of an explicit command.
	SubstateProcessExited Substate = "process-exited"

	// SubstateHookLag marks a Claude session whose lifecycle hook still says
	// "running" while the pane has shown a completed turn at an idle prompt
	// (no spinner, no interrupt hint, no background work) on two or more
	// consecutive samples. The Stop hook has not landed yet; the pane is the
	// newer evidence. Pairs with status "running" on the first sample (the
	// light is never flipped on a single pass) and "waiting" once confirmed.
	// Named rather than hidden so the reason for the light is visible
	// (status-light audit 2026-09-17, defect B).
	SubstateHookLag Substate = "hook-lag"
)

// modelUnavailableSubstrings are fragments of the Fable/model-down no-op the
// tool renders in the pane. Anchored on the rendered phrasing rather than a
// bare token so ordinary conversation does not match.
var modelUnavailableSubstrings = []string{
	"is currently unavailable",
	"model is currently unavailable",
}

// crunchedNoopMarker matches the "Crunched for 0s" zero-work completion the
// no-op loop emits. The trailing "0s" is what distinguishes a no-op from a real
// (non-zero-duration) crunch.
const crunchedNoopMarker = "Crunched for 0s"

// ClassifySubstate returns the additive Substate for the given pane content.
// Claude and codex have arms (each reads only its own captured renderings);
// every other tool returns SubstateNone.
//
// Claude precedence (most-actionable first). With only a fixed text window and no
// timestamps, a stale line and a current line cannot be ordered perfectly; this
// ordering picks the verdict that is RIGHT in the realistic case for each pair:
//
//  1. auth-401  — a TERMINAL auth/connection failure banner. Checked FIRST: a
//     401 is unrecoverable and stops the spinner, so when the banner is present
//     a busy cue elsewhere in the window is the stale one. hasClaudeErrorBanner
//     already excludes prose / quoted (⎿) / input-line / behind-spinner-retry
//     banners, so an in-flight retry (which IS still working) does not match
//     here and correctly falls through to the busy check below.
//  2. running   — a genuine, UNAMBIGUOUS active-work cue (interrupt hint /
//     braille spinner / "… tokens" timing). Wins over a stale model-unavailable
//     no-op: if the session is crunching NOW, an older "Crunched for 0s" /
//     "unavailable" line is stale. Deliberately does NOT treat a bare "✶" as a
//     cue, so the no-op completion line's decorative asterisk does not match.
//  3. model-unavailable — the Fable-down no-op loop with no live busy cue.
//  4. interactive-menu — an open AskUserQuestion picker or permission dialog
//     is on screen. Checked before idle-at-empty-prompt: both conditions make
//     hasClaudePrompt true, but a menu awaiting a choice is blocked-on-input,
//     not idle (#2185).
//  5. background-work — at the prompt, but a workflow / background agent /
//     finite shell started by the session is still in flight (#2473).
//     Passive monitor-only evidence reads watching.
//  6. idle-at-empty-prompt — sitting at the prompt with nothing happening.
//  7. none      — no distinct refinement.
func (d *PromptDetector) ClassifySubstate(content string) Substate {
	// The gate is explicit per tool: each arm reads only renderings captured
	// from that tool. A tool without an arm stays SubstateNone — unknown is
	// reported as unknown, never guessed from another tool's phrasing.
	switch d.tool {
	case "claude":
		return d.classifyClaudeSubstate(content)
	case "codex":
		return classifyCodexSubstate(content)
	case "antigravity":
		return ClassifyAntigravitySubstate(content)
	default:
		return SubstateNone
	}
}

// SubstateDetail returns free-text detail for the substate ClassifySubstate
// would return for content, or "" when there is none: the retry time the codex
// usage-limit banner prints ("try again at Oct 10th, 2026 8:03 AM"), and for a
// Claude background-work frame the in-flight work ("workflow
// comms-followon-round3 3/5 · 18m32s", issue #2473).
func (d *PromptDetector) SubstateDetail(content string) string {
	if d.tool == "claude" {
		if sub := d.classifyClaudeSubstate(content); sub == SubstateBackgroundWork || sub == SubstateWatching {
			return ParseClaudeBackgroundWork(content).PaneProven().Summary()
		}
		return ""
	}
	if d.tool != "codex" {
		return ""
	}
	if kind, detail := scanCodexErrorBanner(content); kind == codexBannerUsageLimit {
		return detail
	}
	return ""
}

// classifyCodexSubstate is the codex arm of ClassifySubstate. The pane alone
// has no idle-at-empty-prompt heuristic (its composer placeholder is always
// drawn), so the only verdicts here are the ones its own banners and pickers
// spell out. idle-at-empty-prompt is added by the session layer when the
// session's rollout ends in task_complete and CodexPaneAtComposer holds
// (issue #3483).
func classifyCodexSubstate(content string) Substate {
	switch kind, _ := scanCodexErrorBanner(content); kind {
	case codexBannerUsageLimit:
		return SubstateUsageLimit
	case codexBannerAuth:
		return SubstateAuth401
	}
	if hasCodexInteractiveMenu(content) {
		return SubstateInteractiveMenu
	}
	return SubstateNone
}

// codexComposerOptionRowRe matches a numbered option row drawn with Codex's
// "›" cursor ("› 1. Yes, proceed (y)"). An approval picker draws it where the
// composer prompt would be, so it reads as the "› " prompt marker.
var codexComposerOptionRowRe = regexp.MustCompile(`^\s*›\s*\d+\.\s`)

// CodexPaneAtComposer reports whether a codex pane (ANSI stripped) shows
// its bare composer and nothing that waits on the operator: the "›" prompt
// marker is drawn, no turn is working, no background terminal is running,
// and there is no picker, approval prompt, dialog or error banner. Codex always draws its composer
// placeholder, so this alone never means idle: it is the pane half of the
// codex idle-at-empty-prompt verdict, and the session layer adds the other
// half, a task_complete as the last turn event of the session's own rollout
// (issue #3483). Any doubt reads as not at the composer.
func CodexPaneAtComposer(content string) bool {
	if classifyCodexSubstate(content) != SubstateNone {
		return false // usage-limit or auth banner, or an open picker/dialog
	}
	d := NewPromptDetector("codex")
	if !d.HasPrompt(content) || !d.hasCodexPromptMarker(content) {
		return false // working, or no composer drawn
	}
	for _, line := range recentTailLines(content, 15) {
		row := strings.ToLower(strings.TrimSpace(line))
		if strings.Contains(row, "background terminal") {
			// "1 background terminal running": work the turn started is
			// still going, and closing the session would kill it.
			return false
		}
		if codexComposerOptionRowRe.MatchString(line) ||
			strings.HasSuffix(row, "esc to cancel") || strings.HasSuffix(row, "esc to go back") {
			// An approval or picker row, even under a footer this
			// version of the check does not know yet.
			return false
		}
	}
	return true
}

func (d *PromptDetector) classifyClaudeSubstate(content string) Substate {
	// 1. Terminal auth/connection failure banner (#1400 heuristic, with its
	//    prose/quoted/retry-behind-spinner over-match guards already baked in).
	//    A genuine banner means the session is wedged; it outranks a stale busy
	//    cue. A retry-in-progress is quoted behind "⎿" and excluded, so it
	//    falls through to the busy check and stays "running".
	if hasClaudeErrorBanner(content) {
		return SubstateAuth401
	}

	// 2. A genuine, unambiguous active-work cue wins over a stale no-op.
	if d.hasClaudeBusyIndicator(content) {
		return SubstateRunning
	}

	// 3. Model-unavailable no-op loop (Fable down) with no live busy cue: the
	//    "Crunched for 0s" / "is currently unavailable" line is the actionable
	//    signal. Scan the recent tail so a stale line scrolled far up does not
	//    match.
	if hasModelUnavailableNoop(content) {
		return SubstateModelUnavailable
	}

	// 4/5. Sitting at the input prompt with no busy/error signal. hasClaudePrompt
	//    is also true for an open selection menu (its footer/option text is
	//    what makes the coarse status "waiting" in the first place), so an
	//    open menu must be told apart from a genuinely empty prompt before
	//    defaulting to idle.
	if d.hasClaudePrompt(content) {
		if hasOpenInteractiveMenu(content) {
			return SubstateInteractiveMenu
		}
		// A shell counter alone is not work the pane can prove (A5): the
		// frame is the idle prompt it shows, draft or not.
		if work := ParseClaudeBackgroundWork(content).PaneProven(); work.InFlight() {
			return work.Substate()
		}
		return SubstateIdleAtEmptyPrompt
	}

	return SubstateNone
}

// interactiveMenuMarkers are the footer/option strings Claude Code renders
// for an open selection menu — an AskUserQuestion picker or a permission
// dialog (Yes/No, Allow once/always). These are a subset of the
// permissionPrompts checked by hasClaudePrompt (detector.go), which is why
// such a pane already satisfies hasClaudePrompt: it is genuinely "waiting",
// just not idle. Kept separate from permissionPrompts so this list only
// needs to be unambiguous, not exhaustive — a marker missing here degrades to
// the pre-existing idle-at-empty-prompt label rather than a false positive.
//
// Every entry is menu chrome (a key hint or an option label) that Claude's
// prose never prints at the tail of a reply. The question lines a dialog
// opens with ("Do you want to proceed?", "Would you like …") are NOT here:
// Claude often ends a reply with exactly such a question in prose, and a
// prose question is not an open menu (issue #2473: it must not hold a running
// workflow at waiting). They count only beside a selected option, see
// interactiveMenuQuestions.
var interactiveMenuMarkers = []string{
	"Use arrow keys to navigate",
	"Press Enter to select",
	"Tab/Arrow keys to navigate",
	"Enter to select",
	"Esc to cancel",
	"No, and tell Claude what to do differently",
	"Allow once",
	"Allow always",
	// First-run trust dialog ("❯ No, exit / Yes, I trust this folder"), which
	// renders "Enter to confirm" rather than "Enter to select" (audit E).
	"Enter to confirm",
	"Yes, I trust this folder",
	// End-of-session feedback survey ("1: Bad 2: Fine 3: Good 0: Dismiss"),
	// an open picker drawn above the input box (audit D).
	"How is Claude doing this session",
	"0: Dismiss",
}

// interactiveMenuQuestions are the question lines a permission dialog opens
// with. On their own they are prose; they mark an open menu only when a
// selected numbered option ("❯ 1. Yes", menuOptionCursorRe) follows them.
var interactiveMenuQuestions = []string{
	"do you want",
	"would you like",
}

// menuOptionCursorRe matches the selection cursor on a numbered menu option
// ("❯ 1. Yes", "│ ❯ 2. No"). The cursor is what makes it a menu: a numbered
// list in Claude's prose carries no "❯", and the empty input prompt carries
// no number.
var menuOptionCursorRe = regexp.MustCompile(`^[\s│]*❯\s*\d+\.\s+\S`)

// menuPickerInstructions are lowercased key hints drawn only under an open
// picker or permission dialog. Unlike the rest of interactiveMenuMarkers
// ("Allow once", "Esc to cancel", which a reply or a delivered message can
// quote), each one is picker evidence on its own.
var menuPickerInstructions = []string{
	"use arrow keys to navigate",
	"tab/arrow keys to navigate",
	"enter to select",
	"enter to confirm",
	"tab to amend",
}

// menuYesNoChoiceRe matches a Yes/No option row ("Yes", "No, exit", "Yes, I
// trust this folder") as a whole word, so prose rows that merely start with
// "now", "note" or "nothing" are not counted as selectable choices.
var menuYesNoChoiceRe = regexp.MustCompile(`^(yes|no)\b`)

// codexInteractiveMenuMarkers are the footer strings codex renders under an
// open picker (model switch on rate limit, approval choices). Captured from
// a live codex session (audit E). Codex 0.167's command approval picker ends
// in "esc to cancel" instead (issue #3085); its "› 1. Yes, proceed (y)" row
// otherwise reads as the "› " composer prompt.
var codexInteractiveMenuMarkers = []string{
	"Press enter to confirm or esc to go back",
	"Press enter to confirm or esc to cancel",
}

// codexDialogFooterRows are the compact key-hint rows codex draws under its
// startup dialogs and the screens they open (issue #3463), captured from a
// live codex 0.162.1 pane and matching the 0.172.0 report: the hooks-review
// dialog ("Hooks need review"), the hooks browser and per-hook review page it
// opens, the update prompt, the folder-trust prompt and the sign-in screen.
// While one is up the composer does not exist, so the session is blocked on
// the operator, not idle. These rows are short enough to appear in prose, so
// each counts only as a whole row of its own (see hasCodexDialogFooterRow).
var codexDialogFooterRows = []string{
	"enter confirm · esc skip",
	"enter continue · esc skip",
	"enter continue · esc back",
	"t trust all · enter review · esc close",
	"t trust · esc back",
	"press enter to continue",
}

// CodexMenuOpen reports whether a codex pane (ANSI stripped) shows an open
// picker or dialog. Unlike ClassifySubstate it does not rank the menu below a
// usage-limit or auth banner: the model-switch picker is drawn under such a
// banner, and keys typed there still pick an option. Readiness and the send
// guard ask this question, not the prioritised substate.
func CodexMenuOpen(content string) bool {
	return hasCodexInteractiveMenu(content)
}

// hasCodexInteractiveMenu reports whether a codex pane shows an open picker,
// scoped to the recent tail like the Claude check.
func hasCodexInteractiveMenu(content string) bool {
	recent := recentTailLower(content, 15)
	for _, marker := range codexInteractiveMenuMarkers {
		if strings.Contains(recent, strings.ToLower(marker)) {
			return true
		}
	}
	return hasCodexDialogFooterRow(content)
}

// hasCodexDialogFooterRow reports whether the last non-blank row of a codex
// pane is one of codexDialogFooterRows. Codex draws the footer as the
// dialog's bottom row, so a reply or a composer draft that quotes the words
// (never the last row: the composer and its status rows sit below them) does
// not match.
func hasCodexDialogFooterRow(content string) bool {
	tail := recentTailLines(content, 1)
	if len(tail) == 0 {
		return false
	}
	row := strings.ToLower(strings.TrimSpace(tail[0]))
	for _, footer := range codexDialogFooterRows {
		if row == footer {
			return true
		}
	}
	return false
}

// hasOpenInteractiveMenu reports whether the pane shows an open selection
// menu awaiting the operator's choice, scoped to the recent tail so a stale
// menu scrolled out of view does not keep matching forever. A picker
// instruction (menuPickerInstructions) counts on its own; any other menu chrome (interactiveMenuMarkers, e.g. "Allow once"
// or "Esc to cancel") counts only beside at least two selectable choices, so
// a delivered message or a reply that merely quotes those words is not a
// menu. Text inside the live input box is never evidence. A dialog question
// (interactiveMenuQuestions) counts only when a selected numbered option
// follows it, so a reply that ends in a prose question is not a menu.
func hasOpenInteractiveMenu(content string) bool {
	lines := recentTailLines(content, 15)
	if !mayShowInteractiveMenu(strings.ToLower(strings.Join(lines, "\n"))) {
		return false // the common idle or busy frame: no menu word at all
	}
	if start, end, ok := claudeDraftBoxBounds(lines); ok {
		// User text inside the input box is not picker evidence, even if
		// the user typed a phrase that also appears in a permission dialog.
		for i := start + 1; i < end; i++ {
			lines[i] = ""
		}
	}
	recent := strings.ToLower(strings.Join(lines, "\n"))
	choices := 0
	for _, line := range lines {
		option := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "│"))
		option = strings.TrimSpace(strings.TrimLeft(option, "❯>"))
		lower := strings.ToLower(option)
		if (len(option) >= 3 && option[0] >= '0' && option[0] <= '9' && (option[1] == '.' || option[1] == ':')) ||
			menuYesNoChoiceRe.MatchString(lower) || strings.HasPrefix(lower, "allow once") || strings.HasPrefix(lower, "allow always") {
			choices++
		}
		if strings.Contains(lower, "1: ") && strings.Contains(lower, "2: ") {
			choices = 2 // Feedback survey options share one row.
		}
	}
	for _, instruction := range menuPickerInstructions {
		if strings.Contains(recent, instruction) {
			return true
		}
	}
	if choices >= 2 {
		for _, marker := range interactiveMenuMarkers {
			if strings.Contains(recent, strings.ToLower(marker)) {
				return true
			}
		}
	}
	question := false
	for _, line := range strings.Split(recent, "\n") {
		if question && menuOptionCursorRe.MatchString(line) {
			return true
		}
		for _, q := range interactiveMenuQuestions {
			if strings.Contains(line, q) {
				question = true
			}
		}
	}
	return false
}

// mayShowInteractiveMenu is a cheap pre-check on the lowercased tail: every
// path below needs one of these words, and blanking the input box only
// removes text, so a tail without any of them is never a menu.
func mayShowInteractiveMenu(recent string) bool {
	for _, words := range [][]string{menuPickerInstructions, interactiveMenuQuestions} {
		for _, w := range words {
			if strings.Contains(recent, w) {
				return true
			}
		}
	}
	for _, marker := range interactiveMenuMarkers {
		if strings.Contains(recent, strings.ToLower(marker)) {
			return true
		}
	}
	return false
}

// Claude on Linux also cycles through ASCII '*'. Require elapsed time to
// distinguish that frame from a Markdown bullet ending in an ellipsis.
var claudeASCIISpinnerRe = regexp.MustCompile(`^\* +[\p{L}\p{M} -]+… +\(\d+[hms]\b[^)\r\n]*\)$`)

// claudeLiveSpinnerRe excludes completed summaries and quoted prose. A bare
// spinner is live only immediately above the current framed composer (#2502).
var claudeLiveSpinnerRe = regexp.MustCompile(`^[✳✽✶✻✢·]\s+[\p{L}\p{M}]+(?:[ -][\p{L}\p{M}]+)*…(?: \([^\r\n]*\))?$`)

func hasClaudeLiveSpinner(content string) bool {
	candidate := claudeComposerStatusLine(content)
	return claudeLiveSpinnerRe.MatchString(candidate) || claudeASCIISpinnerRe.MatchString(candidate)
}

// Avoid splitting the pane and scanning for menus for ordinary Markdown bullets.
func hasClaudeASCIIFrame(content string) bool {
	for line := range strings.Lines(content) {
		if strings.Contains(line, "* ") && claudeASCIISpinnerRe.MatchString(strings.TrimSpace(StripANSI(line))) {
			return claudeASCIISpinnerRe.MatchString(claudeComposerStatusLine(content))
		}
	}
	return false
}

// Both callers have already ruled out a live spinner at the composer. Don't
// let an older ASCII frame supply either half of a legacy token check.
// Copy only on the first match so prompt checks still see the original rows.
func claudeFallbackLines(lines []string) ([]string, bool) {
	filtered := false
	for i, line := range lines {
		if strings.Contains(line, "* ") && claudeASCIISpinnerRe.MatchString(strings.TrimSpace(StripANSI(line))) {
			if !filtered {
				lines = slices.Clone(lines)
				filtered = true
			}
			lines[i] = ""
		}
	}
	return lines, filtered
}

func claudeComposerStatusLine(content string) string {
	if hasOpenInteractiveMenu(content) {
		return ""
	}
	lines := lastNLines(StripANSI(content), 25)
	for i := len(lines) - 1; i >= 2; i-- {
		line := strings.TrimSpace(lines[i])
		if prompt, _ := isClaudePromptLine(line); !prompt {
			continue
		}
		// Only the bottom-most prompt is the composer. Require its top
		// border so an echoed user message cannot make old output live.
		if !strings.HasPrefix(strings.TrimSpace(lines[i-1]), "────") {
			return ""
		}
		for j := i - 2; j >= 0; j-- {
			candidate := strings.TrimSpace(lines[j])
			if candidate == "" || strings.HasPrefix(candidate, "⎿") && strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(candidate, "⎿")), "Tip:") {
				continue
			}
			return candidate
		}
		return ""
	}
	return ""
}

// hasClaudeBusyIndicator reports whether the recent pane tail shows Claude
// actively working (spinner char or an "esc|ctrl+c to interrupt" hint). It is
// the substate-classification counterpart of the busy checks inside
// hasClaudePrompt, scoped to the same recent-tail window.
func (d *PromptDetector) hasClaudeBusyIndicator(content string) bool {
	if hasClaudeLiveSpinner(content) {
		return true
	}
	// Scope ALL checks to the recent tail: a spinner char left in scrollback
	// must not permanently classify the session as running and mask a later
	// auth/model failure. Lowercasing does not affect the
	// (already non-alphabetic) spinner glyphs.
	lines, _ := claudeFallbackLines(recentTailLines(content, 15))
	recent := strings.ToLower(strings.Join(lines, "\n"))
	// An explicit interrupt hint or the whimsical-word + timing pattern
	// ("… (53s · ↓ 749 tokens)") is an unambiguous active-work signal. The
	// timing pattern only counts when "…" and "tokens" share a LINE: an idle
	// footer routinely carries both on separate lines ("… +24 lines (ctrl+o
	// to expand)" from a finished tool call, "new task? /clear to save 380k
	// tokens" from the compaction hint), which misread as running on 11 of 92
	// audited sessions (audit F). Same rule as hasInterruptBusyContext.
	hasActiveCue := strings.Contains(recent, "ctrl+c to interrupt") ||
		strings.Contains(recent, "esc to interrupt") ||
		hasSameLineTimingCue(recent)
	if hasActiveCue {
		return true
	}
	// Braille "dots" spinner chars are genuinely ANIMATED — they only render
	// while Claude is processing, so a recent one means active work on its own.
	brailleSpinners := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
	for _, sp := range brailleSpinners {
		if strings.Contains(recent, sp) {
			return true
		}
	}
	// The asterisk glyphs (✳ ✽ ✶ ✢, Claude 2.1.25+) double as the leading mark
	// on COMPLETION lines ("✶ Crunched for 12s"), not just the active spinner.
	// So an asterisk alone is NOT sufficient — only treat it as busy when an
	// active cue co-occurs. (The zero-work "Crunched for 0s" no-op is already
	// classified model-unavailable before this function runs.)
	return false
}

// hasModelUnavailableNoop scans the last 15 non-empty lines (same window as the
// error-banner heuristic) for the model-unavailable / zero-work no-op markers.
// Quoted/prompt lines are skipped so prose mentioning "unavailable" does not
// match. Only the last turn is read (forEachCurrentTurnLine): a no-op line
// above a later submitted prompt is history, not state (audit C).
func hasModelUnavailableNoop(content string) bool {
	return forEachCurrentTurnLine(content, 15, func(line string) bool {
		// Skip quoted/input lines (user typing ABOUT a model being unavailable,
		// or a tool result quoting another session). Mirrors the banner guard.
		if hasAnyPrefix(line, claudeQuotedLinePrefixes) {
			return false
		}
		return strings.Contains(line, crunchedNoopMarker) || containsAny(line, modelUnavailableSubstrings)
	})
}

// recentTailLower returns a lowercased join of the last n non-empty lines.
func recentTailLower(content string, n int) string {
	return strings.ToLower(strings.Join(recentTailLines(content, n), "\n"))
}

func recentTailLines(content string, n int) []string {
	lines := strings.Split(content, "\n")
	var tail []string
	for i := len(lines) - 1; i >= 0 && len(tail) < n; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			tail = append([]string{lines[i]}, tail...)
		}
	}
	return tail
}

// hasSameLineTimingCue reports whether any line of the (lowercased) tail carries
// Claude's live timing readout — the unicode ellipsis and the token counter on
// ONE line ("✢ hullaballooing… (53s · ↓ 749 tokens)"). The two fragments on
// different lines are the idle footer, not work.
func hasSameLineTimingCue(tail string) bool {
	for _, line := range strings.Split(tail, "\n") {
		if strings.Contains(line, "…") && strings.Contains(line, "tokens") {
			return true
		}
	}
	return false
}

var (
	agyEmpty     = regexp.MustCompile(antigravityComposerTop + `[ \t]*>[ \t\x{00a0}]*\n` + antigravityComposerBot + `[^\n]*\? for shortcuts\b` + antigravityNoRuleFooterEnd)
	agySelection = regexp.MustCompile(`^[>❯›▸▶]\s*\S`)
	agyHeading   = regexp.MustCompile(`(?i)^(?:trust this folder\?|do you trust the contents of this project\?|select login method:|(?:choose|select) (?:your |a )?(?:colou?r scheme|rendering mode)[:?]?)$`)
	agyOption    = regexp.MustCompile(`(?i)^(?:\d+\.\s+\S|yes(?:, (?:i )?trust this folder)?$|no(?:, exit)?$|default$|alternate$|dark$|light$)`)
)

// ClassifyAntigravitySubstate requires a pair of options. A single row
// followed by keyboard instructions can be a partial redraw.
func ClassifyAntigravitySubstate(content string) Substate {
	content = StripANSI(content)
	if NewPromptDetector("antigravity").HasPrompt(content) && agyEmpty.MatchString(content) {
		return SubstateIdleAtEmptyPrompt
	}
	if _, complete := antigravityMenuState(content); complete {
		return SubstateInteractiveMenu
	}
	return SubstateNone
}

func antigravityMenuChoices(content string) bool {
	lines := strings.Split(strings.TrimSpace(content), "\n")
	inMenu := false
	selected, options := 0, 0
	for _, line := range lines[max(0, len(lines)-12):] {
		row := strings.TrimSpace(line)
		choice := row
		marked := agySelection.MatchString(row)
		if marked {
			choice = strings.TrimSpace(strings.TrimLeft(row, ">❯›▸▶"))
		}
		switch {
		case agyHeading.MatchString(row):
			inMenu = true
			selected, options = 0, 0
		case inMenu && selected+options == 0 && row == "Antigravity CLI requires permission to read, edit, and execute files here.":
			// Explanation between the workspace trust question and choices.
		case inMenu && agyOption.MatchString(choice):
			if marked {
				selected++
			} else {
				options++
			}
		case inMenu && selected+options == 0 && (strings.HasPrefix(row, "/") || strings.HasPrefix(row, "~/")):
			// Workspace path between the trust question and its options.
		case selected == 1 && options > 0 && (strings.EqualFold(row, "↑/↓ Navigate · enter Confirm") || strings.HasPrefix(row, "Gemini ")):
			// Navigation help and the model footer follow the choices.
		case row == "" || strings.Contains(strings.ToLower(row), "enter to ") ||
			strings.EqualFold(row, "Esc to cancel") || strings.EqualFold(row, "↑/↓ to navigate"):
		default:
			inMenu = false
			selected, options = 0, 0
		}
	}
	return selected == 1 && options > 0
}
