package send

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/mattn/go-runewidth"
)

// openCodeDialog reports a dialog of OpenCode over its pane: by the close label
// in its head, or, where the capture has colours, by its panel, which every
// dialog of OpenCode has, whatever it says: one background colour over one of
// three widths, in the middle of the window.
func openCodeDialog(screen string) bool {
	return tmux.OpenCodeDialogOpen(tmux.StripANSI(screen)) || panelOverPane(screen, []int{60, 88, 116})
}

// panelRows is how many rows in a row make a panel. The smallest dialog
// recorded has 8.
const panelRows = 4

// panelOverPane reports at least panelRows rows below each other that hold a
// run of one background colour, of one of widths columns, at the same place in
// the middle of the pane. A run at or right after a "┃" is a message, a
// coloured diff or the input box, not a panel.
func panelOverPane(raw string, widths []int) bool {
	background, pane := "", 0
	var rows [][]colourRun
	for _, line := range strings.Split(raw, "\n") {
		var runs []colourRun
		var columns int
		runs, background, columns = backgroundRuns(line, background)
		rows, pane = append(rows, runs), max(pane, columns)
	}
	count := map[[2]int]int{} // first column and width of a run -> rows so far
	for _, runs := range rows {
		next := map[[2]int]int{}
		for i, run := range runs {
			if slices.Contains(widths, run.width) && !run.side && run.centred(pane, runs[:i]) {
				key := [2]int{run.start, run.width}
				next[key] = count[key] + 1
				if next[key] >= panelRows {
					return true
				}
			}
		}
		count = next
	}
	return false
}

// colourRun is a run of one background colour in a captured row.
type colourRun struct {
	start, width int
	before       string // the row's text left of it
	side         bool   // it starts at or right after a "┃"
}

// diffGutter is the row of a diff left of its text: the line number and sign.
var diffGutter = regexp.MustCompile(`┃ +\d+ [ +-] ?$`)

// centred reports whether r can be a dialog, which OpenCode draws in the middle
// of the window; the columns of a diff are not. pane is the last column with
// something in it: at rest up to 2 less than the window, or 23 beside
// OpenCode's side panel. left is the runs left of r.
func (r colourRun) centred(pane int, left []colourRun) bool {
	window := 2*r.start + r.width // if r is in the middle
	switch {
	case window < pane-1:
		return false
	case window <= pane+4:
		return true
	case diffGutter.MatchString(r.before) && r.start+r.width >= pane:
		return false
	}
	return !slices.ContainsFunc(left, func(l colourRun) bool { // two halves, side by side
		return l.width >= r.width-1 && l.width <= r.width+1
	})
}

// backgroundRuns returns the runs of a captured row that have a background
// colour, that colour at the row's end, and the row's width. The colour
// carries over from row to row, as tmux writes it.
func backgroundRuns(line, background string) (runs []colourRun, after string, columns int) {
	var text strings.Builder
	start, before := 0, ""
	run := background // the colour of the run being read
	afterSide, side := false, false
	end := func() {
		if run != "" && columns > start {
			runs = append(runs, colourRun{start: start, width: columns - start, before: before, side: afterSide})
		}
	}
	for line != "" {
		if rest, ok := strings.CutPrefix(line, "\x1b["); ok {
			stop := strings.IndexFunc(rest, func(r rune) bool { return r >= '@' && r <= '~' })
			if stop < 0 {
				break
			}
			if rest[stop] == 'm' {
				background = backgroundAfter(rest[:stop], background)
			}
			line = rest[stop+1:]
			continue
		}
		r, size := utf8.DecodeRuneInString(line)
		// Compared at the next character: a reset and the same colour again
		// is no change.
		if background != run || columns == 0 {
			end()
			run, start, before, afterSide = background, columns, text.String(), side || r == '┃'
		}
		line = line[size:]
		columns += runewidth.RuneWidth(r)
		text.WriteRune(r)
		side = r == '┃'
	}
	end()
	return runs, background, columns
}

// backgroundAfter is the background colour after one SGR sequence; "" is the
// terminal's own.
func backgroundAfter(sgr, background string) string {
	codes := strings.Split(sgr, ";")
	for i := 0; i < len(codes); i++ {
		n, _ := strconv.Atoi(codes[i])
		switch {
		case n == 0 || n == 49:
			background = ""
		case n == 38 || n == 48:
			size := 1
			if i+1 < len(codes) {
				size = map[string]int{"5": 3, "2": 5}[codes[i+1]]
			}
			last := min(len(codes), i+max(size, 1))
			if n == 48 {
				background = strings.Join(codes[i:last], ";")
			}
			i = last - 1
		case n >= 40 && n <= 47 || n >= 100 && n <= 107:
			background = codes[i]
		}
	}
	return background
}
