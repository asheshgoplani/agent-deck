package send

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// CodexApprovalTarget is the minimum tmux surface needed to safely resolve a
// Codex approval overlay. SendNamedKey emits one tmux key event without an
// implicit Enter or message/paste semantics.
type CodexApprovalTarget interface {
	CapturePaneFresh() (string, error)
	SendNamedKey(string) error
}

// CodexApprovalOptions controls the bounded post-key verification.
// ExpectedFingerprint, when set to the Fingerprint of an Answerable
// CodexApprovalPrompt, makes ApproveCodexPrompt send nothing unless both reads
// before the key show an answerable request with that fingerprint, and confirm
// the answer only from full reads (see the verify loop).
type CodexApprovalOptions struct {
	VerifyTimeout       time.Duration
	PollInterval        time.Duration
	ExpectedFingerprint string
}

// ErrNoCodexApprovalPrompt and ErrCodexApprovalPromptChanged mean no key was sent.
var (
	ErrNoCodexApprovalPrompt      = errors.New("no active Codex approval prompt found")
	ErrCodexApprovalPromptChanged = errors.New("Codex approval prompt changed before the key could be sent")
)

// CodexApprovalPrompt is a read-only view of the approval overlay on screen.
// Options come from the menu detectCodexApprovalPrompt parses and Fingerprint
// is a hash of its fingerprint (the capture down to the menu). Answerable is
// true only when the whole request, from Codex's own header down to the menu,
// is on screen (codexApprovalRequest). Question is then every row from the
// history row above the header down to the menu, verbatim, so whatever the
// menu belongs to is on the card. Otherwise Question and Options are empty
// and the prompt must be answered in the terminal.
//
// RequestKey names the request regardless of where it sits on screen or how
// it wraps (a hash of codexApprovalRequestKey), the same key the verify loop
// uses to tell another request from the pending one. When not Answerable it
// equals Fingerprint.
type CodexApprovalPrompt struct {
	Answerable  bool
	Fingerprint string
	RequestKey  string
	Question    string
	Options     []CodexApprovalPromptOption
}

// CodexApprovalPromptOption is one displayed option. Number is the digit
// ApproveCodexPrompt sends for it.
type CodexApprovalPromptOption struct {
	Number int
	Label  string
}

// InspectCodexApprovalPrompt captures the pane once and never sends a key.
// It returns nil when no approval overlay is showing. When Codex's header or
// a cursor row is on screen but the menu cannot be parsed, it returns a prompt
// that is not Answerable, fingerprinted by the whole capture.
func InspectCodexApprovalPrompt(target CodexApprovalTarget) (*CodexApprovalPrompt, error) {
	prompt, _, err := ReadCodexApprovalPrompt(target)
	return prompt, err
}

// ReadCodexApprovalPrompt is InspectCodexApprovalPrompt that also reports
// whether the read was clear: no part of an approval overlay on screen and
// Codex's composer back (the rule ApproveCodexPrompt's verify loop uses). A
// nil prompt with clear false is a partial or busy frame, not proof that the
// prompt has gone.
func ReadCodexApprovalPrompt(target CodexApprovalTarget) (*CodexApprovalPrompt, bool, error) {
	if target == nil {
		return nil, false, fmt.Errorf("approval target is nil")
	}
	raw, err := target.CapturePaneFresh()
	if err != nil {
		return nil, false, fmt.Errorf("capture Codex pane: %w", err)
	}
	content := tmux.StripANSI(raw)
	prompt := parseCodexApprovalCapture(content)
	if prompt == nil {
		if codexApprovalWaiting(content) {
			fingerprint := fingerprintHash(strings.TrimRight(content, " \t\n"))
			return &CodexApprovalPrompt{Fingerprint: fingerprint, RequestKey: fingerprint}, false, nil
		}
		return nil, codexApprovalClear(content), nil
	}
	out := &CodexApprovalPrompt{Fingerprint: fingerprintHash(prompt.fingerprint)}
	out.RequestKey = out.Fingerprint
	if !prompt.answerable {
		return out, false, nil
	}
	out.Answerable, out.Question = true, prompt.display
	out.RequestKey = fingerprintHash(codexApprovalRequestKey(prompt))
	for _, option := range prompt.options {
		out.Options = append(out.Options, CodexApprovalPromptOption{Number: option.number, Label: option.label})
	}
	return out, false, nil
}

