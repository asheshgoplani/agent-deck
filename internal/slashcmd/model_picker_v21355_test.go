package slashcmd

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// v21355Claude reproduces the exact Claude Code v2.1.355 /model picker and
// transcript ANSI formatting captured from a live throwaway session:
//   - picker left column holds family-only labels ("Opus", "Fable", "Sonnet", "Haiku")
//     while the resolved version sits in the right-hand description column
//   - confirmation lines use U+00A0 after "⎿ " and colorize the versioned model name
//   - narrow panes wrap the confirmation line onto an indented continuation line
type v21355Claude struct {
	composer   string
	transcript []string
	picker     bool
	pickerSel  int
	model      string
	cached     bool
	pending    string
	keys       []string

	// Test overrides for failure-mode checks.
	forceEchoLine  string
	forceEchoLines []string
	wrapWidth      int
	saveAsDefault  bool
	noPicker       bool // Enter clears composer without opening the picker
	delayPicker    int  // frames after Enter before picker renders
	delayLeft      int
	pendingPicker  bool
	activeIdx      int // which picker entry shows the ✔ tick
	// delayResult delays rendering the new /model echo + result after 's' by
	// this many frames (and skips echoing /model on Enter), leaving an older
	// /model result on screen during the intermediate frame(s).
	delayResult      int
	delayResultLeft  int
	pendingResult    *v21355Entry
	neverDrawResult  bool // after 's', close picker and never draw a new result
	mutateBannerLine bool // mutate an unrelated transcript line on delayed frame
	extraEntries     []v21355Entry
}

func (c *v21355Claude) entries() []v21355Entry {
	if len(c.extraEntries) == 0 {
		return v21355Entries
	}
	out := make([]v21355Entry, 0, len(v21355Entries)+len(c.extraEntries))
	out = append(out, v21355Entries...)
	return append(out, c.extraEntries...)
}

type v21355Entry struct {
	label   string
	version string
	desc    string
}

var v21355Entries = []v21355Entry{
	{"Default (recommended)", "Opus 5.6 (default)", "Use the default model (currently Opus 5.6) · $4/$20 per Mtok"},
	{"Opus", "Opus 5.6", "Opus 5.6 · For complex work and everyday tasks · $4/$20 per Mtok"},
	{"Fable", "Fable 5.2", "Fable 5.2 · For your toughest challenges · $8/$40 per Mtok"},
	{"Sonnet", "Sonnet 5.6", "Sonnet 5.6 · Most efficient for simpler tasks · $2/$10 per Mtok"},
	{"Haiku", "Haiku 5.5", "Haiku 5.5 · Fastest for quick answers · $0.10/$0.50 per Mtok ($0.50/$2.50 for prompts"},
}

func newV21355Claude() *v21355Claude {
	return &v21355Claude{model: "Opus 5.6"}
}

