package ui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Both ways into the dialog from inside a session prefill it while a web edit
// writes the same session. Run with -race.
func TestHandoffShortcutPrefillExcludesWebEdits(t *testing.T) {
	open := map[string]func(*Home, string){
		"attach return": func(h *Home, id string) {
			_, _ = h.Update(openHarnessSwitchMsg{fromSessionID: id})
		},
		"embedded pane": func(h *Home, id string) {
			h.insertMode, h.embeddedMode, h.insertModeSessionID = true, true, id
			_, _ = h.handleInsertModeKey(tea.KeyMsg{Type: tea.KeyCtrlX})
		},
	}
	edits := map[string]func(i int, dirs []string) string{
		session.FieldTitle:     func(i int, _ []string) string { return fmt.Sprintf("title %d", i) },
		session.FieldTool:      func(i int, _ []string) string { return []string{"claude", "gemini"}[i%2] },
		session.FieldPath:      func(i int, dirs []string) string { return dirs[i%2] },
		session.FieldExtraArgs: func(i int, _ []string) string { return fmt.Sprintf("--arg-%d", i) },
	}
	for way, show := range open {
		for field, value := range edits {
			t.Run(way+"/"+field, func(t *testing.T) {
				withTempAgentDeckHome(t, "[hotkeys]\nswitch_harness = \"ctrl+x\"\n")
				h, inst, _, _ := issue3639Home(t)
				t.Cleanup(h.cancel)
				dirs := []string{t.TempDir(), t.TempDir()}
				m := NewWebMutator(h)
				stop, done := make(chan struct{}), make(chan struct{})
				go func() {
					defer close(done)
					for i := 0; ; i++ {
						select {
						case <-stop:
							return
						default:
						}
						if _, _, err := m.UpdateSession(inst.ID, map[string]string{field: value(i, dirs)}); err != nil {
							t.Errorf("web edit: %v", err)
							return
						}
					}
				}()
				for deadline := time.Now().Add(200 * time.Millisecond); time.Now().Before(deadline); {
					show(h, inst.ID)
					if !h.editSessionDialog.IsVisible() || h.editSessionDialog.SessionID() != inst.ID {
						t.Error("the dialog did not open for the focused session")
						break
					}
					h.editSessionDialog.Hide()
				}
				close(stop)
				<-done
			})
		}
	}
}

// The attach loop, the embedded pane and the help must agree on whether a
// binding takes effect.
func TestSwitchHarnessEffectiveKey(t *testing.T) {
	for _, tc := range []struct {
		name     string
		bindings map[string]string
		want     byte
	}{
		{"unbound", nil, 0},
		{"documented example", map[string]string{"switch_harness": "ctrl+]"}, 0x1d},
		{"letter", map[string]string{"switch_harness": "ctrl+x"}, 0x18},
		{"sidebar signal", map[string]string{"switch_harness": "ctrl+g"}, 0},
		{"tab", map[string]string{"switch_harness": "ctrl+i"}, 0},
		{"enter", map[string]string{"switch_harness": "ctrl+m"}, 0},
		{"default detach", map[string]string{"switch_harness": "ctrl+q"}, 0},
		{"ctrl+q with detach rebound", map[string]string{"switch_harness": "ctrl+q", "detach": "ctrl+x"}, 0},
		{"rebound detach", map[string]string{"switch_harness": "ctrl+x", "detach": "ctrl+x"}, 0},
		{"switch_session", map[string]string{"switch_harness": "ctrl+s", "switch_session": "ctrl+s"}, 0},
		{"ctrl+s alone", map[string]string{"switch_harness": "ctrl+s"}, 0x13},
		{"no control byte", map[string]string{"switch_harness": "ctrl+tab"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var config strings.Builder
			config.WriteString("[hotkeys]\n")
			for action, key := range tc.bindings {
				fmt.Fprintf(&config, "%s = %q\n", action, key)
			}
			withTempAgentDeckHome(t, config.String())
			h := NewHome()
			t.Cleanup(h.cancel)
			if got := h.attachOptions(nil).HandoffKeyByte; got != tc.want {
				t.Errorf("attach key = %#x, want %#x", got, tc.want)
			}
			h.insertModeSessionID = "s"
			if got := h.embeddedHandoffByte(); got != tc.want {
				t.Errorf("embedded key = %#x, want %#x", got, tc.want)
			}
			listed := false
			for _, sec := range fullHelpOverlay(resolveHotkeys(tc.bindings)).allKeySections() {
				for _, row := range sec.items {
					listed = listed || row[0] != "" && strings.Contains(row[1], "Switch harness")
				}
			}
			if listed != (tc.want != 0) {
				t.Errorf("listed in help = %v, want %v", listed, tc.want != 0)
			}
		})
	}
}