// CodexApprovalResult describes the option selected and whether the original
// approval overlay was observed disappearing. KeyAttempted is set right before
// the key is dispatched: when it is false, no key reached the pane.
type CodexApprovalResult struct {
	Choice         string
	OptionNumber   int
	OptionLabel    string
	KeyAttempted   bool
	KeySent        bool
	Verified       bool
	NextPromptSeen bool
}

type codexApprovalOption struct {
	number int
	label  string
}

type codexApprovalPrompt struct {
	fingerprint string
	options     []codexApprovalOption
	// menuStart is the line of the first menu row in the capture.
	menuStart int
	// request and answerable come from codexApprovalRequest; only callers
	// that pass ExpectedFingerprint use them.
	request    string
	display    string
	answerable bool
}

var codexApprovalOptionPattern = regexp.MustCompile(`^\s*(›\s*)?([1-9][0-9]*)\.\s+(.+?)\s*$`)

// ApproveCodexPrompt resolves one currently visible Codex approval menu.
//
// choice accepts a displayed option number, or one of "once", "always", and
// "session". The displayed number is sent as one literal keypress; Enter is
// intentionally not sent because Codex selects numbered approval options on
// the digit KeyEvent itself.
func ApproveCodexPrompt(target CodexApprovalTarget, choice string, opts CodexApprovalOptions) (CodexApprovalResult, error) {
	var result CodexApprovalResult
	if target == nil {
		return result, fmt.Errorf("approval target is nil")
	}
	if opts.VerifyTimeout <= 0 {
		opts.VerifyTimeout = 5 * time.Second
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = 50 * time.Millisecond
	}

	first, err := captureCodexApprovalPrompt(target)
	if err != nil {
		return result, err
	}
	if first == nil {
		return result, ErrNoCodexApprovalPrompt
	}
	if !opts.matches(first) {
		return result, ErrCodexApprovalPromptChanged
	}

	selected, normalizedChoice, err := selectCodexApprovalOption(first, choice)
	if err != nil {
		return result, err
	}
	result.Choice = normalizedChoice
	result.OptionNumber = selected.number
	result.OptionLabel = selected.label

	// Re-read immediately before dispatch. This closes the widest part of the
	// capture→send race and, importantly, fails closed rather than typing a
	// digit into Codex's normal composer when the overlay has changed.
	second, err := captureCodexApprovalPrompt(target)
	if err != nil {
		return result, err
	}
	if second == nil || second.fingerprint != first.fingerprint || !opts.matches(second) {
		return result, ErrCodexApprovalPromptChanged
	}
	if _, _, err := selectCodexApprovalOption(second, strconv.Itoa(selected.number)); err != nil {
		return result, fmt.Errorf("Codex approval option changed before dispatch: %w", err)
	}

	if p, ok := target.(panePinner); ok {
		if err := AgentForeground(p.PinPane, GateCodex); err != nil {
			return result, err
		}
	}
	result.KeyAttempted = true
	if err := target.SendNamedKey(strconv.Itoa(selected.number)); err != nil {
		return result, fmt.Errorf("send Codex approval key: %w", err)
	}
	result.KeySent = true

	deadline := time.Now().Add(opts.VerifyTimeout)
	cleared := 0
	for {
		current, clearRead, captureErr := readCodexApprovalPrompt(target)
		if captureErr == nil && opts.ExpectedFingerprint == "" {
			if current == nil {
				result.Verified = true
				return result, nil
			}
			if current.fingerprint != first.fingerprint {
				result.Verified = true
				result.NextPromptSeen = true
				return result, nil
			}
		}
		// With ExpectedFingerprint only a full read confirms: two clear reads
		// in a row (no part of an overlay, Codex's composer back), or an
		// answerable request whose request block (header to menu) differs.
		// The same request block shifted on screen (history scrolled, so the
		// whole-capture fingerprint changed) is still the pending request. A
		// partial frame confirms nothing.
		if captureErr != nil {
			cleared = 0
		} else if opts.ExpectedFingerprint != "" {
			switch {
			case clearRead:
				if cleared++; cleared >= 2 {
					result.Verified = true
					return result, nil
				}
			case current == nil:
				// Part of an overlay the parser refuses, or no composer yet:
				// neither clear nor another request.
				cleared = 0
			case current.answerable && codexApprovalRequestKey(current) != codexApprovalRequestKey(first):
				result.Verified = true
				result.NextPromptSeen = true
				return result, nil
			default:
				cleared = 0
			}
		}
		if !time.Now().Before(deadline) {
			return result, fmt.Errorf(
				"approval key %d was sent, but the original Codex prompt did not clear within %s; not retrying automatically",
				selected.number, opts.VerifyTimeout,
			)
		}
		time.Sleep(opts.PollInterval)
	}
}

