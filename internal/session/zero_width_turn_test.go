package session

import (
	"os"
	"testing"
	"time"
)

func TestZeroWidthOnlyTurn_ClassifiedAsNoOp(t *testing.T) {
	blanks := []struct {
		name string
		text string
	}{
		{"zwsp", "\u200b"},
		{"zwnj", "\u200c"},
		{"zwj", "\u200d"},
		{"bom", "\ufeff"},
		{"word_joiner", "\u2060"},
		{"mixed_whitespace_and_zw", " \t\n\u200b\u200c\u200d\ufeff\u2060 \n"},
	}

	t.Run("classifyTranscriptTail_and_ClassifyTurnTier", func(t *testing.T) {
		for _, tc := range blanks {
			t.Run(tc.name, func(t *testing.T) {
				facts := classifyTranscriptTail([]string{
					fxHuman("u1", "check status"),
					fxAssistantText("a1", tc.text),
				})
				if facts.Pending {
					t.Fatalf("blank zero-width reply must not stay pending: %+v", facts)
				}
				if facts.Text != "" {
					t.Fatalf("facts.Text = %q, want empty", facts.Text)
				}
				if got := ClassifyTurnTier(facts, "waiting", nil); got != TurnTierNoise {
					t.Fatalf("ClassifyTurnTier(waiting) = %q, want %q", got, TurnTierNoise)
				}
				if got := ClassifyTurnTier(facts, "error", nil); got != TurnTierUrgent {
					t.Fatalf("ClassifyTurnTier(error) = %q, want %q", got, TurnTierUrgent)
				}
			})
		}
	})

	t.Run("emitTurn_drops_zero_width_reply_without_waking_parent", func(t *testing.T) {
		for _, tc := range blanks {
			t.Run(tc.name, func(t *testing.T) {
				f := newTurnTestFixture(t)
				f.appendTurn(t, fxHuman("u1", "check status"), fxAssistantText("a1", tc.text))

				ev, ok := f.d.emitTurn("default", f.child, f.byID, "running", "waiting", time.Now(), true)
				if !ok {
					t.Fatal("blank turn observation must be consumed")
				}
				if ev.DeliveryResult != transitionDeliveryDropped {
					t.Fatalf("DeliveryResult = %q, want %q", ev.DeliveryResult, transitionDeliveryDropped)
				}
				if got := f.inboxRecords(t); len(got) != 0 || *f.sends != 0 {
					t.Fatalf("blank zero-width turn leaked to parent: records=%+v wakes=%d", got, *f.sends)
				}
			})
		}
	})

	t.Run("WriteCommsSpool_drops_zero_width_only_turn", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		t.Setenv("XDG_DATA_HOME", t.TempDir())
		for _, tc := range blanks {
			err := WriteCommsSpool(CommsSpoolEntry{
				Harness:  "claude",
				Event:    "Stop",
				Edge:     CommsEdgeTurnEnd,
				Instance: "child-zw-" + tc.name,
				Text:     tc.text,
			})
			if err != nil {
				t.Fatalf("WriteCommsSpool(%s): %v", tc.name, err)
			}
			entries, _ := os.ReadDir(commsSpoolInstanceDir("child-zw-" + tc.name))
			if len(entries) != 0 {
				t.Fatalf("WriteCommsSpool(%s) wrote %d file(s), want 0", tc.name, len(entries))
			}
		}
	})
}