func (c *v21355Claude) CapturePaneFresh() (string, error) {
	if c.pendingPicker {
		if c.delayLeft > 0 {
			c.delayLeft--
		} else {
			c.pendingPicker = false
			if c.delayResult == 0 && !c.neverDrawResult {
				c.transcript = append(c.transcript, "\x1b[38;5;248m\x1b[48;5;236m❯\x1b[39m \x1b[38;5;231m/model\x1b[39m")
			}
			c.picker = true
			c.pickerSel = c.activeIdx
		}
	}
	if c.pendingResult != nil {
		if c.delayResultLeft > 0 {
			c.delayResultLeft--
			if c.mutateBannerLine {
				// Simulate an unrelated transcript/notice change on the delayed frame
				// while the old /model result is still the last /model block.
				c.transcript = append([]string{"\x1b[38;5;248m▎ Status refreshed\x1b[39m"}, c.transcript...)
				c.mutateBannerLine = false
			}
		} else {
			entry := *c.pendingResult
			c.pendingResult = nil
			c.transcript = append(c.transcript, "\x1b[38;5;248m\x1b[48;5;236m❯\x1b[39m \x1b[38;5;231m/model\x1b[39m")
			c.applyPick(entry)
		}
	}
	w := 120
	if c.wrapWidth > 0 {
		w = c.wrapWidth
	}
	div := strings.Repeat("─", w)
	banner := []string{
		"\x1b[38;5;174m ▐\x1b[48;5;16m▛███▛█\x1b[39m\x1b[49m   \x1b[1mClaude\x1b[0m \x1b[1mCode\x1b[0m \x1b[38;5;248mv2.1.355\x1b[39m",
		fmt.Sprintf("\x1b[38;5;174m▝▜\x1b[48;5;16m█████\x1b[49m█▀\x1b[39m  \x1b[38;5;248m%s · API Usage Billing\x1b[39m", c.model),
		"\x1b[38;5;174m ▝▝\x1b[39m   \x1b[38;5;174m▝▝\x1b[39m   \x1b[38;5;248m/work\x1b[39m",
	}
	lines := append(banner, c.transcript...)
	if c.pending != "" {
		lines = append(lines, div, div,
			"  Switch model?",
			"  Your next response will be slower and use more tokens",
			"  ❯ 1. Yes, switch to "+c.pending,
			"    2. No, go back",
		)
		return strings.Join(lines, "\n"), nil
	}
	if c.picker {
		lines = append(lines,
			"\x1b[49m"+div,
			"  \x1b[1mSelect model\x1b[0m",
			"  \x1b[38;5;248mYour pick is the default for new sessions. For other models, use --model.\x1b[39m",
		)
		for i, e := range c.entries() {
			prefix := "    "
			if i == c.pickerSel {
				prefix = "  \x1b[38;5;153m❯\x1b[39m "
			}
			label := e.label
			if i == c.activeIdx {
				label += " \x1b[38;5;114m✔\x1b[39m"
			}
			// Keep exact column padding from live 2.1.355 capture.
			pad := ""
			if n := 25 - len(e.label); n > 2 {
				pad = strings.Repeat(" ", n)
			} else {
				pad = "  "
			}
			lines = append(lines, fmt.Sprintf("%s\x1b[38;5;248m%d. \x1b[39m%s%s\x1b[38;5;248m%s\x1b[39m", prefix, i+1, label, pad, e.desc))
		}
		lines = append(lines,
			"                                \x1b[38;5;248mover 100k)\x1b[39m",
			"  \x1b[38;5;174m◐\x1b[38;5;248m Medium effort (default) ←/→ to adjust\x1b[39m",
			"  \x1b[38;5;248m↑/↓ to navigate · s to use this session only · enter to save · esc to cancel\x1b[39m",
		)
		return strings.Join(lines, "\n"), nil
	}
	lines = append(lines,
		"\x1b[38;5;244m"+div,
		"\x1b[39m❯\u00a0"+c.composer,
		"\x1b[38;5;244m"+div,
		"\x1b[39m  \x1b[38;5;220m⏵⏵ auto mode on\x1b[38;5;248m (shift+tab to cycle)\x1b[39m",
	)
	return strings.Join(lines, "\n"), nil
}

func (c *v21355Claude) applyPick(entry v21355Entry) {
	if len(c.forceEchoLines) > 0 {
		c.transcript = append(c.transcript, c.forceEchoLines...)
		return
	}
	if c.forceEchoLine != "" {
		c.transcript = append(c.transcript, c.forceEchoLine)
		return
	}
	if c.saveAsDefault {
		c.transcript = append(c.transcript,
			fmt.Sprintf("\x1b[38;5;248m\x1b[49m \x1b[39m \x1b[38;5;248m⎿\x1b[39m \x1b[38;5;248m\u00a0\x1b[39mSet model to \x1b[38;5;153m%s\x1b[39m and saved as your default for new sessions", entry.version))
		return
	}
	c.model = entry.version
	if c.wrapWidth > 0 && c.wrapWidth <= 40 {
		// Exact 36-col live Claude 2.1.355 wrap.
		c.transcript = append(c.transcript,
			fmt.Sprintf("\x1b[38;5;248m\x1b[49m  ⎿ \u00a0\x1b[39mSet model to \x1b[38;5;153m%s\x1b[39m for this", entry.version),
			"     session only",
		)
		return
	}
	c.transcript = append(c.transcript,
		fmt.Sprintf("\x1b[38;5;248m\x1b[49m  ⎿ \u00a0\x1b[39mSet model to \x1b[38;5;153m%s\x1b[39m for this session only", entry.version))
}

func (c *v21355Claude) SendKeys(text string) error {
	c.keys = append(c.keys, "text:"+text)
	if c.picker && text == "s" {
		c.picker = false
		entry := c.entries()[c.pickerSel]
		if c.cached {
			c.pending = entry.version
			return nil
		}
		if c.neverDrawResult {
			if c.mutateBannerLine {
				c.transcript = append([]string{"\x1b[38;5;248m▎ Status refreshed\x1b[39m"}, c.transcript...)
				c.mutateBannerLine = false
			}
			return nil
		}
		if c.delayResult > 0 {
			e := entry
			c.pendingResult = &e
			c.delayResultLeft = c.delayResult
			return nil
		}
		c.applyPick(entry)
		return nil
	}
	c.composer += text
	return nil
}

