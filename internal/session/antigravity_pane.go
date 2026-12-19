package session

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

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
// Where the echoed prompt ends is proven against the digest of the text
// agent-deck submitted (tmux.SubmittedPrompt); the done scan reads nothing
// without that proof.

// agyPromptEcho is the operator's prompt as agy echoes it in the
// transcript. An empty "> " is a stale composer, not a prompt.
var agyPromptEcho = regexp.MustCompile(`^[ \t]*>[ \t\x{00a0}]*\S`)

const (
	// agyWrapSlack is how far short of the composer rule's width a row may
	// end and still be read as hard-wrapped. agy indents the transcript and
	// keeps a right margin; a row this close to the full width cannot have
	// taken the next row's first word.
	agyWrapSlack = 6
	// agyWrapMaxRows bounds how many rows one wrapped sentinel may span.
	agyWrapMaxRows = 8
	// agyEchoCandidates bounds how many echo-shaped rows, from the bottom,
	// are tried against the submitted-prompt record.
	agyEchoCandidates = 64
)

// agyProvenEcho requires a unique match in the captured transcript. A
// later typed prompt can repeat the entire submission as its first paragraph.
// Its remaining paragraphs are indistinguishable from a reply. Neither a
// second match nor an incomplete search proves which echo we submitted.
func agyProvenEcho(rows []string, rec tmux.SubmittedPrompt) (first, last int, ok bool) {
	tried := 0
	for p := len(rows) - 1; p >= 0; p-- {
		if !strings.Contains(rows[p], ">") || !agyPromptEcho.MatchString(rows[p]) {
			continue
		}
		if tried == agyEchoCandidates {
			return 0, 0, false
		}
		tried++
		text := strings.TrimLeft(rows[p], " \t\u00a0")
		acc := tmux.StripAllSpace(strings.TrimPrefix(text, ">"))
		for j := p; ; {
			if len(acc) == rec.Len {
				if rec.Matches(acc) {
					if ok {
						return 0, 0, false
					}
					first, last, ok = p, j, true
				}
				break
			}
			if len(acc) > rec.Len {
				break
			}
			j++
			if j >= len(rows) {
				break
			}
			acc += tmux.StripAllSpace(rows[j])
		}
	}
	return first, last, ok
}

// agyFallbackEcho finds the last prompt-shaped paragraph and guesses
// that the prompt ends at its first blank row. Inline diff rows don't
// start paragraphs. For display only, look past blockquotes introduced
// by a colon. The done scan must treat even those as possible prompts.
func agyFallbackEcho(rows []string, skipQuotes bool) (last int, ok bool) {
	for p := len(rows) - 1; p >= 0; p-- {
		if !strings.Contains(rows[p], ">") || !agyPromptEcho.MatchString(rows[p]) || (p > 0 && strings.TrimSpace(rows[p-1]) != "") {
			continue
		}
		if skipQuotes {
			prev := p - 1
			for prev >= 0 && strings.TrimSpace(rows[prev]) == "" {
				prev--
			}
			if prev >= 0 && strings.HasSuffix(strings.TrimSpace(rows[prev]), ":") {
				continue
			}
		}
		last = p
		for last+1 < len(rows) && strings.TrimSpace(rows[last+1]) != "" {
			last++
		}
		return last, true
	}
	return 0, false
}

