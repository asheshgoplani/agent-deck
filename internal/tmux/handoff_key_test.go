package tmux

import "testing"

func TestResolveAttachInterrupt_HandoffKey(t *testing.T) {
	opts := AttachOptions{HandoffKeyByte: 0x08}
	for _, tc := range []struct {
		name string
		data string
	}{
		{"raw ctrl+h", "\x08"},
		{"modifyOtherKeys", "\x1b[27;5;104~"},
		{"kitty csi-u", "\x1b[104;5u"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			idx, intent := resolveAttachInterrupt([]byte("ab"+tc.data), 0x11, opts)
			if idx != 2 || intent != HandoffRequested {
				t.Fatalf("resolveAttachInterrupt = (%d, %v), want (2, HandoffRequested)", idx, intent)
			}
		})
	}

	if idx, intent := indexHandoffKey([]byte("\x08"), AttachOptions{}); idx != -1 || intent != SwitchNone {
		t.Fatalf("disabled handoff key = (%d, %v), want (-1, SwitchNone)", idx, intent)
	}
	if idx, intent := resolveAttachInterrupt([]byte("\x11\x08"), 0x11, opts); idx != 0 || intent != SwitchNone {
		t.Fatalf("detach must beat handoff: (%d, %v)", idx, intent)
	}
	// Precedence for a configured collision remains switch > handoff > scrollback.
	collide := AttachOptions{SwitchKeyByte: 0x08, HandoffKeyByte: 0x08, ScrollbackKeyByte: 0x08}
	if idx, intent := resolveAttachInterrupt([]byte("\x08"), 0x11, collide); idx != 0 || intent != SwitchRequested {
		t.Fatalf("colliding switch/handoff/scrollback = (%d, %v), want switch", idx, intent)
	}
	scrollAndHandoff := AttachOptions{HandoffKeyByte: 0x08, ScrollbackKeyByte: 0x08}
	if idx, intent := resolveAttachInterrupt([]byte("\x08"), 0x11, scrollAndHandoff); idx != 0 || intent != HandoffRequested {
		t.Fatalf("colliding handoff/scrollback = (%d, %v), want handoff", idx, intent)
	}
}