// matches reports whether prompt is the request ExpectedFingerprint names.
// With no ExpectedFingerprint every prompt matches, as `session approve` has
// always behaved.
func (opts CodexApprovalOptions) matches(prompt *codexApprovalPrompt) bool {
	if opts.ExpectedFingerprint == "" {
		return true
	}
	return prompt.answerable && fingerprintHash(prompt.fingerprint) == opts.ExpectedFingerprint
}

func captureCodexApprovalPrompt(target CodexApprovalTarget) (*codexApprovalPrompt, error) {
	prompt, _, err := readCodexApprovalPrompt(target)
	return prompt, err
}

// readCodexApprovalPrompt captures the pane once. The bool reports that the
// read shows no part of an approval overlay (codexApprovalOverlayVisible) and
// that Codex's live composer is back (codexLiveComposer).
func readCodexApprovalPrompt(target CodexApprovalTarget) (*codexApprovalPrompt, bool, error) {
	raw, err := target.CapturePaneFresh()
	if err != nil {
		return nil, false, fmt.Errorf("capture Codex pane: %w", err)
	}
	content := tmux.StripANSI(raw)
	if prompt := parseCodexApprovalCapture(content); prompt != nil {
		return prompt, false, nil
	}
	return nil, codexApprovalClear(content), nil
}

// codexApprovalClear reports a read with no part of an approval overlay on
// screen and Codex's normal composer visible.
func codexApprovalClear(content string) bool {
	return codexLiveComposer(content) && !codexApprovalOverlayVisible(content)
}

// codexApprovalRequestKey names a request by what Codex draws for it: the
// request text from the header down to the menu and the option labels, with
// all whitespace removed. Where it sits on screen (scrolling, redraw) and how
// it wraps (a resize) do not change it. It only decides whether the verify
// loop sees another request, so two requests that differ only in whitespace
// read as the same pending one, which leaves the answer unconfirmed (safe).
func codexApprovalRequestKey(prompt *codexApprovalPrompt) string {
	var b strings.Builder
	b.WriteString(prompt.request)
	for _, option := range prompt.options {
		b.WriteString(strconv.Itoa(option.number) + "." + option.label)
	}
	return strings.Join(strings.Fields(b.String()), "")
}

// parseCodexApprovalCapture is detectCodexApprovalPrompt plus the request
// text the web card shows (codexApprovalRequest).
func parseCodexApprovalCapture(content string) *codexApprovalPrompt {
	prompt := detectCodexApprovalPrompt(content)
	if prompt != nil {
		prompt.request, prompt.display, prompt.answerable = codexApprovalRequest(strings.Split(content, "\n"), prompt.menuStart, prompt.options)
	}
	return prompt
}

// codexApprovalFooterPattern matches the hint row Codex draws right under the
// menu in some layouts.
var codexApprovalFooterPattern = regexp.MustCompile(`^\s*Press enter to confirm`)

// codexApprovalNumberColumn is the column of every option number in Codex's
// approval menu.
const codexApprovalNumberColumn = 2