func (c *v21355Claude) SendNamedKey(key string) error {
	c.keys = append(c.keys, "key:"+key)
	switch key {
	case "Down":
		if c.picker {
			c.pickerSel = (c.pickerSel + 1) % len(c.entries())
		}
	case "Up":
		if c.picker {
			n := len(c.entries())
			c.pickerSel = (c.pickerSel + n - 1) % n
		}
	case "Escape":
		c.picker = false
		c.pending = ""
	case "C-u":
		c.composer = ""
	case "Enter":
		if c.pending != "" {
			for _, e := range c.entries() {
				if e.version == c.pending {
					c.pending = ""
					c.applyPick(e)
					return nil
				}
			}
		}
		if strings.TrimSpace(c.composer) == "/model" {
			c.composer = ""
			if c.noPicker {
				return nil
			}
			if c.delayPicker > 0 {
				c.pendingPicker = true
				c.delayLeft = c.delayPicker
				return nil
			}
			if c.delayResult == 0 && !c.neverDrawResult {
				c.transcript = append(c.transcript, "\x1b[38;5;248m\x1b[48;5;236m❯\x1b[39m \x1b[38;5;231m/model\x1b[39m")
			}
			c.picker = true
			c.pickerSel = c.activeIdx
		}
	}
	return nil
}

func TestRun_Claude21355FamilyOnlyPickerVerifiesVersionedEcho(t *testing.T) {
	for _, tc := range []struct {
		arg       string
		wantAfter string
	}{
		{"opus", "Opus 5.6"},
		{"fable", "Fable 5.2"},
		{"sonnet", "Sonnet 5.6"},
		{"haiku", "Haiku 5.5"},
		{"default", "Opus 5.6 (default)"},
	} {
		for _, cached := range []bool{false, true} {
			c := newV21355Claude()
			c.cached = cached
			cmd, err := Parse("/model " + tc.arg)
			if err != nil {
				t.Fatal(err)
			}
			res := Run(c, cmd, fastOpts())
			if !res.OK || res.After != tc.wantAfter {
				t.Fatalf("/model %s (cached=%v): want ok with after=%q, got %+v", tc.arg, cached, tc.wantAfter, res)
			}
			if !strings.Contains(strings.Join(res.Evidence, " "), "for this session only") {
				t.Fatalf("/model %s (cached=%v): missing session-only evidence: %v", tc.arg, cached, res.Evidence)
			}
		}
	}
}

func TestRun_Claude21355WrappedConfirmationLine(t *testing.T) {
	c := newV21355Claude()
	c.wrapWidth = 36
	cmd, _ := Parse("/model opus")
	res := Run(c, cmd, fastOpts())
	if !res.OK || res.After != "Opus 5.6" {
		t.Fatalf("wrapped session-only echo must succeed, got %+v", res)
	}

	// A wrapped "saved as your default" line must still be reported as default_saved.
	c2 := newV21355Claude()
	c2.wrapWidth = 36
	c2.forceEchoLine = "\x1b[38;5;248m\x1b[49m  ⎿ \u00a0\x1b[39mSet model to \x1b[38;5;153mOpus 5.6\x1b[39m and saved as\n     your default for new sessions"
	res2 := Run(c2, cmd, fastOpts())
	if res2.OK || res2.Code != CodeDefaultSaved {
		t.Fatalf("wrapped saved-default echo must fail with default_saved, got %+v", res2)
	}
}

func TestRun_Claude21355StrictnessGuardsUnchanged(t *testing.T) {
	t.Run("wrong family rejected", func(t *testing.T) {
		c := newV21355Claude()
		c.forceEchoLine = "\x1b[38;5;248m\x1b[49m  ⎿ \u00a0\x1b[39mSet model to \x1b[38;5;153mSonnet 5.6\x1b[39m for this session only"
		cmd, _ := Parse("/model opus")
		res := Run(c, cmd, fastOpts())
		if res.OK || res.Code != CodeCommandError {
			t.Fatalf("wrong model family must fail with command_error, got %+v", res)
		}
	})

	t.Run("wrong 1M variant rejected", func(t *testing.T) {
		c := newV21355Claude()
		c.forceEchoLine = "\x1b[38;5;248m\x1b[49m  ⎿ \u00a0\x1b[39mSet model to \x1b[38;5;153mOpus 5.6 (1M context)\x1b[39m for this session only"
		cmd, _ := Parse("/model opus")
		res := Run(c, cmd, fastOpts())
		if res.OK || res.Code != CodeCommandError {
			t.Fatalf("wrong 1M variant must fail with command_error, got %+v", res)
		}
	})

	t.Run("saved as default rejected", func(t *testing.T) {
		c := newV21355Claude()
		c.saveAsDefault = true
		cmd, _ := Parse("/model opus")
		res := Run(c, cmd, fastOpts())
		if res.OK || res.Code != CodeDefaultSaved {
			t.Fatalf("saved-as-default echo must fail with default_saved, got %+v", res)
		}
	})

	t.Run("kept model as rejected", func(t *testing.T) {
		for _, arg := range []string{"opus", "default"} {
			c := newV21355Claude()
			c.forceEchoLine = "\x1b[38;5;248m\x1b[49m  ⎿ \u00a0\x1b[39mKept model as Opus 5.6 (default)"
			cmd, _ := Parse("/model " + arg)
			res := Run(c, cmd, fastOpts())
			if res.OK || res.Code != CodeCommandError {
				t.Fatalf("/model %s with Kept model as must fail with command_error, got %+v", arg, res)
			}
		}
	})

	t.Run("versioned picker still rejects different echoed version", func(t *testing.T) {
		// When the picker label carries a version ("Opus 5.5"), a mismatched
		// echoed version ("Opus 4.6") must still be rejected.
		r := &runner{
			cmd:         Command{Name: "/model", Args: "opus", Kind: KindModel},
			pickedLabel: "Opus 5.5",
		}
		if r.isRequestedModel("Opus 4.6") {
			t.Fatal("picked Opus 5.5 must not accept echoed Opus 4.6")
		}
		if !r.isRequestedModel("Opus 5.5") {
			t.Fatal("picked Opus 5.5 must accept echoed Opus 5.5")
		}
	})
}

