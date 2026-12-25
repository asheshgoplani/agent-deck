package session

import (
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

func TestCodexComposerIsBody(t *testing.T) {
	body := conductorRecoveryMessage + " Recovery token: 0a1b2c3d-1798070000."
	const footer = "  lab default · ~/.local/share/agent-deck/\n  conductor/ops\n     ⚠ 2 warnings · f2 to view"
	filled := func(on, off, input string) string {
		return "• done\n\n" + on + "\n\x1b[1m›\x1b[0m" + on + " " + input + "\n\n" + off + footer
	}
	for name, tc := range map[string]struct {
		pane string
		want bool
	}{
		"filled, true colour":               {filled("\x1b[48;2;44;44;44m", "\x1b[49m", body), true},
		"filled, 256 colours":               {filled("\x1b[38;5;7;48;5;236m", "\x1b[39;49m", body), true},
		"filled, colon form":                {filled("\x1b[48:2::44:44:44m", "\x1b[49m", body), true},
		"filled, basic colour":              {filled("\x1b[44m", "\x1b[0m", body), true},
		"filled, bright colour":             {filled("\x1b[104m", "\x1b[m", body), true},
		"filled, other colour below":        {filled("\x1b[48;5;236m", "\x1b[48;5;17m", body), true},
		"filled, one more character":        {filled("\x1b[48;5;236m", "\x1b[49m", body+"x"), false},
		"filled, text like a footer":        {filled("\x1b[48;5;236m", "\x1b[49m", body+"\n\n  mine · too"), false},
		"filled, foreground colour only":    {filled("\x1b[38;5;48m", "\x1b[39m", body+"\n\n  mine"), false},
		"filled, another token":             {filled("\x1b[44m", "\x1b[49m", strings.Replace(body, "0a1b", "0a1c", 1)), false},
		"a sent message, not the box":       {filled("\x1b[44m", "\x1b[49m", body) + "\n\n• working on it", false},
		"no colours, wrapped footer":        {"› " + body + "\n\n" + footer, true},
		"no colours, own text below":        {"› " + body + "\n\n  mine\n\n" + footer, false},
		"no colours, no footer":             {"› " + body, true},
		"no colours, text for a footer":     {"› " + body + "\n\n  mine", false},
		"no colours, model for a footer":    {"› " + body + "\n\n  lab", false},
		"coloured model for a footer":       {"› " + body + "\n\n  \x1b[38;2;246;226;183mlab\x1b[39m", true},
		"the same in 256 colours":           {"› " + body + "\n\n  \x1b[38;5;180mlab\x1b[39m", true},
		"the same in a basic colour":        {"› " + body + "\n\n  \x1b[33mlab\x1b[39m", true},
		"coloured only further on":          {"› " + body + "\n\n  mine \x1b[33mlab\x1b[39m", false},
		"empty status line":                 {"› " + body + "\n\n                    100% context left", true},
		"empty status line, one more row":   {"› " + body + "\n\n  100% context left\n  mine", false},
		"empty status line, own text above": {"› " + body + "\n\n  mine\n\n  100% context left", false},
		"own text about the context":        {"› " + body + "\n\n  about 40% context left in my notes", false},
		"bold is no colour":                 {"› " + body + "\n\n  \x1b[1mmine\x1b[0m", false},
		"own text above a coloured model":   {"› " + body + "\n\n  mine\n\n  \x1b[33mlab\x1b[39m", false},
		"older footer right below":          {"› " + body + "\n  model-x · /work · Context 100% left", true},
		"older footer, own text above":      {"› " + body + "\n  mine\n  model-x · /work · Context 100% left", false},
		"shell with this prompt":            {"› " + body[:60] + "\n" + body[60:], false},
		"no composer":                       {body, false},
		"nothing":                           {"", false},
	} {
		if got := codexComposerIsBody(tc.pane, body); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	// The real captures read the same without their colours.
	for _, box := range []string{"0.167.0-plain", "0.177.1-lined", "0.177.1-filled"} {
		for typed, want := range map[string]bool{"body": true, "body-more": false, "body-line": false, "body-blank-line": false, "before-body": false, "menu": false, "shell-prompt": false} {
			raw := readCodexRecoveryFrame(t, box+"-80x24-"+typed)
			if got := codexComposerIsBody(raw, body); got != want {
				t.Errorf("%s %s: %v, want %v", box, typed, got, want)
			}
			if got := codexComposerIsBody(tmux.StripANSI(raw), body); got != want {
				t.Errorf("%s %s without colours: %v, want %v", box, typed, got, want)
			}
		}
	}
}