// detectCodexApprovalPrompt recognizes only a live numbered approval overlay.
//
// Options come only from Codex's own menu: the contiguous run of non-blank
// lines that holds the selected "› N." row. Codex draws the request (and the
// command text in it) above that run with a blank line between them, so a
// command line shaped like "1. No, cancel" can never join the menu. The run
// must consist solely of option rows numbered 1..n in order with their
// numbers in column 2, exactly one of them selected by a cursor in column 0,
// and nothing but blank lines and the footer below it, plus wrap lines
// indented under a row's label (treated as label text even when they look like
// a row or the footer); anything else (a repeated or skipped number, a
// foreign line, a second cursor) makes the menu ambiguous and the prompt is
// refused (nil), so no key is ever sent to it.
//
// A cursor row ("› N." in column 0) anywhere above the menu also refuses the
// prompt. The fingerprint covers everything from the top of the capture down
// to the last menu row, so two requests that differ anywhere on screen never
// share one.
func detectCodexApprovalPrompt(content string) *codexApprovalPrompt {
	lines := strings.Split(content, "\n")
	start := len(lines) - 40
	if start < 0 {
		start = 0
	}

	selectedLine := -1
	for i := len(lines) - 1; i >= start; i-- {
		match := codexApprovalOptionPattern.FindStringSubmatch(lines[i])
		if match != nil && strings.TrimSpace(match[1]) != "" {
			selectedLine = i
			break
		}
	}
	if selectedLine < 0 {
		return nil
	}

	// The menu run: contiguous non-blank lines around the selected row.
	menuStart := selectedLine
	for menuStart > 0 && strings.TrimSpace(lines[menuStart-1]) != "" {
		menuStart--
	}
	menuEnd := selectedLine
	for menuEnd+1 < len(lines) && strings.TrimSpace(lines[menuEnd+1]) != "" {
		menuEnd++
	}

	var options []codexApprovalOption
	selectedCount := 0
	labelColumn := -1
	lastOptionLine := -1
	for i := menuStart; i <= menuEnd; i++ {
		line := lines[i]
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if labelColumn >= 0 && indent >= labelColumn {
			// Indented under the previous label: a wrap line of that
			// label, whatever it looks like ("3. No", "Press enter ...").
			last := &options[len(options)-1]
			last.label = strings.Join(strings.Fields(last.label+" "+line), " ")
			lastOptionLine = i
			continue
		}
		match := codexApprovalOptionPattern.FindStringSubmatchIndex(line)
		if match == nil {
			if len(options) > 0 && codexApprovalFooterPattern.MatchString(line) {
				// Footer hint directly under the menu; it ends the run.
				break
			}
			return nil
		}
		// Codex draws every row with its number in column 2: the cursor
		// "› " (column 0) or two spaces in front of it ("› 1.", "  2.").
		if utf8.RuneCountInString(line[:match[4]]) != codexApprovalNumberColumn {
			return nil
		}
		if match[2] >= 0 && strings.TrimSpace(line[match[2]:match[3]]) != "" {
			if match[2] != 0 {
				return nil
			}
			selectedCount++
		}
		number, err := strconv.Atoi(line[match[4]:match[5]])
		if err != nil || number != len(options)+1 {
			// Repeated, skipped or out-of-order number: ambiguous.
			return nil
		}
		labelColumn = utf8.RuneCountInString(line[:match[6]])
		label := strings.Join(strings.Fields(line[match[6]:match[7]]), " ")
		options = append(options, codexApprovalOption{number: number, label: label})
		lastOptionLine = i
	}
	// The menu is the bottom of the overlay: below it Codex draws at most
	// blank lines and the footer hint. Anything else means the selected row
	// found above is not the live menu's (for example a menu-shaped block
	// inside a wrapped option label), so refuse.
	for i := lastOptionLine + 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) != "" && !codexApprovalFooterPattern.MatchString(lines[i]) {
			return nil
		}
	}
	if selectedCount != 1 || len(options) < 2 {
		return nil
	}
	hasYes, hasNo := false, false
	for _, option := range options {
		lower := strings.ToLower(option.label)
		hasYes = hasYes || strings.HasPrefix(lower, "yes")
		hasNo = hasNo || strings.HasPrefix(lower, "no")
	}
	if !hasYes || !hasNo {
		return nil
	}

	// A cursor row, or a Codex-style "N. Yes ..." / "N. No ..." row in the
	// number column, above the menu means the block found is not provably
	// Codex's live menu: it can be a menu-shaped block drawn inside a wrapped
	// option label, which always leaves Codex's own earlier rows above it.
	// Refuse. (Other numbered lines, such as a list in the agent's reply, are
	// left alone.)
	for i := 0; i < menuStart; i++ {
		match := codexApprovalOptionPattern.FindStringSubmatchIndex(lines[i])
		if match == nil {
			continue
		}
		if match[2] == 0 {
			return nil
		}
		if utf8.RuneCountInString(lines[i][:match[4]]) == codexApprovalNumberColumn {
			lower := strings.ToLower(lines[i][match[6]:match[7]])
			if strings.HasPrefix(lower, "yes") || strings.HasPrefix(lower, "no") {
				return nil
			}
		}
	}

	// The fingerprint covers the whole capture down to the menu. Codex's
	// header cannot be told apart from command text that copies it, and the
	// capture is only the visible pane, so starting anywhere below line 0
	// could leave command lines out.
	// Lines are kept as drawn (spacing inside a command can change its
	// meaning). Only the cursor is blanked, so moving the highlight between
	// rows does not make the same request look new, and trailing padding is
	// dropped.
	fingerprintLines := make([]string, 0, lastOptionLine+1)
	for i := 0; i <= lastOptionLine; i++ {
		line := lines[i]
		// Only a menu row's cursor is blanked: a "›" in column 0 above the
		// menu is history ("› your message") and stays as drawn.
		if rest, ok := strings.CutPrefix(line, "›"); ok && i >= menuStart {
			line = " " + rest
		}
		fingerprintLines = append(fingerprintLines, strings.TrimRight(line, " \t"))
	}

	return &codexApprovalPrompt{
		fingerprint: strings.Join(fingerprintLines, "\n"),
		options:     options,
		menuStart:   menuStart,
	}
}