// wrapInkResult simulates Claude Code's Ink 5-space hanging indent below "  ⎿  "
// at an arbitrary terminal width.
func wrapInkResult(text string, width int) []string {
	bodyWidth := width - 5
	if bodyWidth < 8 {
		bodyWidth = 8
	}
	words := strings.Fields(text)
	var lines []string
	cur := ""
	for _, w := range words {
		if cur == "" {
			cur = w
			continue
		}
		if len(cur)+1+len(w) <= bodyWidth {
			cur += " " + w
		} else {
			lines = append(lines, cur)
			cur = w
		}
	}
	if cur != "" {
		lines = append(lines, cur)
	}
	for i := range lines {
		if i == 0 {
			lines[i] = "\x1b[38;5;248m\x1b[49m  ⎿ \u00a0\x1b[39m" + lines[i]
		} else {
			lines[i] = "     " + lines[i]
		}
	}
	return lines
}

func TestRun_ModelCheck_RejectsStaleEarlierLineBeforePicker(t *testing.T) {
	t.Run("never opens picker", func(t *testing.T) {
		c := newV21355Claude()
		c.transcript = []string{
			"❯ /model",
			"  ⎿ \u00a0Set model to Opus 5.6 for this session only",
			"❯ hello",
			"⏺ hi there",
		}
		c.noPicker = true
		opts := fastOpts()
		opts.Timeout = 40 * time.Millisecond
		cmd, _ := Parse("/model opus")
		res := Run(c, cmd, opts)
		if res.OK || res.Code != CodeVerifyTimeout {
			t.Fatalf("stale earlier /model line must never verify without our picker choice, got %+v", res)
		}
	})

	t.Run("delayed picker still switches via picker", func(t *testing.T) {
		c := newV21355Claude()
		c.transcript = []string{
			"❯ /model",
			"  ⎿ \u00a0Set model to Opus 5.6 for this session only",
			"❯ hello",
			"⏺ hi there",
		}
		c.delayPicker = 2
		cmd, _ := Parse("/model opus")
		res := Run(c, cmd, fastOpts())
		if !res.OK || res.After != "Opus 5.6" {
			t.Fatalf("delayed picker must wait for picker and succeed after our choice, got %+v", res)
		}
		if !hasKey(c.keys, "text:s") {
			t.Fatalf("must not succeed without pressing s in the picker; keys=%v", c.keys)
		}
	})
}

func TestRun_ModelCheck_RejectsNonGutterUserOrAssistantText(t *testing.T) {
	c := newV21355Claude()
	c.forceEchoLines = []string{"Set model to Opus 5.6 for this session only"}
	opts := fastOpts()
	opts.Timeout = 40 * time.Millisecond
	cmd, _ := Parse("/model opus")
	res := Run(c, cmd, opts)
	if res.OK {
		t.Fatalf("non-gutter line without ⎿ must never count as a model switch, got %+v", res)
	}
}

func TestRun_ModelCheck_RejectsUnrelatedIndentedLinesAndLooseSuffix(t *testing.T) {
	t.Run("unrelated indented note with suffix", func(t *testing.T) {
		c := newV21355Claude()
		c.forceEchoLines = []string{
			"  ⎿ \u00a0Set model to Opus 5.6",
			"     Note: not for this session only",
		}
		opts := fastOpts()
		opts.Timeout = 40 * time.Millisecond
		cmd, _ := Parse("/model opus")
		res := Run(c, cmd, opts)
		if res.OK {
			t.Fatalf("indented note must not make an incomplete result pass, got %+v", res)
		}
	})

	t.Run("indented hint spoofing 1M context", func(t *testing.T) {
		f := newFakeClaude()
		f.afterExec = nil
		// Intercept "s" on Opus 4.6 (1M context) and emit a non-1M line plus an indented 1M hint.
		cmd, _ := Parse("/model opus[1m]")
		res := Run(&spoof1MClaude{f}, cmd, fastOpts())
		if res.OK {
			t.Fatalf("indented hint mentioning (1M context) must not verify opus[1m], got %+v", res)
		}
	})

	t.Run("trailing text after session-only ending", func(t *testing.T) {
		c := newV21355Claude()
		c.forceEchoLines = []string{
			"  ⎿ \u00a0Set model to Opus 5.6 for this session only (cancelled)",
		}
		opts := fastOpts()
		opts.Timeout = 40 * time.Millisecond
		cmd, _ := Parse("/model opus")
		res := Run(c, cmd, opts)
		if res.OK {
			t.Fatalf("trailing text after 'for this session only' must not verify, got %+v", res)
		}
	})

	t.Run("2-space indented line is not a gutter continuation", func(t *testing.T) {
		c := newV21355Claude()
		c.forceEchoLines = []string{
			"  ⎿ \u00a0Set model to Opus 5.6",
			"  for this session only",
		}
		opts := fastOpts()
		opts.Timeout = 40 * time.Millisecond
		cmd, _ := Parse("/model opus")
		res := Run(c, cmd, opts)
		if res.OK {
			t.Fatalf("2-space indented line must not join onto a ⎿ gutter line, got %+v", res)
		}
	})
}

