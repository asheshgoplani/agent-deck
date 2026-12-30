package tmux

import (
	"errors"
	"fmt"
	"regexp"
)

// GuardClaude returns a private copy for one send. Its captures and submission
// run sequentially, so another reader cannot overwrite the last observation.
func (p PinnedPane) GuardClaude() *PinnedPane {
	p.mark = ""
	return &p
}

var ErrClaudeChanged = errors.New("Claude input changed or tmux cannot verify the pane")

// C/r returns the first matching row. Check both the hint and the
// nonbreaking-space prompt at their captured positions. Transcript turns
// use an ordinary space. A live question can leave the whole editor in place,
// so check its controls separately, anywhere in the visible pane.
const claudeMark = "#{pane_id}/#{pane_width}/#{pane_height}/#{pane_in_mode}/#{C/r:^}/" +
	"#{C/r:^ +ctrl[+]g to edit in }/#{C/r:^❯\u00a0}/" +
	"#{C/ri:^ *[·*✢✳✶✻✽] +.*(…|[.][.][.])|waiting for permission|(esc|ctrl[+]c) to interrupt|^ *Claude has a (question|suggestion)|^ *Ask · |send or clear your message|^ *❯ +[0-9]+[.)]|^ +❯[ \u00a0]|(^ *| · )(enter to (select|confirm)|esc (to )?cancel|↵ confirm|↑↓ select|↑/↓ to (navigate|select))}/" +
	// macOS may miss a regex match when the row ends in a nonbreaking space.
	"#{C:Claude has a question}/#{C:Claude has a suggestion}"

var numericPaneID = regexp.MustCompile(`^%[0-9]+$`)

// ExpectClaudeEditor records the geometry of the approved editor. Only
// integers and the verified pane id go into tmux, never message text.
func (p *PinnedPane) ExpectClaudeEditor(width, height, hint int) {
	p.mark = ""
	if hint > 0 {
		p.mark = fmt.Sprintf("%s/%d/%d/0/1/%d/%d/0/0/0", p.id, width, height, hint, hint+2)
	}
}
