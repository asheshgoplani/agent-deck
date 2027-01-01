package send

import "testing"

func TestAntigravityUsageIndicator(t *testing.T) {
	const status = "                    auto · Gemini Neon · high"
	const bottom = "──────────────────────── ctx 6% ──\n"
	const top = "──────────────────────────────────\n"
	idle := top + ">\n" + bottom + "? for shortcuts" + status
	if !ComposerAtInput(GateAntigravity, idle) {
		t.Error("empty prompt held")
	}
	own := newOwnText(GateAntigravity, trimmedLines(idle), nil, "hello")
	if !composerAtInput(GateAntigravity, top+"> hello\n"+bottom+status, nil, own) {
		t.Error("our input held")
	}
	for _, extra := range []string{"────── ctx 6% ──", "────── message text ──", "┌──────┬──────┐", "──────┼──────"} {
		draft := top + "> hello\n  " + extra + "\n" + bottom + status
		if composerAtInput(GateAntigravity, draft, nil, own) || ComposerAtInput(GateAntigravity, draft) {
			t.Errorf("accepted extra row %q", extra)
		}
	}
}
