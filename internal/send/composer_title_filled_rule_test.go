package send

import "testing"

// A session name wider than the composer's top border: Claude Code 2.1.352
// draws the name from the left edge, cut with "…", and keeps only the
// closing " ─". A branched session is named "<first prompt> (Branch)", so at
// a narrow (phone) width this is common. Captured at 62 columns, words
// replaced. Without the border the busy check found no composer and refused
// every send with no_prompt ("input prompt unavailable; no keys typed").
const titleFilledTop = "\x1b[38;5;244m Fix the flaky login test and then look at the ret… ─"

func TestComposerEmptyWhileBusy_TitleFilledTopBorder(t *testing.T) {
	const rule = "──────────────────────────────────────────────────────────────"
	busy := "⏺ Running the lanes.\n\n✻ Incubating… (6s · ↓ 51 tokens)\n                                                39771 tokens"
	frame := func(composer string) string {
		return busy + "\n" + titleFilledTop + "\n" + composer + "\n" + rule + "\n  40k | ~/proj | Opus 5.5\n  ⏵⏵ bypass permissions on · esc to interrupt\n"
	}
	cases := []struct {
		name  string
		raw   string
		code  string
		ghost bool
	}{
		{"busy empty composer", frame("\x1b[39m❯ "), "", false},
		{"ghost suggestion", frame("\x1b[39m❯ \x1b[2mrun the tests again\x1b[0m"), "", true},
		{"operator draft still refuses", frame("\x1b[39m❯ half typed operator note"), ComposerCodeDraft, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := ComposerEmptyWhileBusy(tc.raw)
			if r.Code != tc.code || r.Ready != (tc.code == "") || r.Ghost != tc.ghost {
				t.Fatalf("got %+v, want code %q ghost %v", r, tc.code, tc.ghost)
			}
		})
	}
}

func TestIsComposerBorderLine_ShortOrFilledTitle(t *testing.T) {
	for _, line := range []string{
		" Fix the flaky login test and then look at the ret… ─",
		"──── a-rather-long-session-name ─",
	} {
		if !IsComposerBorderLine(line) {
			t.Errorf("%q: want a composer border", line)
		}
	}
	for _, line := range []string{
		"⏺ The build is green ─",
		"  see the table below …",
		"❯ ",
	} {
		if IsComposerBorderLine(line) {
			t.Errorf("%q: want not a composer border", line)
		}
	}
}
