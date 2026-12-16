package session

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Antigravity (agy) keeps its conversations in its own store, which agent-deck
// does not read. Its pane is the record agent-deck has of a turn: the
// operator's prompt echoed as "> text", the reply under it, then the ruled
// composer and the "? for shortcuts" footer. This file reads the last reply
// from that frame for `session output` (issue #3623) and for the completion
// sentinel of a child's turn (issue #3621), and refines the substate of a
// session whose launch command is a wrapper around agy (issue #3624).
//
// Pane text is untrusted input. The reply is only the text between the last
// echoed prompt and the live composer: the prompt itself (which can quote a
// sentinel line), the composer draft and the footer are never part of it.

var (
	// agyRuleLine is a horizontal rule framing the composer.
	agyRuleLine = regexp.MustCompile(`^[ \t]*─{5,}[ \t]*$`)
	// agyPromptEcho is the operator's prompt as agy echoes it in the
	// transcript. An empty "> " is a stale composer, not a prompt.
	agyPromptEcho = regexp.MustCompile(`^[ \t]*>[ \t\x{00a0}]*\S`)
)

// parseAntigravityReply returns the last reply in an agy pane (ANSI
// stripped). prompted is false when the pane shows no composer or no echoed
// prompt above it: then there is no turn to read, and reply is "".
func parseAntigravityReply(content string) (reply string, prompted bool) {
	lines := strings.Split(content, "\n")
	top := antigravityComposerTop(lines)
	if top < 0 {
		return "", false
	}
	transcript := lines[:top]
	prompt := -1
	for i := len(transcript) - 1; i >= 0; i-- {
		if agyPromptEcho.MatchString(transcript[i]) && !agyRuleLine.MatchString(transcript[i]) {
			prompt = i
			break
		}
	}
	if prompt < 0 {
		return "", false
	}
	// The prompt runs on to the first blank row: a long prompt wraps. agy
	// draws no end marker, so a prompt with its own blank rows shows its
	// later paragraphs here too; the done scan does not rely on this
	// boundary (antigravityPaneSentinel).
	start := prompt + 1
	for start < len(transcript) && strings.TrimSpace(transcript[start]) != "" {
		start++
	}
	var body []string
	for _, line := range transcript[start:] {
		// Inline redraw can leave a stale composer frame in the transcript.
		if agyRuleLine.MatchString(line) || strings.Contains(line, "? for shortcuts") {
			continue
		}
		body = append(body, strings.TrimRight(line, " \t"))
	}
	return strings.Join(dedentLines(trimBlankEdges(body)), "\n"), true
}

// trimBlankEdges drops blank rows at both ends.
func trimBlankEdges(lines []string) []string {
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// dedentLines removes the indentation every non-blank row shares (agy
// indents its transcript), counting spaces and tabs only.
func dedentLines(lines []string) []string {
	common := -1
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		n := len(line) - len(strings.TrimLeft(line, " \t"))
		if common < 0 || n < common {
			common = n
		}
	}
	if common <= 0 {
		return lines
	}
	out := make([]string, len(lines))
	for i, line := range lines {
		if len(line) >= common && strings.TrimSpace(line[:common]) == "" {
			out[i] = line[common:]
		} else {
			out[i] = strings.TrimLeft(line, " \t")
		}
	}
	return out
}

// parseAntigravityOutput is the `session output` reader for an agy pane
// (#3623). It never falls back to the generic reader, which stops at the
// composer's ">" row and returns the footer below it.
func parseAntigravityOutput(content, tool string) (*ResponseOutput, error) {
	reply, prompted := parseAntigravityReply(tmux.StripANSI(content))
	if !prompted || reply == "" {
		return nil, fmt.Errorf("no response found in Antigravity output")
	}
	return &ResponseOutput{Tool: tool, Role: "assistant", Content: reply}, nil
}

// antigravityPaneSentinel returns the completion sentinel that ends an agy
// pane's transcript (#3621). Workers are told to END their final message
// with it, so only the last row above the live composer counts, and only
// when it is the child's own text:
//
//   - not inside a fenced code block of the transcript (ScanDoneSentinel's
//     fence rule, run over everything above the composer);
//   - not part of the last echoed prompt. Where an echoed prompt ends is a
//     guess (agy draws no end marker), so the rule is narrow on purpose: a
//     sentinel the operator's prompt quotes is never the last row once the
//     child has replied, and a turn whose last row is still the prompt has
//     no reply.
func antigravityPaneSentinel(content string) (DoneSignal, bool) {
	lines := strings.Split(content, "\n")
	top := antigravityComposerTop(lines)
	if top < 0 {
		return DoneSignal{}, false
	}
	var transcript []string
	for _, line := range lines[:top] {
		if agyRuleLine.MatchString(line) || strings.Contains(line, "? for shortcuts") {
			continue // a stale composer frame left by inline redraw
		}
		transcript = append(transcript, line)
	}
	last := len(transcript) - 1
	for last >= 0 && strings.TrimSpace(transcript[last]) == "" {
		last--
	}
	if last < 0 {
		return DoneSignal{}, false
	}
	own, ok := ParseDoneSentinel(transcript[last])
	if !ok {
		return DoneSignal{}, false
	}
	if sig, found := ScanDoneSentinel(strings.Join(transcript[:last+1], "\n")); !found || sig != own {
		return DoneSignal{}, false // the last row sits inside a code fence
	}
	for i := last; i >= 0; i-- {
		if strings.TrimSpace(transcript[i]) == "" {
			break // a blank row separates the last row from any prompt above
		}
		if agyPromptEcho.MatchString(transcript[i]) {
			return DoneSignal{}, false // the last row continues the echoed prompt
		}
	}
	return own, true
}

