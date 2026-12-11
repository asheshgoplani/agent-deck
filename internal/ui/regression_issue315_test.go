package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Regression for #315: the TUI YOLO toggle ("y") and the [YOLO] row badge
// only worked for Gemini sessions; on a Codex session "y" did nothing and a
// Codex session running with --yolo showed no badge. Every tool the toggle
// supports must flip its per-session YOLO override on "y", flip it back on a
// second "y", and show [YOLO] on its row exactly while the override is on.
func TestRegression_Issue315_YoloToggleAndBadgePerTool(t *testing.T) {
	cases := []struct {
		tool string
		yolo func(*session.Instance) *bool
	}{
		{"gemini", func(i *session.Instance) *bool { return i.GeminiYoloMode }},
		{"codex", func(i *session.Instance) *bool {
			if o := i.GetCodexOptions(); o != nil {
				return o.YoloMode
			}
			return nil
		}},
		{"hermes", func(i *session.Instance) *bool {
			if o := i.GetHermesOptions(); o != nil {
				return o.YoloMode
			}
			return nil
		}},
	}
	for _, tc := range cases {
		t.Run(tc.tool, func(t *testing.T) {
			setXDGTestHome(t) // no global yolo_mode: the toggle starts from off

			inst := session.NewInstanceWithTool("yolo-"+tc.tool, t.TempDir(), tc.tool)
			inst.Status = session.StatusIdle // not running: toggling must not restart

			h := NewHome()
			h.width, h.height = 240, 40
			h.initialLoading = false
			h.flatItems = []session.Item{{Type: session.ItemTypeSession, Session: inst, Level: 1, IsLastInGroup: true}}
			h.cursor = 0

			pressY := func() {
				t.Helper()
				h.handleMainKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
			}
			badge := func() bool {
				h.refreshSessionRenderSnapshot([]*session.Instance{inst})
				var b strings.Builder
				h.renderSessionItem(&b, h.flatItems[0], false, h.getSessionRenderSnapshot(), 240)
				return strings.Contains(b.String(), "[YOLO]")
			}

			if badge() {
				t.Fatalf("%s: [YOLO] badge shown before YOLO was enabled", tc.tool)
			}

			pressY()
			if got := tc.yolo(inst); got == nil || !*got {
				t.Fatalf("%s: after \"y\" the per-session YOLO override = %v, want true", tc.tool, got)
			}
			if !badge() {
				t.Errorf("%s: YOLO is on but the row shows no [YOLO] badge", tc.tool)
			}

			pressY()
			if got := tc.yolo(inst); got == nil || *got {
				t.Fatalf("%s: after a second \"y\" the per-session YOLO override = %v, want false", tc.tool, got)
			}
			if badge() {
				t.Errorf("%s: YOLO is off but the row still shows a [YOLO] badge", tc.tool)
			}
		})
	}
}