// The overview keeps its own meaning for every key bound to switch_harness.
func TestSwitchHarnessNeverClaimsAnOverviewKey(t *testing.T) {
	for _, key := range []string{"ctrl+g", "ctrl+h", "ctrl+q", "ctrl+s", "ctrl+x"} {
		with := map[string]string{"switch_session": "ctrl+s", "switch_harness": key}
		without := map[string]string{"switch_session": "ctrl+s"}
		h := &Home{}
		h.setHotkeys(resolveHotkeys(without))
		want := h.normalizeMainKey(key)
		h.setHotkeys(resolveHotkeys(with))
		if got := h.normalizeMainKey(key); got != want {
			t.Errorf("overview sees %s as %q, want %q", key, got, want)
		}
	}
	withTempAgentDeckHome(t, "[hotkeys]\nswitch_session = \"ctrl+s\"\nswitch_harness = \"ctrl+s\"\n")
	h, inst, _, _ := issue3639Home(t)
	t.Cleanup(h.cancel)
	issue3639Select(t, h, inst.ID)
	_, _ = h.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
	if h.editSessionDialog.IsVisible() {
		t.Error("ctrl+s bound to both opened Edit Session, want the session switcher")
	}
}

// The router accepts the chord, then the pane's start or input fails before
// Home handles the key. The key still belongs to that pane, not to the
// overview's selected row.
func TestEmbeddedHandoffKeySurvivesThePaneClosing(t *testing.T) {
	for name, fail := range map[string]func(h *Home) tea.Msg{
		"connect cancelled": func(h *Home) tea.Msg {
			return embeddedStartMsg{generation: h.embeddedGeneration, err: context.Canceled}
		},
		"input failed": func(h *Home) tea.Msg {
			return embeddedInputErrorMsg{generation: h.embeddedGeneration, err: errors.New("closed")}
		},
	} {
		t.Run(name, func(t *testing.T) {
			withTempAgentDeckHome(t, "[hotkeys]\nswitch_harness = \"ctrl+x\"\n")
			h, focused, _, selected := issue3639Home(t)
			t.Cleanup(h.cancel)
			issue3639Select(t, h, selected.ID)
			r := NewSessionInputRouter(nil)
			h.sessionInput = r
			h.insertMode, h.embeddedMode, h.insertModeSessionID = true, true, focused.ID
			h.embeddedGeneration++
			h.embeddedInput = r.BeginConnectingWithHotkeys(h.ctx, h.embeddedGeneration, terminalCellRect{Width: 80, Height: 24}, 0, h.embeddedHandoffByte())

			r.mu.Lock()
			r.rawBuf = append(r.rawBuf[:0], 0x18)
			dashboard, _ := r.routeEmbeddedLocked(true)
			r.mu.Unlock()
			if string(dashboard) != "\x18" {
				t.Fatalf("dashboard bytes = %q, want ctrl+x", dashboard)
			}
			_, _ = h.Update(fail(h))
			if h.insertMode {
				t.Fatal("precondition: insert mode should have ended")
			}
			_, _ = h.Update(tea.KeyMsg{Type: tea.KeyCtrlX})
			if !h.editSessionDialog.IsVisible() || h.editSessionDialog.SessionID() != focused.ID {
				t.Fatalf("dialog visible = %v for %q, want it for %q", h.editSessionDialog.IsVisible(), h.editSessionDialog.SessionID(), focused.ID)
			}

			// Only that one key is claimed.
			h.editSessionDialog.Hide()
			_, _ = h.Update(tea.KeyMsg{Type: tea.KeyCtrlX})
			if h.editSessionDialog.IsVisible() {
				t.Fatal("a later overview key opened the dialog")
			}
		})
	}
}

// Every in-session key that returns to the deck ends the attach, so its time
// is recorded and not added to a later one.
func TestAttachReturnKeysEndAttachTelemetry(t *testing.T) {
	for name, msg := range map[string]func(id string) tea.Msg{
		"harness":    func(id string) tea.Msg { return openHarnessSwitchMsg{fromSessionID: id} },
		"switcher":   func(id string) tea.Msg { return openSwitcherMsg{fromSessionID: id} },
		"scrollback": func(id string) tea.Msg { return openScrollbackMsg{fromSessionID: id} },
	} {
		t.Run(name, func(t *testing.T) {
			withTempAgentDeckHome(t, "")
			h, inst, _, _ := issue3639Home(t)
			t.Cleanup(h.cancel)
			h.telemetryAttachStart(inst)
			_, _ = h.Update(msg(inst.ID))
			if !h.tel.attachAt.IsZero() {
				t.Fatal("the attach is still counted as running")
			}
		})
	}
}