type spoof1MClaude struct{ *fakeClaude }

func (s *spoof1MClaude) SendKeys(text string) error {
	if s.picker && text == "s" {
		s.fakeClaude.keys = append(s.fakeClaude.keys, "text:s")
		s.picker = false
		s.transcript = append(s.transcript,
			"  ⎿ \u00a0Set model to Opus 4.6",
			"     hint: try (1M context) for this session only",
		)
		return nil
	}
	return s.fakeClaude.SendKeys(text)
}

func TestRun_ModelCheck_TipAfterFinishedLineIsNotDefaultSaved(t *testing.T) {
	c := newV21355Claude()
	c.forceEchoLines = []string{
		"  ⎿ \u00a0Set model to Opus 5.6 for this session only",
		"     Tip: press Enter to have it saved as your default",
	}
	cmd, _ := Parse("/model opus")
	res := Run(c, cmd, fastOpts())
	if !res.OK || res.After != "Opus 5.6" {
		t.Fatalf("tip after a finished session-only line must not turn into default_saved, got %+v", res)
	}
}

func TestRun_ModelCheck_AlreadyActiveModelStillSucceeds(t *testing.T) {
	for _, cached := range []bool{false, true} {
		c := newV21355Claude()
		c.activeIdx = 1 // row 2: Opus ✔ already active
		c.cached = cached
		c.transcript = []string{
			"❯ /model",
			"  ⎿ \u00a0Set model to Opus 5.6 for this session only",
		}
		cmd, _ := Parse("/model opus")
		res := Run(c, cmd, fastOpts())
		if !res.OK || res.After != "Opus 5.6" {
			t.Fatalf("re-picking already active model (cached=%v): want ok, got %+v", cached, res)
		}
		if !hasKey(c.keys, "text:s") {
			t.Fatalf("expected picker selection s; keys=%v", c.keys)
		}
	}
}

func TestRun_ModelCheck_PaneWidths20To200(t *testing.T) {
	widths := []int{20, 24, 28, 32, 36, 40, 60, 80, 120, 200}
	for _, w := range widths {
		t.Run(fmt.Sprintf("w=%d/ok", w), func(t *testing.T) {
			c := newV21355Claude()
			c.wrapWidth = w
			c.forceEchoLines = wrapInkResult("Set model to Opus 5.6 for this session only", w)
			cmd, _ := Parse("/model opus")
			res := Run(c, cmd, fastOpts())
			if !res.OK || res.After != "Opus 5.6" {
				t.Fatalf("width=%d ok echo failed: %+v", w, res)
			}
		})
		t.Run(fmt.Sprintf("w=%d/default_saved", w), func(t *testing.T) {
			c := newV21355Claude()
			c.wrapWidth = w
			c.forceEchoLines = wrapInkResult("Set model to Opus 5.6 and saved as your default for new sessions", w)
			cmd, _ := Parse("/model opus")
			res := Run(c, cmd, fastOpts())
			if res.OK || res.Code != CodeDefaultSaved {
				t.Fatalf("width=%d default_saved failed: %+v", w, res)
			}
		})
		t.Run(fmt.Sprintf("w=%d/kept", w), func(t *testing.T) {
			c := newV21355Claude()
			c.wrapWidth = w
			c.forceEchoLines = wrapInkResult("Kept model as Opus 5.6 (default)", w)
			cmd, _ := Parse("/model opus")
			res := Run(c, cmd, fastOpts())
			if res.OK || res.Code != CodeCommandError {
				t.Fatalf("width=%d kept echo failed: %+v", w, res)
			}
		})
		t.Run(fmt.Sprintf("w=%d/wrong_family", w), func(t *testing.T) {
			c := newV21355Claude()
			c.wrapWidth = w
			c.forceEchoLines = wrapInkResult("Set model to Sonnet 5.6 for this session only", w)
			cmd, _ := Parse("/model opus")
			res := Run(c, cmd, fastOpts())
			if res.OK || res.Code != CodeCommandError {
				t.Fatalf("width=%d wrong family failed: %+v", w, res)
			}
		})
	}
}

