package send

import (
	"errors"
	"strings"
	"testing"
)

func narrowPane(width int, composerRows ...string) string {
	div := strings.Repeat("─", width)
	lines := append([]string{"previous output", div}, composerRows...)
	lines = append(lines, div, "  auto mode")
	return strings.Join(lines, "\n")
}

func TestTypedComposerCheck_NarrowSoftWrappedComposer(t *testing.T) {
	const taggedMsg = "[agent-deck from:abc12345] Check the deployment status and report back."
	const plainMsg = "Check the status of the deployment right now"
	const multiParaMsg = "First paragraph with a long identifier.\n\nSecond paragraph follows here."

	passCases := []struct {
		name string
		msg  string
		raw  string
	}{
		{
			name: "16-col indented mid-word wrap inside first 16 chars",
			msg:  plainMsg,
			raw: narrowPane(16,
				"\x1b[39m❯ Check the stat",
				"  us of the depl",
				"  oyment right n",
				"  ow",
			),
		},
		{
			name: "18-col indented mid-token wrap on envelope tag",
			msg:  taggedMsg,
			raw: narrowPane(18,
				"\x1b[39m❯ [agent-deck fr",
				"  om:abc12345] C",
				"  heck the deplo",
				"  yment status a",
				"  nd report back",
				"  .",
			),
		},
		{
			name: "18-col column-0 soft wrap without continuation indent",
			msg:  taggedMsg,
			raw: narrowPane(18,
				"\x1b[39m❯ [agent-deck fr",
				"om:abc12345] Check",
				" the deployment st",
				"atus and report ba",
				"ck.",
			),
		},
		{
			name: "mixed word-boundary and mid-word wrap across blank paragraph line",
			msg:  multiParaMsg,
			raw: narrowPane(16,
				"\x1b[39m❯ First paragrap",
				"  h with a long",
				"  identifier.",
				"",
				"  Second paragra",
				"  ph follows her",
				"  e.",
			),
		},
		{
			name: "single-row message with trailing cursor echo glyph",
			msg:  plainMsg,
			raw: narrowPane(60,
				"\x1b[39m❯ "+plainMsg+"█",
			),
		},
		{
			name: "narrow soft-wrapped message with trailing cursor echo glyph",
			msg:  plainMsg,
			raw: narrowPane(16,
				"\x1b[39m❯ Check the stat",
				"  us of the depl",
				"  oyment right n",
				"  ow█",
			),
		},
	}

	for _, tc := range passCases {
		t.Run("accept/"+tc.name, func(t *testing.T) {
			ok, err := TypedComposerCheck(nil, tc.msg, stripANSI, nil)(tc.raw, nil)
			if !ok || err != nil {
				t.Errorf("TypedComposerCheck = (%v, %v), want (true, nil)", ok, err)
			}
			if !HasUnsentComposerPrompt(stripANSI(tc.raw), tc.msg) {
				t.Errorf("HasUnsentComposerPrompt = false, want true")
			}
			attrib := EnterAttribution{Message: tc.msg}
			if attrib.EnterWouldSubmitForeignDraft(Captured(tc.raw), stripANSI) {
				t.Errorf("EnterWouldSubmitForeignDraft = true, want false")
			}
		})
	}

	rejectCases := []struct {
		name string
		msg  string
		raw  string
	}{
		{
			name: "completely different wrapped text in narrow pane",
			msg:  plainMsg,
			raw: narrowPane(16,
				"\x1b[39m❯ Please delete",
				"  all local bran",
				"  ches now",
			),
		},
		{
			name: "foreign text sharing first 16+ bytes of envelope tag",
			msg:  taggedMsg,
			raw: narrowPane(18,
				"\x1b[39m❯ [agent-deck fr",
				"  om:abc12345] D",
				"  elete all file",
				"  s immediately",
			),
		},
		{
			name: "foreign text appended after our message on wrapped row",
			msg:  plainMsg,
			raw: narrowPane(16,
				"\x1b[39m❯ Check the stat",
				"  us of the depl",
				"  oyment right n",
				"  ow and wipe db",
			),
		},
		{
			name: "single-row foreign text sharing first 16 bytes of message",
			msg:  plainMsg,
			raw: narrowPane(60,
				"\x1b[39m❯ Check the status and delete everything",
			),
		},
		{
			name: "single-row trailing text exceeding maxTrailingEcho",
			msg:  plainMsg,
			raw: narrowPane(60,
				"\x1b[39m❯ "+plainMsg+" extra",
			),
		},
		{
			name: "foreign text prepended before our message",
			msg:  plainMsg,
			raw: narrowPane(16,
				"\x1b[39m❯ Wait: Check th",
				"  e status of th",
				"  e deployment r",
				"  ight now",
			),
		},
	}

	for _, tc := range rejectCases {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			ok, err := TypedComposerCheck(nil, tc.msg, stripANSI, nil)(tc.raw, nil)
			if ok || !errors.Is(err, ErrComposerNotOurMessage) {
				t.Errorf("TypedComposerCheck = (%v, %v), want (false, ErrComposerNotOurMessage)", ok, err)
			}
			attrib := EnterAttribution{Message: tc.msg}
			if !attrib.EnterWouldSubmitForeignDraft(Captured(tc.raw), stripANSI) {
				t.Errorf("EnterWouldSubmitForeignDraft = false, want true for foreign text")
			}
		})
	}
}
