package send

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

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
// ExpectedFingerprint, when set to a CodexApprovalPrompt.Fingerprint, makes
// ApproveCodexPrompt send nothing unless both reads before the key show a
// complete approval request (header to options) with that fingerprint.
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
// Answerable is true only when the whole request, from Codex's header line
// down to a well-formed option menu, was read. Otherwise Question and Options
// are empty and the prompt must be answered in the terminal. Fingerprint
// names the whole request when Answerable, else the detector's overlay text.
type CodexApprovalPrompt struct {
	Answerable  bool
	Fingerprint string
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
// It returns nil when no live approval overlay is showing.
func InspectCodexApprovalPrompt(target CodexApprovalTarget) (*CodexApprovalPrompt, error) {
	if target == nil {
		return nil, fmt.Errorf("approval target is nil")
	}
	prompt, err := captureCodexApprovalPrompt(target)
	if err != nil || prompt == nil {
		return nil, err
	}
	if prompt.block == nil {
		return &CodexApprovalPrompt{Fingerprint: fingerprintHash(prompt.fingerprint)}, nil
	}
	out := &CodexApprovalPrompt{Answerable: true, Fingerprint: prompt.block.fingerprint, Question: prompt.block.question}
	for _, option := range prompt.block.options {
		out.Options = append(out.Options, CodexApprovalPromptOption{Number: option.number, Label: option.label})
	}
	return out, nil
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
	// block is the strict read of the same capture, used only when a caller
	// passes ExpectedFingerprint.
	block *codexApprovalBlock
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

	selected, normalizedChoice, err := selectCodexApprovalOption(opts.menu(first), choice)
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
	if _, _, err := selectCodexApprovalOption(opts.menu(second), strconv.Itoa(selected.number)); err != nil {
		return result, fmt.Errorf("Codex approval option changed before dispatch: %w", err)
	}

	result.KeyAttempted = true
	if err := target.SendNamedKey(strconv.Itoa(selected.number)); err != nil {
		return result, fmt.Errorf("send Codex approval key: %w", err)
	}
	result.KeySent = true

	deadline := time.Now().Add(opts.VerifyTimeout)
	cleared := 0
	for {
		current, overlay, captureErr := readCodexApprovalPrompt(target)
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
		// With ExpectedFingerprint only a full read confirms: two reads in a
		// row with no part of an overlay on screen (no header, no menu row),
		// or a complete request with another fingerprint. A partial frame
		// confirms nothing.
		if captureErr != nil {
			cleared = 0
		} else if opts.ExpectedFingerprint != "" {
			switch {
			case current == nil && !overlay:
				if cleared++; cleared >= 2 {
					result.Verified = true
					return result, nil
				}
			case current.block != nil && current.block.fingerprint != opts.ExpectedFingerprint:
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
	return prompt.block != nil && prompt.block.fingerprint == opts.ExpectedFingerprint
}

// menu is the option menu a choice is taken from: the strict menu of the full
// request when ExpectedFingerprint is set (matches has already checked that
// the block exists), else the detector's options as `session approve` uses.
func (opts CodexApprovalOptions) menu(prompt *codexApprovalPrompt) *codexApprovalPrompt {
	if opts.ExpectedFingerprint == "" {
		return prompt
	}
	return &codexApprovalPrompt{fingerprint: prompt.fingerprint, options: prompt.block.options}
}

func captureCodexApprovalPrompt(target CodexApprovalTarget) (*codexApprovalPrompt, error) {
	prompt, _, err := readCodexApprovalPrompt(target)
	return prompt, err
}

// readCodexApprovalPrompt captures the pane once. overlay reports whether any
// part of an approval overlay is on screen (see codexApprovalOverlayVisible),
// even when the prompt itself cannot be detected.
func readCodexApprovalPrompt(target CodexApprovalTarget) (*codexApprovalPrompt, bool, error) {
	raw, err := target.CapturePaneFresh()
	if err != nil {
		return nil, false, fmt.Errorf("capture Codex pane: %w", err)
	}
	content := tmux.StripANSI(raw)
	prompt := detectCodexApprovalPrompt(content)
	if prompt != nil {
		prompt.block = parseCodexApprovalBlock(content)
	}
	return prompt, prompt != nil || codexApprovalOverlayVisible(content), nil
}

// detectCodexApprovalPrompt recognizes only a live numbered approval overlay.
// Requiring a selected "› N." row plus both affirmative and negative options
// avoids confusing the ordinary "›" composer or stale approval history for a
// current decision gate.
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

	blockStart := selectedLine - 12
	if blockStart < start {
		blockStart = start
	}
	blockEnd := selectedLine + 16
	if blockEnd >= len(lines) {
		blockEnd = len(lines) - 1
	}

	var options []codexApprovalOption
	hasYes := false
	hasNo := false
	firstOptionLine := -1
	lastOptionLine := selectedLine
	for i := blockStart; i <= blockEnd; i++ {
		match := codexApprovalOptionPattern.FindStringSubmatch(lines[i])
		if match == nil {
			continue
		}
		number, err := strconv.Atoi(match[2])
		if err != nil {
			continue
		}
		label := strings.Join(strings.Fields(match[3]), " ")
		lower := strings.ToLower(label)
		hasYes = hasYes || strings.HasPrefix(lower, "yes")
		hasNo = hasNo || strings.HasPrefix(lower, "no")
		options = append(options, codexApprovalOption{number: number, label: label})
		if firstOptionLine < 0 {
			firstOptionLine = i
		}
		lastOptionLine = i
	}
	if len(options) < 2 || !hasYes || !hasNo {
		return nil
	}

	// Include the stable request context above the menu, not just its generic
	// option labels, so a queued second approval is recognized as a new prompt.
	contextStart := firstOptionLine - 12
	if contextStart < start {
		contextStart = start
	}
	var fingerprintLines []string
	for i := contextStart; i <= lastOptionLine; i++ {
		line := strings.TrimSpace(lines[i])
		line = strings.TrimSpace(strings.TrimPrefix(line, "›"))
		normalized := strings.Join(strings.Fields(line), " ")
		if normalized != "" {
			fingerprintLines = append(fingerprintLines, normalized)
		}
	}

	return &codexApprovalPrompt{
		fingerprint: strings.Join(fingerprintLines, "\n"),
		options:     options,
	}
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
		label := strings.ToLower(option.label)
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