func TestRun_ModelCheck_DelayedFrameAfterS_WideAndNarrow(t *testing.T) {
	for _, tc := range []struct {
		name      string
		wrapWidth int
		oldLines  []string
	}{
		{
			name:      "wide_120",
			wrapWidth: 120,
			oldLines: []string{
				"❯ /model",
				"  ⎿ \u00a0Set model to Opus 4.6 for this session only",
			},
		},
		{
			name:      "narrow_36",
			wrapWidth: 36,
			oldLines: []string{
				"❯ /model",
				"  ⎿ \u00a0Set model to Opus 4.6 for this",
				"     session only",
			},
		},
	} {
		t.Run(tc.name+"/delayed_frame_waits_for_new_result", func(t *testing.T) {
			c := newV21355Claude()
			c.wrapWidth = tc.wrapWidth
			c.transcript = append([]string(nil), tc.oldLines...)
			c.delayResult = 1
			now := time.Unix(1_700_000_000, 0)
			opts := Options{
				Timeout:  5 * time.Second,
				TypeWait: 500 * time.Millisecond,
				Poll:     100 * time.Millisecond,
				Settle:   50 * time.Millisecond,
				Sleep:    func(d time.Duration) { now = now.Add(d) },
				Now:      func() time.Time { return now },
			}
			cmd, _ := Parse("/model opus")
			res := Run(c, cmd, opts)
			if !res.OK || res.After != "Opus 5.6" {
				t.Fatalf("%s: must ignore old Opus 4.6 on delayed frame and verify new Opus 5.6, got %+v", tc.name, res)
			}
		})
	}
}

func TestRun_ModelCheck_RejectsOddModelNames(t *testing.T) {
	for _, odd := range []string{"opus-latest", "opus(x)", "opus fable", "default junk", "default[1m]", "-opus", "-arn:aws:bedrock:us-east-1:123456789012:model/x"} {
		t.Run(odd, func(t *testing.T) {
			c := newV21355Claude()
			cmd, err := Parse("/model " + odd)
			if err != nil {
				return // refusing in Parse is also valid
			}
			res := Run(c, cmd, fastOpts())
			if res.OK || res.Code != CodeUnknownModel {
				t.Fatalf("/model %q must be refused (unknown_model), got %+v", odd, res)
			}
		})
	}
}

func TestRun_ModelCheck_FullViewportScrollCases(t *testing.T) {
	// Scroll case 1 (NEON-R2): 16-line viewport where old /model sits at the top,
	// followed by a conversation turn; switching to /model opus scrolls the old
	// /model off the top and puts the new /model at the bottom. Must judge at once.
	t.Run("old_model_scrolls_off_past_conversation", func(t *testing.T) {
		c := newV21355Claude()
		c.transcript = []string{
			"❯ /model",
			"  ⎿ \u00a0Set model to Opus 5.6 for this session only",
			"❯ explain the architecture",
			"⏺ Here is the overview:",
			"  detail line 1", "  detail line 2", "  detail line 3", "  detail line 4",
			"  detail line 5", "  detail line 6", "  detail line 7", "  detail line 8",
			"  detail line 9", "  detail line 10", "  detail line 11", "  detail line 12",
		}
		// Keep a fixed 16-line viewport by scrolling the oldest 2 lines off on pick.
		fixed := &scrollingV21355{v21355Claude: c, maxLines: 16}
		opts := fastOpts()
		opts.Timeout = 80 * time.Millisecond
		cmd, _ := Parse("/model opus")
		res := Run(fixed, cmd, opts)
		if !res.OK || res.After != "Opus 5.6" {
			t.Fatalf("scroll case 1 must verify at once, got %+v", res)
		}
	})

	// Scroll case 2 (NEON-R2): 10-line viewport filled exclusively with 5 identical
	// /model pairs; the 6th pair scrolls the 1st off the top so the screen looks
	// byte-identical to baseline. Must wait the settle window (via injected clock)
	// and then accept ONLY because it names the requested model for this session only.
	t.Run("identical_viewport_accepts_after_settle_window", func(t *testing.T) {
		c := newV21355Claude()
		for i := 0; i < 5; i++ {
			c.transcript = append(c.transcript,
				"❯ /model",
				"  ⎿ \u00a0Set model to Opus 5.6 for this session only",
			)
		}
		fixed := &scrollingV21355{v21355Claude: c, maxLines: 10}
		now := time.Unix(1_700_000_000, 0)
		opts := Options{
			Timeout:  5 * time.Second,
			TypeWait: 500 * time.Millisecond,
			Poll:     100 * time.Millisecond,
			Settle:   50 * time.Millisecond,
			Sleep:    func(d time.Duration) { now = now.Add(d) },
			Now:      func() time.Time { return now },
		}
		cmd, _ := Parse("/model opus")
		res := Run(fixed, cmd, opts)
		if !res.OK || res.After != "Opus 5.6" {
			t.Fatalf("scroll case 2 must accept after settle window, got %+v", res)
		}
		// Must have waited at least the settle duration after picker close.
		if elapsed := now.Sub(time.Unix(1_700_000_000, 0)); elapsed < modelIdenticalSettle {
			t.Fatalf("elapsed = %v, want >= %v settle wait", elapsed, modelIdenticalSettle)
		}
	})
}

