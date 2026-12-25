package send

import (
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
// three widths, on rows that belong to nothing else.
func openCodeDialog(screen string) bool {
	return tmux.OpenCodeDialogOpen(tmux.StripANSI(screen)) || panelOverPane(screen, []int{60, 88, 116})
}

// panelRows is how many rows in a row make a panel. The smallest dialog
// recorded has 8.
const panelRows = 4

// panelOverPane reports at least panelRows rows below each other that hold a
// run of one background colour, of one of widths columns, at the same place.
// A run right after a "┃" is a message or the input box, not a panel.
func panelOverPane(raw string, widths []int) bool {
	background := ""
	count := map[int]int{} // first column and width of a run -> rows so far
	for _, line := range strings.Split(raw, "\n") {
		var runs [][2]int
		runs, background = backgroundRuns(line, background)
		next := map[int]int{}
		for _, run := range runs {
			if slices.Contains(widths, run[1]) {
				key := run[0]*1000 + run[1]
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

// backgroundRuns returns the runs {first column, width} of a captured row that
// have a background colour and do not follow a "┃". The colour carries over
// from row to row, as tmux writes it.
func backgroundRuns(line, background string) ([][2]int, string) {
	var runs [][2]int
	column, start := 0, 0
	run := background // the colour of the run being read
	afterSide, side := false, false
	end := func() {
		if run != "" && column > start && !afterSide {
			runs = append(runs, [2]int{start, column - start})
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
		// Compared at the next character: a reset and the same colour again
		// is no change.
		if background != run {
			end()
			run, start, afterSide = background, column, side
		}
		r, size := utf8.DecodeRuneInString(line)
		line = line[size:]
		column += runewidth.RuneWidth(r)
		side = r == '┃'
	}
	end()
	return runs, background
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