// parseAntigravityReply returns the last reply in an agy pane (ANSI
// stripped): the rows after the last echoed prompt. rec is the
// submitted-prompt record, nil when unknown. prompted is false when the pane
// shows no composer or no echoed prompt above it: then there is no turn to
// read, and reply is "".
func parseAntigravityReply(content string, rec *tmux.SubmittedPrompt) (reply string, prompted bool) {
	rows, _, ok := tmux.AntigravityTranscript(content)
	if !ok {
		return "", false
	}
	last := -1
	if rec != nil {
		if _, end, proven := agyProvenEcho(rows, *rec); proven {
			last = end
		}
	}
	// Search only after the recorded prompt, including all its paragraphs.
	if end, found := agyFallbackEcho(rows[last+1:], true); found {
		last += 1 + end
	}
	if last < 0 {
		return "", false
	}
	body := make([]string, 0, len(rows)-last-1)
	for _, line := range rows[last+1:] {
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
// composer's ">" row and returns the footer below it. rec is the
// submitted-prompt record, nil when unknown.
func parseAntigravityOutput(content, tool string, rec *tmux.SubmittedPrompt) (*ResponseOutput, error) {
	reply, prompted := parseAntigravityReply(tmux.StripANSI(content), rec)
	if !prompted || reply == "" {
		return nil, fmt.Errorf("no response found in Antigravity output")
	}
	return &ResponseOutput{Tool: tool, Role: "assistant", Content: reply}, nil
}

// antigravityPaneSentinel returns the completion sentinel that ends an agy
// pane's transcript (#3621). Workers are told to END their final message
// with it, so only the last line above the live composer counts, and only
// when the pane proves it is the child's own text:
//
//   - it sits after the echo of the prompt agent-deck submitted (rec), with
//     the echo matched exactly (agyProvenEcho). A prompt can quote a
//     sentinel in any paragraph, and a turn can end with no reply text (an
//     interrupt, an error, a tool-only turn), so a row is never assumed to
//     be the reply. With no record, or no echo that matches it, there is no
//     done record (fail closed). A later prompt-shaped paragraph start in the
//     reply means a newer prompt without a record: no done record either;
//   - it is not inside a fenced code block of the reply (ScanDoneSentinel's
//     fence rule, run over the reply only, so an unclosed fence in an older
//     turn hides nothing);
//   - a sentinel agy hard-wrapped over several rows is joined back into one
//     line, but only when every row but the last is full: it ends within
//     agyWrapSlack columns of the composer rule's width once the next row's
//     first word is added.
func antigravityPaneSentinel(content string, rec *tmux.SubmittedPrompt) (DoneSignal, bool) {
	if rec == nil {
		return DoneSignal{}, false
	}
	rows, width, ok := tmux.AntigravityTranscript(content)
	if !ok {
		return DoneSignal{}, false
	}
	first, end, proven := agyProvenEcho(rows, *rec)
	// The original echo may have scrolled out of the capture. A unique
	// match for its text alone could be a later, operator-typed question.
	if !proven || !rec.MatchesContext(rows[:first], content) {
		return DoneSignal{}, false
	}
	reply := rows[end+1:]
	// A later prompt-shaped paragraph start means a newer prompt follows the
	// proven echo that agent-deck has no record of (typed, --draft, send-keys,
	// or RecordSubmittedPrompt failed): its quoted sentinel is not the
	// child's. Fail closed.
	if _, later := agyFallbackEcho(reply, false); later {
		return DoneSignal{}, false
	}
	last := len(reply) - 1
	for last >= 0 && strings.TrimSpace(reply[last]) == "" {
		last--
	}
	if last < 0 {
		return DoneSignal{}, false // the turn has no reply text
	}
	marker := -1
	for i := last; i >= 0 && i > last-agyWrapMaxRows && strings.TrimSpace(reply[i]) != ""; i-- {
		if strings.HasPrefix(strings.TrimLeft(reply[i], " \t"), DoneSentinelMarker) {
			marker = i
			break
		}
	}
	if marker < 0 {
		return DoneSignal{}, false
	}
	if _, ok := ParseDoneSentinel(reply[marker]); !ok || agyInsideFence(reply, marker) {
		return DoneSignal{}, false
	}
	parts := []string{strings.TrimSpace(reply[marker])}
	for i := marker; i < last; i++ {
		if !agyRowWrapped(reply[i], reply[i+1], width) {
			return DoneSignal{}, false // a row after the sentinel is not its continuation
		}
		parts = append(parts, strings.TrimSpace(reply[i+1]))
	}
	return ParseDoneSentinel(strings.Join(parts, " "))
}

// agyInsideFence reports whether rows[idx] sits inside a fenced code block
// opened earlier in rows, by ScanDoneSentinel's fence rule.
func agyInsideFence(rows []string, idx int) bool {
	var open codeFence
	for _, line := range rows[:idx] {
		trimmed := strings.TrimLeft(line, " \t")
		indent := indentWidth(line[:len(line)-len(trimmed)])
		if open.n > 0 {
			if indent <= open.indent+3 && open.closedBy(trimmed) {
				open = codeFence{}
			}
			continue
		}
		if f, isFence := fenceOpener(trimmed); isFence {
			f.indent = indent
			open = f
		}
	}
	return open.n > 0
}

// agyRowWrapped reports whether row was hard-wrapped onto next: row plus a
// space plus next's first word would not fit in width (less agyWrapSlack).
func agyRowWrapped(row, next string, width int) bool {
	fields := strings.Fields(next)
	if width <= 0 || len(fields) == 0 {
		return false
	}
	used := utf8.RuneCountInString(strings.TrimRight(row, " \t"))
	return used+1+utf8.RuneCountInString(fields[0]) > width-agyWrapSlack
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
	// No record of the submitted prompt: where the prompt ends is unknown,
	// so nothing counts (antigravityPaneSentinel).
	var rec *tmux.SubmittedPrompt
	if r, ok := ts.ReadSubmittedPrompt(); ok {
		rec = &r
	}
	sig, found = antigravityPaneSentinel(content, rec)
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