type scrollingV21355 struct {
	*v21355Claude
	maxLines int
}

func (s *scrollingV21355) CapturePaneFresh() (string, error) {
	if len(s.transcript) > s.maxLines {
		s.transcript = s.transcript[len(s.transcript)-s.maxLines:]
	}
	return s.v21355Claude.CapturePaneFresh()
}

func TestRun_ModelCheck_DelayedAndNeverDrawnWithOlderOtherModel(t *testing.T) {
	for _, tc := range []struct {
		name      string
		wrapWidth int
		oldLines  []string
	}{
		{
			name:      "wide_120",
			wrapWidth: 120,
			oldLines: []string{
				"❯ /model",
				"  ⎿ \u00a0Set model to Sonnet 5.6 for this session only",
			},
		},
		{
			name:      "narrow_36",
			wrapWidth: 36,
			oldLines: []string{
				"❯ /model",
				"  ⎿ \u00a0Set model to Sonnet 5.6 for this",
				"     session only",
			},
		},
	} {
		t.Run(tc.name+"/delayed_frame_with_other_model_no_early_ok", func(t *testing.T) {
			c := newV21355Claude()
			c.wrapWidth = tc.wrapWidth
			c.transcript = append([]string(nil), tc.oldLines...)
			c.delayResult = 1
			now := time.Unix(1_700_000_000, 0)
			opts := Options{
				Timeout:  5 * time.Second,
				TypeWait: 500 * time.Millisecond,
				Poll:     100 * time.Millisecond,
				Settle:   50 * time.Millisecond,
				Sleep:    func(d time.Duration) { now = now.Add(d) },
				Now:      func() time.Time { return now },
			}
			cmd, _ := Parse("/model opus")
			res := Run(c, cmd, opts)
			if !res.OK || res.After != "Opus 5.6" {
				t.Fatalf("%s: delayed frame with older Sonnet must wait and verify new Opus 5.6, got %+v", tc.name, res)
			}
		})

		t.Run(tc.name+"/never_drawn_with_other_model_times_out", func(t *testing.T) {
			c := newV21355Claude()
			c.wrapWidth = tc.wrapWidth
			c.transcript = append([]string(nil), tc.oldLines...)
			c.neverDrawResult = true
			now := time.Unix(1_700_000_000, 0)
			opts := Options{
				Timeout:  3 * time.Second,
				TypeWait: 500 * time.Millisecond,
				Poll:     100 * time.Millisecond,
				Settle:   50 * time.Millisecond,
				Sleep:    func(d time.Duration) { now = now.Add(d) },
				Now:      func() time.Time { return now },
			}
			cmd, _ := Parse("/model opus")
			res := Run(c, cmd, opts)
			if res.OK || res.Code != CodeVerifyTimeout {
				t.Fatalf("%s: never drawn with older Sonnet must keep waiting to verify_timeout, got %+v", tc.name, res)
			}
		})
	}
}

