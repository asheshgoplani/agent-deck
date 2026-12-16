package send

import (
	"strings"
	"testing"
)

// Round 5 (conductor decision 1). Each case is asserted only on families
// whose frame is a panel shape: the same frame with an unrelated message is
// refused there. On the others (pi's and copilot's glyph-less rows, the
// plain custom tool) the frame is no panel at all, a documented limit.
func r5PanelShape(t *testing.T, f r4Family, panel string) bool {
	t.Helper()
	_, enters, _ := r4Flip(t, f.r3Family, panel, "zzz unrelated text here")
	return enters == 0
}

// Claude finding 1, Fable nit 1: a select drawn in place of the composer
// whose first option rows are the message rows, with one more option under
// them, got the Enter (it picked option 1).
func TestRound5_SelectWithMoreOptionsUnderTheMessageGetsNoEnter(t *testing.T) {
	cases := map[string][2]string{
		"long, 2 of 3":  {"Yes, allow this command once\nYes, allow always for this session", "Yes, allow this command once\n  Yes, allow always for this session\n  No, and tell the agent what to do"},
		"short, 2 of 3": {"Yes\nNo", "Yes\n  No\n  Cancel"},
		"short, 2 of 4": {"Yes\nNo", "Yes\n  No\n  Always\n  Cancel"},
	}
	checked := 0
	for _, f := range r4Families(t) {
		for name, c := range cases {
			panel := f.frame(c[1])
			if !r5PanelShape(t, f, panel) {
				continue
			}
			checked++
			typed, enters, err := r4Flip(t, f.r3Family, panel, c[0])
			if enters != 0 {
				t.Errorf("%s, %s: typed=%d enters=%d err=%v, want the Enter withheld", f.name, name, typed, enters, err)
			}
		}
	}
	if checked < 20 {
		t.Fatalf("only %d panel-shaped cases checked", checked)
	}
}

// Claude nit c, Fable nit 1: inside a framed composer, option rows that are
// the tail of the message passed as our scrolled draft.
func TestRound5_SelectInAFrameThatIsTheMessageTailGetsNoEnter(t *testing.T) {
	a, b := "Yes, allow this command once", "No, and tell the agent what to do"
	msg := "The worker is asking this, pick the safe one for me please:\n" + a + "\n" + b
	checked := 0
	for _, f := range r4Families(t) {
		for name, body := range map[string]string{"plain rows": a + "\n" + b, "glyph rows": "> " + a + "\n  " + b} {
			panel := f.frame(body)
			if !r5PanelShape(t, f, panel) {
				continue
			}
			checked++
			typed, enters, err := r4Flip(t, f.r3Family, panel, msg)
			if enters != 0 {
				t.Errorf("%s, %s: typed=%d enters=%d err=%v, want the Enter withheld", f.name, name, typed, enters, err)
			}
		}
	}
	if checked < 10 {
		t.Fatalf("only %d panel-shaped cases checked", checked)
	}
}

// Controls for both: our own text, with nothing under it, still sends.
func TestRound5_OwnMultiLineTextStillSends(t *testing.T) {
	msgs := []string{"Yes\nNo", "> Yes\n  No", "fix the bug\nthen run tests", "1. Yes\n2. No",
		"The worker is asking this, pick the safe one for me please:\nok"}
	for _, f := range r4Families(t) {
		for _, m := range msgs {
			typed, enters, err := r3Submit(t, f.r3Family, f.frame, m)
			if err != nil || typed != 1 || enters != 1 {
				t.Errorf("%s, %q: typed=%d enters=%d err=%v, want it sent", f.name, m, typed, enters, err)
			}
		}
	}
}

// Fable nit 3: a custom tool without patterns whose pane is full. A
// multi-line paste scrolls the pane, so the text no longer starts on the
// row typing started on, and a list message was left typed.
func TestRound5_CustomToolWithoutPatternsFullPaneSendsLists(t *testing.T) {
	hist := strings.Repeat("assistant: line of output\n", 20)
	f := r3Family{name: "custom no patterns", family: GateCustom}
	for _, h := range []int{12, 40} {
		frame := func(in string) string {
			all := strings.Split(hist+"you: "+in, "\n")
			if len(all) > h {
				all = all[len(all)-h:]
			}
			return strings.Join(all, "\n")
		}
		for _, m := range []string{"1. a\n2. b\n3. c", "Steps:\n1. rebase\n2. test\n3. push", "Do this:\n> quoted\n  more", "fix the bug\nthen run tests"} {
			typed, enters, err := r3Submit(t, f, frame, m)
			if err != nil || typed != 1 || enters != 1 {
				t.Errorf("height %d, %q: typed=%d enters=%d err=%v, want it sent", h, m, typed, enters, err)
			}
		}
	}
	// The control: a select at the bottom of the full pane is still refused.
	frame := func(in string) string {
		all := strings.Split(hist+"you: "+in, "\n")
		return strings.Join(all[len(all)-12:], "\n")
	}
	panel := strings.Join(strings.Split(hist, "\n")[:10], "\n") + "\nAllow rm?\n> Allow\n  Deny\n"
	p := &flipPane{status: []string{"waiting"}, frame: frame, menu: panel, flipOnPaste: true}
	err := gatedSubmit(p, GateCustom, "1. a\n2. b", 0, false, false, nil)
	if _, enters, _ := p.counts(); enters != 0 {
		t.Errorf("a select at the bottom after the paste: enters=%d err=%v, want the Enter withheld", enters, err)
	}
}
