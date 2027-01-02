package send

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

var (
	// antigravityPasteMarker is a composer row holding only a folded paste; $1
	// is its size.
	antigravityPasteMarker = regexp.MustCompile(`^\[Pasted text #\d+ (\+\d+ lines|\d+ chars)\]$`)
	// antigravityStatusOnly is a footer of one right-aligned status row.
	antigravityStatusOnly = regexp.MustCompile(`^[ \t]{8,}[^ \t\n][^\n]*$`)
	// Only the lower border can have a usage indicator.
	antigravityTopRule = regexp.MustCompile(`^[ \t]*─{5,}[ \t]*$`)
)

// antigravityComposer splits a pane at its bottom two rules: the text (without
// ">") of the composer's first row, the non-blank rows under it and those under
// the frame. ok is false when that row has no ">".
func antigravityComposer(lines []string) (first string, rest []string, below string, ok bool) {
	bottom := len(lines)
	for i := len(lines) - 1; i >= 0; i-- {
		if bottom == len(lines) {
			if tmux.IsAntigravityBottomRule(lines[i]) {
				bottom = i
			}
			continue
		}
		if !antigravityTopRule.MatchString(lines[i]) {
			continue
		}
		if first, ok := strings.CutPrefix(strings.TrimSpace(lines[i+1]), ">"); ok {
			return strings.TrimSpace(first), nonBlank(lines[i+2 : bottom]), strings.Join(lines[bottom+1:], "\n"), true
		}
		break
	}
	return "", nil, "", false
}

// antigravityFolds is what Antigravity 1.6.3 calls a paste of text it folds:
// its lines, without a last line break, or its characters.
func antigravityFolds(text string) []string {
	return []string{
		fmt.Sprintf("+%d lines", strings.Count(strings.TrimSuffix(text, "\n"), "\n")+1),
		fmt.Sprintf("%d chars", utf8.RuneCountInString(text)),
	}
}

// antigravityTextWaiting reports an idle Antigravity whose composer already
// holds text, a person's draft or a message that got no Enter: only the
// right-aligned status is left under it. It words a refusal, nothing more.
func antigravityTextWaiting(lines []string) bool {
	first, _, below, ok := antigravityComposer(lines)
	return ok && first != "" && antigravityStatusOnly.MatchString(below)
}

// antigravityDraftFooter reads the composer of an idle Antigravity after we
// typed: "? for shortcuts" is gone while it holds text, and only the
// right-aligned status is left (captured from agy 1.6.1 and 1.6.3). That is
// little to go by, so whole is true only when that status ended the footer
// before we typed, and only over our whole message and nothing else, or over
// the marker a long paste folds into. A draft of someone else in the same box
// is neither. start reports that the box still shows only the start of our
// message: Antigravity draws a paste row by row.
//
// The marker names the size of the paste, and only the size of our message is
// ours: one of the same size by someone else at the same instant cannot be
// told apart.
func antigravityDraftFooter(lines []string, own *ownText) (whole, start bool) {
	if own == nil || own.want == "" || own.footer == "" {
		return false, false
	}
	first, rest, below, ok := antigravityComposer(lines)
	status := strings.TrimSpace(below)
	if !ok || status == "" || !strings.HasSuffix(own.footer, " "+status) {
		return false, false
	}
	shown := squash(first + strings.Join(rest, ""))
	if shown == own.want {
		return true, false
	}
	if m := antigravityPasteMarker.FindStringSubmatch(first); m != nil && len(rest) == 0 {
		return slices.Contains(antigravityFolds(own.text), m[1]), false
	}
	return false, strings.HasPrefix(own.want, shown)
}
