package tmux

import "testing"

// Only a pair of equal lines right around the input is dropped.
func TestCodexPlainComposer_OnlyThePair(t *testing.T) {
	line := "────────────────────"
	for name, tc := range map[string]struct{ in, want string }{
		"pair":                {"a\n" + line + "\n› hi\n  more\n\n  end\n" + line + "\n  foot", "a\n\n› hi\n  more\n\n  end\n\n  foot"},
		"attributes stay":     {"\x1b[2m" + line + "\x1b[0m\n\x1b[1m›\x1b[0m hi\n" + line + "\n  \x1b[2mfoot", "\n\x1b[1m›\x1b[0m hi\n\n  \x1b[2mfoot"},
		"narrow pane":         {"────\n› h\n  i\n────\n  f", "\n› h\n  i\n\n  f"},
		"only above":          {line + "\n› hi\n  foot", line + "\n› hi\n  foot"},
		"only below":          {"a\n› hi\n" + line + "\n  foot", "a\n› hi\n" + line + "\n  foot"},
		"different widths":    {line + "\n› hi\n" + line + "──\n  foot", line + "\n› hi\n" + line + "──\n  foot"},
		"output in between":   {line + "\n› hi\n• done\n" + line + "\n  foot", line + "\n› hi\n• done\n" + line + "\n  foot"},
		"a titled line":       {"── Worked for 3s ──\n› hi\n" + line + "\n  foot", "── Worked for 3s ──\n› hi\n" + line + "\n  foot"},
		"line inside a draft": {line + "\n› hi\n  " + line + "\n" + line + "\n  foot", "\n› hi\n  " + line + "\n\n  foot"},
		"no prompt":           {line + "\n" + line, line + "\n" + line},
	} {
		if got := CodexPlainComposer(tc.in); got != tc.want {
			t.Errorf("%s:\n%q\nwant\n%q", name, got, tc.want)
		}
	}
}