func TestRun_ModelCheck_ProviderModelIDs(t *testing.T) {
	providerIDs := []string{
		"us.anthropic.claude-opus-4-6-v1:0",
		"anthropic.claude-sonnet-4-5-20250929-v1:0",
		"anthropic/claude-opus-4-6",
		"claude-opus-4-6@20250514",
		"arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude-opus-4-6-v1:0",
	}
	for _, id := range providerIDs {
		t.Run("default_echo/"+id, func(t *testing.T) {
			c := newV21355Claude()
			c.forceEchoLine = "\x1b[38;5;248m\x1b[49m  ⎿ \u00a0\x1b[39mSet model to \x1b[38;5;153m" + id + " (default)\x1b[39m for this session only"
			cmd, _ := Parse("/model default")
			res := Run(c, cmd, fastOpts())
			if !res.OK || res.After != id+" (default)" {
				t.Fatalf("/model default with provider id %q must succeed, got %+v", id, res)
			}
		})
		t.Run("IsCLIFlagModel/"+id, func(t *testing.T) {
			if !IsCLIFlagModel(id) {
				t.Fatalf("IsCLIFlagModel(%q) = false, want true", id)
			}
		})
	}

	// Everything main stored before must still be accepted by IsCLIFlagModel.
	for _, legacy := range []string{
		"opus", "sonnet", "haiku", "fable",
		"opus[1m]", "sonnet[1m]",
		"claude-haiku-5-5", "claude-opus-5-5", "claude-opus-5-5[1m]",
		"claude-opus-4-6", "claude-haiku-4-5-20251001", "claude-sonnet-4-5-20250929",
		"opus-4-6",
	} {
		if !IsCLIFlagModel(legacy) {
			t.Errorf("IsCLIFlagModel(%q) = false, want true (must remain storable)", legacy)
		}
	}

	// Prose, spaces, odd brackets, and leading '-' must stay refused by IsCLIFlagModel.
	for _, bad := range []string{
		"opus(x)", "opus fable", "default", "default junk", "default[1m]",
		"Haiku 5.5", "Opus 5.6 Note: not",
		"anthropic/claude-opus-4-6(x)", "us.anthropic.claude-opus-4-6-v1:0 extra",
		"-opus", "--dangerously-skip-permissions",
		"-arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude-opus-4-6-v1:0",
		"-anthropic/claude-opus-4-6",
		"anthropic/claude;id", "anthropic/claude$(id)",
	} {
		if IsCLIFlagModel(bad) {
			t.Errorf("IsCLIFlagModel(%q) = true, want false", bad)
		}
	}
}

func TestRun_ModelCheck_CustomAndProviderPickerEntries(t *testing.T) {
	customIDs := []string{
		"kimi-k2",
		"deepseek-chat",
		"qwen3-coder",
		"glm-4.6",
		"opusplan",
		"claude-opus-4-6-v1",
		"us.anthropic.claude-opus-4-6-v1:0",
		"anthropic.claude-sonnet-4-5-20250929-v1:0",
		"anthropic/claude-opus-4-6",
		"anthropic/claude-opus-4.6",
		"claude-opus-4-6@20250514",
		"claude-opus-4-6@20250805",
		"arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude-opus-4-6-v1:0",
	}
	for _, id := range customIDs {
		t.Run("exact/"+id, func(t *testing.T) {
			c := newV21355Claude()
			c.extraEntries = []v21355Entry{{label: id, version: id, desc: "Custom model"}}
			cmd, err := Parse("/model " + id)
			if err != nil {
				t.Fatalf("Parse(/model %s): %v", id, err)
			}
			res := Run(c, cmd, fastOpts())
			if !res.OK || res.After != id {
				t.Fatalf("/model %q against picker entry %q: want ok, got %+v", id, id, res)
			}
			if !IsCLIFlagModel(id) {
				t.Fatalf("IsCLIFlagModel(%q) = false, want true", id)
			}
		})
	}

	t.Run("case_insensitive_exact_match", func(t *testing.T) {
		c := newV21355Claude()
		c.extraEntries = []v21355Entry{{label: "kimi-k2", version: "kimi-k2", desc: "Custom model"}}
		cmd, _ := Parse("/model KIMI-K2")
		res := Run(c, cmd, fastOpts())
		if !res.OK || res.After != "kimi-k2" {
			t.Fatalf("case-insensitive custom match failed: %+v", res)
		}
	})

	t.Run("opus_latest_allowed_only_when_picker_really_lists_it", func(t *testing.T) {
		c := newV21355Claude()
		c.extraEntries = []v21355Entry{{label: "opus-latest", version: "opus-latest", desc: "Custom alias"}}
		cmd, _ := Parse("/model opus-latest")
		res := Run(c, cmd, fastOpts())
		if !res.OK || res.After != "opus-latest" {
			t.Fatalf("picker explicitly listing opus-latest should match it: %+v", res)
		}
	})
}

func TestRun_ModelCheck_TurnLineBelowResultDoesNotHideSuccess(t *testing.T) {
	t.Run("background_turn_line_below_result_still_verifies", func(t *testing.T) {
		c := newV21355Claude()
		c.forceEchoLines = []string{
			"  ⎿ \u00a0Set model to Opus 5.6 for this session only",
			"⏺ Background command finished",
		}
		cmd, _ := Parse("/model opus")
		res := Run(c, cmd, fastOpts())
		if !res.OK || res.After != "Opus 5.6" {
			t.Fatalf("turn line directly under result must not hide success, got %+v", res)
		}
	})

	t.Run("gutter_line_under_later_turn_does_not_count", func(t *testing.T) {
		c := newV21355Claude()
		c.forceEchoLines = []string{
			"⏺ Tool running",
			"  ⎿ \u00a0Set model to Opus 5.6 for this session only",
		}
		opts := fastOpts()
		opts.Timeout = 40 * time.Millisecond
		cmd, _ := Parse("/model opus")
		res := Run(c, cmd, opts)
		if res.OK {
			t.Fatalf("gutter line under a later ⏺ turn must not count as /model result, got %+v", res)
		}
	})
}