// codexApprovalLabelKeywords returns the part of an option label that Codex
// itself wrote. Codex quotes the command (or its prefix) in backticks inside
// some labels, and the quote may be cut or contain backticks of its own, so
// only the text before the first backtick can decide which choice a label
// means. A keyword that appears only after a quote fails closed.
func codexApprovalLabelKeywords(label string) string {
	if first := strings.Index(label, "`"); first >= 0 {
		return label[:first]
	}
	return label
}

func selectCodexApprovalOption(prompt *codexApprovalPrompt, choice string) (codexApprovalOption, string, error) {
	if prompt == nil {
		return codexApprovalOption{}, "", fmt.Errorf("no Codex approval prompt")
	}
	normalized := strings.ToLower(strings.TrimSpace(choice))
	if normalized == "" {
		normalized = "once"
	}

	if number, err := strconv.Atoi(normalized); err == nil {
		if number < 1 || number > 9 {
			return codexApprovalOption{}, normalized, fmt.Errorf(
				"Codex approval option %d cannot be sent as a single keypress", number,
			)
		}
		for _, option := range prompt.options {
			if option.number == number {
				return option, strconv.Itoa(number), nil
			}
		}
		return codexApprovalOption{}, normalized, fmt.Errorf("Codex approval option %d is not displayed", number)
	}

	for _, option := range prompt.options {
		label := strings.ToLower(codexApprovalLabelKeywords(option.label))
		switch normalized {
		case "once":
			if strings.HasPrefix(label, "yes") &&
				(strings.Contains(label, "proceed") || strings.Contains(label, "just this once")) {
				return option, normalized, nil
			}
		case "always", "prefix":
			if strings.HasPrefix(label, "yes") &&
				!strings.Contains(label, "this session") &&
				!strings.Contains(label, "this conversation") &&
				(strings.Contains(label, "don't ask again") || strings.Contains(label, "in the future")) {
				return option, "always", nil
			}
		case "session":
			if strings.HasPrefix(label, "yes") &&
				(strings.Contains(label, "this session") || strings.Contains(label, "this conversation")) {
				return option, normalized, nil
			}
		default:
			return codexApprovalOption{}, normalized, fmt.Errorf(
				"invalid approval choice %q (use once, always, session, or a displayed option number)",
				choice,
			)
		}
	}

	return codexApprovalOption{}, normalized, fmt.Errorf("Codex approval prompt does not offer choice %q", normalized)
}
