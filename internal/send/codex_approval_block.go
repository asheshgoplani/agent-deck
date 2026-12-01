package send

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
)

// codexApprovalHeaders are the first lines Codex draws for an approval
// request (Codex 0.167, cmd/agent-deck/testdata/issue3085/terra-approval.txt).
// A request with any other header is not read, and is answered in the terminal.
var codexApprovalHeaders = map[string]bool{
	"Would you like to run the following command?": true,
	"Would you like to make the following edits?":  true,
}

// codexApprovalBlock is a strict read of one approval request: the lines from
// its header down to the option menu, and the menu itself.
type codexApprovalBlock struct {
	fingerprint string
	question    string
	options     []codexApprovalOption
}

// parseCodexApprovalBlock reads the request whose option menu holds the
// selected "› N." row. The menu is the run of non-blank lines around that row
// (option rows and their wrapped continuation lines, up to the "Press enter"
// footer). Its numbers must be 1..n in order, with a yes and a no option. The
// request runs from the one header line above the menu down to the menu. It
// returns nil when any of this does not hold, including when a header line
// appears more than once, so a command whose text looks like a header or like
// options is never read as one.
func parseCodexApprovalBlock(content string) *codexApprovalBlock {
	lines := strings.Split(content, "\n")
	blank := func(i int) bool { return strings.TrimSpace(lines[i]) == "" }

	selected := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if match := codexApprovalOptionPattern.FindStringSubmatch(lines[i]); match != nil && strings.TrimSpace(match[1]) != "" {
			selected = i
			break
		}
	}
	if selected < 0 {
		return nil
	}
	start := selected
	for start > 0 && !blank(start-1) {
		start--
	}
	end := selected
	for end+1 < len(lines) && !blank(end+1) && !strings.HasPrefix(strings.TrimSpace(lines[end+1]), "Press ") {
		end++
	}
	menu := start
	for menu < selected && codexApprovalOptionPattern.FindStringSubmatch(lines[menu]) == nil {
		menu++
	}

	var options []codexApprovalOption
	for i := menu; i <= end; i++ {
		match := codexApprovalOptionPattern.FindStringSubmatch(lines[i])
		if match == nil {
			options[len(options)-1].label += " " + strings.TrimSpace(lines[i])
			continue
		}
		if match[2] != strconv.Itoa(len(options)+1) {
			return nil
		}
		options = append(options, codexApprovalOption{number: len(options) + 1, label: match[3]})
	}
	hasYes, hasNo := false, false
	for _, option := range options {
		lower := strings.ToLower(option.label)
		hasYes = hasYes || strings.HasPrefix(lower, "yes")
		hasNo = hasNo || strings.HasPrefix(lower, "no")
	}
	if len(options) < 2 || !hasYes || !hasNo {
		return nil
	}

	header := -1
	for i := 0; i < menu; i++ {
		if codexApprovalHeaders[strings.TrimSpace(lines[i])] {
			if header >= 0 {
				return nil
			}
			header = i
		}
	}
	if header < 0 {
		return nil
	}

	// The fingerprint keeps every character of the request, inner spacing
	// included. Only the overlay's shared indent, trailing padding and the
	// "›" highlight (which moves with the arrow keys) are left out.
	block := make([]string, 0, end-header+1)
	for _, line := range lines[header : end+1] {
		block = append(block, unhighlight(line))
	}
	return &codexApprovalBlock{
		fingerprint: fingerprintHash(dedent(block)),
		question:    dedent(lines[header:menu]),
		options:     options,
	}
}

// codexApprovalOverlayVisible reports whether any part of an approval overlay
// is on screen: a header line, a selected "› N." row, or a numbered "Yes..." or
// "No..." option row. An ordinary numbered list in the chat is not a menu row.
func codexApprovalOverlayVisible(content string) bool {
	for _, line := range strings.Split(content, "\n") {
		if codexApprovalHeaders[strings.TrimSpace(line)] {
			return true
		}
		match := codexApprovalOptionPattern.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		label := strings.ToLower(match[3])
		if strings.TrimSpace(match[1]) != "" || strings.HasPrefix(label, "yes") || strings.HasPrefix(label, "no") {
			return true
		}
	}
	return false
}

// unhighlight draws the selected "› N." row as the other rows are drawn.
func unhighlight(line string) string {
	rest := strings.TrimLeft(line, " ")
	if strings.HasPrefix(rest, "›") {
		return line[:len(line)-len(rest)] + " " + strings.TrimPrefix(rest, "›")
	}
	return line
}

func fingerprintHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// dedent drops trailing spaces, the blank lines at both ends and the indent
// every line shares, keeping a command's own indentation.
func dedent(lines []string) string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		out = append(out, strings.TrimRight(line, " \t"))
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	for len(out) > 0 && out[0] == "" {
		out = out[1:]
	}
	indent := -1
	for _, line := range out {
		if line == "" {
			continue
		}
		if n := len(line) - len(strings.TrimLeft(line, " ")); indent < 0 || n < indent {
			indent = n
		}
	}
	for i, line := range out {
		if len(line) >= indent && indent > 0 {
			out[i] = line[indent:]
		}
	}
	return strings.Join(out, "\n")
}
