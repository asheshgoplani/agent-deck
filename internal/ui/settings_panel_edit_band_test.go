package ui

import (
	"strconv"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
)

// sgrColours is the foreground and background an SGR stream has set, each
// as the parameter text that set it ("" for the terminal default).
type sgrColours struct{ fg, bg string }

// applySGR updates c with the parameters of one "\x1b[...m" sequence.
func (c *sgrColours) applySGR(params string) {
	ps := strings.Split(params, ";")
	for i := 0; i < len(ps); i++ {
		n, err := strconv.Atoi(ps[i])
		if err != nil && ps[i] != "" {
			continue
		}
		switch {
		case ps[i] == "" || n == 0:
			c.fg, c.bg = "", ""
		case n == 38 || n == 48:
			// 38;5;n / 48;5;n or 38;2;r;g;b / 48;2;r;g;b
			end := i + 3
			if i+1 < len(ps) && ps[i+1] == "2" {
				end = i + 5
			}
			if end > len(ps) {
				end = len(ps)
			}
			if n == 38 {
				c.fg = strings.Join(ps[i:end], ";")
			} else {
				c.bg = strings.Join(ps[i:end], ";")
			}
			i = end - 1
		case n == 39:
			c.fg = ""
		case n == 49:
			c.bg = ""
		case (n >= 30 && n <= 37) || (n >= 90 && n <= 97):
			c.fg = ps[i]
		case (n >= 40 && n <= 47) || (n >= 100 && n <= 107):
			c.bg = ps[i]
		}
	}
}

// coloursAtLastRune returns the colours active where the last r is drawn in
// the rendered line.
func coloursAtLastRune(line string, r rune) (sgrColours, bool) {
	var cur, at sgrColours
	found := false
	for i := 0; i < len(line); {
		if strings.HasPrefix(line[i:], "\x1b[") {
			j := i + 2
			for j < len(line) && (line[j] < 0x40 || line[j] > 0x7e) {
				j++
			}
			if j < len(line) && line[j] == 'm' {
				cur.applySGR(line[i+2 : j])
			}
			i = j + 1
			continue
		}
		c := []rune(line[i:])[0]
		if c == r {
			at, found = cur, true
		}
		i += len(string(c))
	}
	return at, found
}

// TestSettingsPanel_TextEdit_RowKeepsBand checks, in colour and in both
// themes, that the Config directory row being edited keeps its highlight
// band and text colour after the cursor: the cursor's own reset used to end
// the band there, leaving the rest of the value and the closing ']' on the
// terminal default.
func TestSettingsPanel_TextEdit_RowKeepsBand(t *testing.T) {
	oldProfile := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() {
		lipgloss.SetColorProfile(oldProfile)
		InitTheme("dark")
	})

	const value = "/home/u/conf"
	cases := []struct {
		theme string
		pos   int // -1 = cursor at end
		probe rune
	}{
		{"dark", -1, ']'},
		{"dark", 3, ']'},
		{"dark", 3, 'f'},
		{"light", -1, ']'},
		{"light", 3, ']'},
		{"light", 3, 'f'},
	}
	for _, c := range cases {
		name := c.theme + "/cursor " + strconv.Itoa(c.pos) + "/" + string(c.probe)
		t.Run(name, func(t *testing.T) {
			InitTheme(c.theme)
			panel := startClaudeConfigDirEdit(t, value)
			if c.pos >= 0 {
				panel.textInput.SetCursor(c.pos)
			}
			var row string
			for _, line := range strings.Split(panel.View(), "\n") {
				if strings.Contains(ansi.Strip(line), "Config directory") {
					row = line
					break
				}
			}
			if row == "" {
				t.Fatal("no Config directory row in the view")
			}
			// Probe the text inside the row only: the dialog border and
			// padding after it are drawn by the box, not the band.
			if k := strings.LastIndex(row, "]"); k >= 0 {
				row = row[:k+1]
			}
			got, ok := coloursAtLastRune(row, c.probe)
			if !ok {
				t.Fatalf("%q not drawn in row %q", c.probe, ansi.Strip(row))
			}
			wantBg := termenv.TrueColor.Color(string(ColorSurface)).Sequence(true)
			wantFg := termenv.TrueColor.Color(string(ColorText)).Sequence(false)
			if got.bg != wantBg {
				t.Errorf("background at %q = %q, want band %q; row %q", c.probe, got.bg, wantBg, row)
			}
			if got.fg != wantFg {
				t.Errorf("text colour at %q = %q, want %q; row %q", c.probe, got.fg, wantFg, row)
			}
		})
	}
}