// antigravityComposerTop returns the index of the live composer's top rule:
// the last rule followed by the ">" row, or -1.
func antigravityComposerTop(lines []string) int {
	for i := len(lines) - 2; i >= 0; i-- {
		if agyRuleLine.MatchString(lines[i]) && strings.HasPrefix(strings.TrimSpace(lines[i+1]), ">") {
			return i
		}
	}
	return -1
}

// antigravityTurnSentinel reads this session's pane for the done scan
// (#3621). settled is false while the pane does not show the ready composer
// (the turn is still drawing, a menu or a draft is up, or the capture
// failed): the caller retries on its next poll.
func (i *Instance) antigravityTurnSentinel() (sig DoneSignal, found, settled bool) {
	ts := i.GetTmuxSession()
	if ts == nil {
		return DoneSignal{}, false, false
	}
	raw, err := ts.CaptureFullHistory()
	if err != nil {
		return DoneSignal{}, false, false
	}
	content := tmux.StripANSI(raw)
	if !tmux.NewPromptDetector("antigravity").HasPrompt(content) {
		return DoneSignal{}, false, false
	}
	sig, found = antigravityPaneSentinel(content)
	return sig, found, true
}

// antigravityPaneDone finishes the Stop-edge done scan for an Antigravity
// child (#3621). agy's Stop hook carries no Claude transcript, so the hook
// handler persists no done fields and no transcript to rescan; the reply on
// the child's own pane is read here instead. The same freshness window,
// per-Stop resolution and completion-wrapper gate as the transcript rescan
// in doneSignalFor apply.
func (d *TransitionDaemon) antigravityPaneDone(profile string, inst *Instance, hs *HookStatus) (DoneSignal, bool) {
	if inst == nil || hs == nil || !IsAntigravityCompatible(inst.Tool) ||
		!strings.EqualFold(strings.TrimSpace(hs.Event), "stop") ||
		strings.TrimSpace(hs.DoneStatus) != "" || strings.TrimSpace(hs.TranscriptPath) != "" {
		return DoneSignal{}, false
	}
	if hs.UpdatedAt.IsZero() || time.Since(hs.UpdatedAt) > hookFreshWindow {
		return DoneSignal{}, false
	}
	if resolved, ok := d.lastDoneScan[profile][inst.ID]; ok && !hs.UpdatedAt.After(resolved) {
		return DoneSignal{}, false
	}
	if CompletionRecordExists(profile, inst.ID) {
		return DoneSignal{}, false
	}
	sig, found, settled := inst.antigravityTurnSentinel()
	if !settled {
		return DoneSignal{}, false
	}
	d.markDoneScanResolved(profile, inst.ID, hs.UpdatedAt)
	return sig, found
}

// antigravityPaneSubstate classifies the pane with the antigravity arm for an
// Antigravity-compatible session the tmux layer read with another tool's
// rules (#3624): a wrapper command such as "my-wrapper agy --model
// gemini-3-pro" is not recognised as agy from the command line. The capture
// is the one the tmux layer just took (CapturePane caches it).
func (i *Instance) antigravityPaneSubstate(sub Substate, ts *tmux.Session) Substate {
	if sub != SubstateNone || ts == nil || !IsAntigravityCompatible(i.Tool) {
		return sub
	}
	if !ts.Exists() || ts.IsPaneDead() {
		return sub // no live frame, as getSubstate reports for a dead pane
	}
	raw, err := ts.CapturePane()
	if err != nil {
		return sub
	}
	return tmux.ClassifyAntigravitySubstate(raw)
}

// antigravityMenuOnScreenLocked reports whether an Antigravity session's pane
// shows a sign-in, workspace-trust or first-run menu (#3624). Such a session
// is blocked on the operator and reads waiting, never idle, even after the
// operator has seen it. Caller holds i.mu; it is released around the capture.
// stopped reports a concurrent Kill() published while unlocked.
func (i *Instance) antigravityMenuOnScreenLocked(pass *StatusUpdatePass) (open, stopped bool) {
	if i.tmuxSession == nil || !pass.IsAntigravityCompatible(i.Tool) {
		return false, false
	}
	ts := i.tmuxSession
	i.mu.Unlock()
	raw, err := ts.CapturePane()
	i.mu.Lock()
	if i.Status == StatusStopped {
		return false, true
	}
	return err == nil && tmux.AntigravityMenuOpen(raw), false
}
