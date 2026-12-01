package send

import (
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
type CodexApprovalOptions struct {
	VerifyTimeout time.Duration
	PollInterval  time.Duration
}

// CodexApprovalResult describes the option selected and whether the original
// approval overlay was observed disappearing.
type CodexApprovalResult struct {
	Choice         string
	OptionNumber   int
	OptionLabel    string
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
		return result, fmt.Errorf("no active Codex approval prompt found")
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
	if second == nil || second.fingerprint != first.fingerprint {
		return result, fmt.Errorf("Codex approval prompt changed before the key could be sent")
	}
	if _, _, err := selectCodexApprovalOption(second, strconv.Itoa(selected.number)); err != nil {
		return result, fmt.Errorf("Codex approval option changed before dispatch: %w", err)
	}

	if err := target.SendNamedKey(strconv.Itoa(selected.number)); err != nil {
		return result, fmt.Errorf("send Codex approval key: %w", err)
	}
	result.KeySent = true

	deadline := time.Now().Add(opts.VerifyTimeout)
	for {
		current, captureErr := captureCodexApprovalPrompt(target)
		if captureErr == nil {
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
		if !time.Now().Before(deadline) {
			return result, fmt.Errorf(
				"approval key %d was sent, but the original Codex prompt did not clear within %s; not retrying automatically",
				selected.number, opts.VerifyTimeout,
			)
		}
		time.Sleep(opts.PollInterval)
	}
}

func captureCodexApprovalPrompt(target CodexApprovalTarget) (*codexApprovalPrompt, error) {
	raw, err := target.CapturePaneFresh()
	if err != nil {
		return nil, fmt.Errorf("capture Codex pane: %w", err)
	}
	return detectCodexApprovalPrompt(tmux.StripANSI(raw)), nil
}

// codexApprovalHeaderPattern matches the first line of a Codex approval
// overlay ("Would you like to run the following command?", "... make the
// following edits?", "Do you want to approve network access ...?").
var codexApprovalHeaderPattern = regexp.MustCompile(`^\s*(Would you like to|Do you want to)\b`)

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
// The fingerprint covers the whole request: from the topmost header-shaped
// line (or the top of the capture when a long request has pushed the header
// off screen)
// down to the last menu row. Two requests that differ anywhere in their
// command text therefore never share a fingerprint.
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

	// The request block starts at the topmost header-shaped line above the
	// menu, or at the top of the capture when none is visible. Command text
	// sits below Codex's own header, so a command line shaped like a header
	// can only move the start up, never cut the command out.
	requestStart := 0
	for i := menuStart - 1; i >= 0; i-- {
		if codexApprovalHeaderPattern.MatchString(lines[i]) {
			requestStart = i
		}
	}
	var fingerprintLines []string
	for i := requestStart; i <= lastOptionLine; i++ {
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
