package tmux

import (
	"regexp"
	"strings"
)

// prepareFrame is the per-tool normalisation GetStatus applies to a captured
// (ANSI-stripped) frame before any window-bounded detector looks at it.
//
// Claude: the agent roster ("⏺ main" / "◯ general-purpose  Task …", one row per
// sub-agent) and the artifact list ("⧉  name") are drawn BELOW the footer.
// The spinner scan covers the whole pane, but the tail-bounded detectors do
// not: the background-work scan (20 lines), the prompt (8) and the menu (15).
// A turn handed off to background agents ("✻ Waiting for 3 background agents
// to finish") is exactly the frame with one roster row per agent, and on a
// long roster that line fell out of its window and the session read waiting
// while Claude was still owed the results. Those trailing rows say nothing
// about the turn, so they are cut. GetStatus, GetSubstate and
// BackgroundWorkPending (the Stop-hook path) all read the trimmed frame.
//
// Before the trim it records the frame's background work (issue #2473) in
// s.lastBackgroundWork: the workflow progress row is drawn under the footer
// with a roster glyph, so only the untrimmed frame still shows it. After the
// trim it records whether the frame shows an open menu or an error that
// outranks that work (s.lastBackgroundBlocked). Caller holds s.mu.
func (s *Session) prepareFrame(content string) string {
	tool := inferToolFromSessionFields(s.detectedTool, s.customToolName, s.launchCommand())
	if tool == "kimi" {
		s.lastBackgroundWork, s.lastBackgroundBlocked = BackgroundWork{}, false
		return trimKimiToCurrentTurn(content)
	}
	if !strings.EqualFold(tool, "claude") {
		s.lastBackgroundWork, s.lastBackgroundBlocked = BackgroundWork{}, false
		return content
	}
	s.lastBackgroundWork = ParseClaudeBackgroundWork(content)
	trimmed := trimClaudeTrailingRoster(content)
	s.lastBackgroundBlocked = s.backgroundWorkOutrankedLocked(trimmed)
	return trimmed
}

var (
	kimiSubmittedPromptRe = regexp.MustCompile(`^\s*❯\s+`)
	kimiComposerRe        = regexp.MustCompile(`^\s*│ >`)
	kimiApprovalPromptRe  = regexp.MustCompile(`(?m)^\s*▶ Run this command\?\s*$`)
)

func trimKimiToCurrentTurn(content string) string {
	lines := strings.Split(content, "\n")
	composer := -1
	for i, line := range lines {
		if kimiComposerRe.MatchString(line) {
			composer = i
		}
	}
	if composer < 0 {
		return content
	}
	submitted := -1
	for i := 0; i < composer; i++ {
		if kimiSubmittedPromptRe.MatchString(lines[i]) {
			submitted = i
		}
	}
	if submitted < 0 {
		return content
	}
	return strings.Join(lines[submitted+1:], "\n")
}

// kimiApprovalOutranksBusy reports whether the latest Kimi approval panel
// follows the retry/generation evidence still visible above it. A later busy
// line keeps its priority; submitted prompt glyphs are not turn boundaries.
func (s *Session) kimiApprovalOutranksBusy(content string) bool {
	if !strings.Contains(content, "▶ Run this command?") ||
		inferToolFromSessionFields(s.detectedTool, s.customToolName, s.launchCommand()) != "kimi" {
		return false
	}
	approvalAt := -1
	for end := len(content); end > 0; {
		at := strings.LastIndex(content[:end], "▶ Run this command?")
		if at < 0 {
			break
		}
		lineStart := strings.LastIndex(content[:at], "\n") + 1
		lineEnd := len(content)
		if next := strings.IndexByte(content[at:], '\n'); next >= 0 {
			lineEnd = at + next
		}
		if kimiApprovalPromptRe.MatchString(content[lineStart:lineEnd]) {
			approvalAt = lineStart
			break
		}
		end = at
	}
	if approvalAt < 0 {
		return false
	}
	patterns := s.resolvedPatterns
	if patterns == nil {
		patterns = defaultResolvedPatternsForTool("kimi")
	}
	if patterns != nil {
		for _, re := range patterns.BusyRegexps {
			if re.MatchString(content[approvalAt:]) {
				return false
			}
		}
		lowerContent := strings.ToLower(content[approvalAt:])
		statusBarLines := lastNLines(content, 3)
		spinnerChars := defaultSpinnerChars()
		if len(patterns.SpinnerChars) > 0 {
			spinnerChars = patterns.SpinnerChars
		}
		for _, str := range patterns.BusyStrings {
			lowerStr := strings.ToLower(str)
			if !strings.Contains(lowerContent, lowerStr) {
				continue
			}
			if strings.Contains(lowerStr, "interrupt") && !hasInterruptBusyContext(statusBarLines, lowerStr, spinnerChars) {
				continue
			}
			return false
		}
	}
	return true
}

// claudeFooterRe matches the mode line under Claude's input box, the last line
// of the frame proper.
var claudeFooterRe = regexp.MustCompile(`^\s*⏵⏵ |shift\+tab to cycle|← for agents`)

// claudeRosterRowRe matches the rows Claude appends under the footer: agent
// roster entries, the artifact list and its "+N more" continuation.
var claudeRosterRowRe = regexp.MustCompile(`^\s*(?:[⏺◯●]\s|⧉\s|\+\d+ more\b)`)

// trimClaudeTrailingRoster drops agent-roster / artifact rows that follow the
// footer. Anything else after the footer (a menu, an error line) keeps the
// frame intact, so the trim can only ever remove rows the detectors ignore.
func trimClaudeTrailingRoster(content string) string {
	lines := strings.Split(content, "\n")
	footer := -1
	for i := len(lines) - 1; i >= 0 && i >= len(lines)-60; i-- {
		if claudeFooterRe.MatchString(lines[i]) {
			footer = i
			break
		}
	}
	if footer < 0 || footer == len(lines)-1 {
		return content
	}
	for _, l := range lines[footer+1:] {
		if strings.TrimSpace(l) == "" || claudeRosterRowRe.MatchString(l) {
			continue
		}
		return content
	}
	return strings.Join(lines[:footer+1], "\n")
}

// claudeTailBusyRe is the unambiguous live-work cue inside the recent tail:
// an interrupt hint or a spinner line with the "(Ns · …)" timing group.
var claudeTailBusyRe = regexp.MustCompile(`(?i)esc to interrupt|ctrl\+c to interrupt|^[✳✽✶✻✢·⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏]\s*\S.*…\s*\(|^` + claudeASCIISpinner + `$`)

// claudeMenuOutranksBusy reports whether a Claude frame ends in an OPEN
// selection menu (AskUserQuestion, permission, trust, feedback picker) with
// no live busy cue near it. A menu blocks the turn until the operator picks,
// so it is waiting even when a spinner line frozen further up the pane
// ("✶ Kerfuffling… (3s · thinking)" left where the question interrupted the
// turn) would otherwise read as running: the whole-pane spinner scan
// (findSpinnerInContent) has no distance limit.
func (s *Session) claudeMenuOutranksBusy(content string) bool {
	if !s.isClaudeTool() || !hasOpenInteractiveMenu(content) {
		return false
	}
	for _, line := range lastNLines(content, 15) {
		if claudeTailBusyRe.MatchString(strings.TrimSpace(line)) {
			return false
		}
	}
	return true
}
