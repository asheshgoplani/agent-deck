package send

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Codex 0.177.1 shades its composer when the terminal tells it the
// background colour. When nothing answers, as in a tmux session nobody is
// attached to, it draws a line above and below the composer instead. Real
// captures of the same states in both looks must read the same everywhere.
func TestCodexComposer_LinedLookReadsLikeTheShadedOne(t *testing.T) {
	type reading struct {
		AtInput, Live, Ready, Menu, Running, DraftSeen bool
		Draft, Input, Composer                         string
	}
	read := func(name string) reading {
		data, err := os.ReadFile(filepath.Join("testdata", "codex-0.177.1", name+".ansi"))
		if err != nil {
			t.Fatal(err)
		}
		raw := string(data)
		content := tmux.StripANSI(raw)
		var r reading
		r.AtInput = ComposerAtInput(GateCodex, content)
		r.Live = codexLiveComposer(content)
		r.Ready = codexComposerReady(content)
		r.Menu = tmux.CodexMenuOpen(content)
		r.Running = tmux.CodexTurnRunning(content)
		r.Draft, r.DraftSeen = CodexComposerDraft(raw, tmux.StripANSI)
		r.Input, _ = CodexComposerInput(raw, tmux.StripANSI)
		if cells := codexCells(content); len(cells) > 0 {
			r.Composer = cells[len(cells)-1].text
		}
		return r
	}
	for _, tc := range []struct {
		state            string
		atInput, running bool
		input            string
	}{
		{state: "fresh", atInput: true},
		{state: "draft", atInput: true, input: "a short draft"},
		// Someone else's draft with a blank line in it is taken for a picker,
		// in either look.
		{state: "multiline"},
		{state: "idle", atInput: true},
		{state: "slash", atInput: true, input: "/mo"},
		{state: "narrow", atInput: true},
		{state: "permission"},
		{state: "busy", atInput: true, running: true},
		{state: "busy-draft", atInput: true, running: true, input: "typed while busy"},
		{state: "busy-queued", atInput: true, running: true},
	} {
		t.Run(tc.state, func(t *testing.T) {
			shaded, lined := read("shaded-"+tc.state), read("lined-"+tc.state)
			if !reflect.DeepEqual(shaded, lined) {
				t.Errorf("the looks read differently:\nshaded %+v\nlined  %+v", shaded, lined)
			}
			if lined.AtInput != tc.atInput || lined.Running != tc.running {
				t.Errorf("at input %v, running %v; want %v, %v", lined.AtInput, lined.Running, tc.atInput, tc.running)
			}
			if tc.atInput && lined.Input != tc.input {
				t.Errorf("input %q, want %q", lined.Input, tc.input)
			}
		})
	}
}

// A whole send, paste and Enter, on real captures of a narrow pane where the
// text wraps: the gate must know its own text again under the line.
func TestCodexComposer_NarrowPaneSends(t *testing.T) {
	const msg = "msg four delta that is long enough to wrap on a narrow pane for sure"
	for _, look := range []string{"shaded", "lined"} {
		frame := func(in string) string {
			name := look + "-narrow"
			if in != "" {
				name += "-draft"
			}
			data, err := os.ReadFile(filepath.Join("testdata", "codex-0.177.1", name+".ansi"))
			if err != nil {
				t.Fatal(err)
			}
			return tmux.StripANSI(string(data))
		}
		typed, enters, err := r3Submit(t, r3Family{name: look, family: GateCodex, frame: frame}, frame, msg)
		if err != nil || typed != 1 || enters != 1 {
			t.Errorf("%s: typed=%d enters=%d err=%v, want one paste and one Enter", look, typed, enters, err)
		}
	}
}

// Lines that are not the composer's own pair change nothing.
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
		if got := tmux.CodexPlainComposer(tc.in); got != tc.want {
			t.Errorf("%s:\n%q\nwant\n%q", name, got, tc.want)
		}
	}
	// A question between two lines is still a question.
	ask := "Would you like to run the following command?\n" + line + "\n› 1. Yes, proceed (y)\n  2. No (esc)\n" + line + "\n  Press enter to confirm or esc to cancel\n"
	if ComposerAtInput(GateCodex, ask) {
		t.Error("a permission question between lines read as the composer")
	}
}
