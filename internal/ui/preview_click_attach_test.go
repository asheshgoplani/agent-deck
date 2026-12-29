package ui

import (
	"fmt"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
	tea "github.com/charmbracelet/bubbletea"
)

// newPreviewClickTestHome lists a local session, one of its windows and a
// remote session, all attachable.
func newPreviewClickTestHome(width, height int, embedded bool) (*Home, *session.Instance) {
	inst := session.NewInstanceWithTool("preview-target", "/tmp/preview-target", "claude")
	inst.SetTmuxSessionForTest(tmux.NewSession("preview-target", "/tmp/preview-target"))
	remote := &session.RemoteSessionInfo{ID: "remote-1", Title: "lab-claude", Status: "running", Tool: "claude"}
	home := newTestHomeWithItems(width, height, []session.Item{
		{Type: session.ItemTypeSession, Session: inst},
		{Type: session.ItemTypeWindow, WindowSessionID: inst.ID, WindowIndex: 1, Level: 1},
		{Type: session.ItemTypeRemoteSession, RemoteSession: remote, RemoteName: "lab", Level: 1},
	})
	home.embeddedLayout = embedded
	home.instances = []*session.Instance{inst}
	home.instanceByID = map[string]*session.Instance{inst.ID: inst}
	home.sessionExists = func(*session.Instance) bool { return true }
	home.insertOpenKeySender = func(insertTargetRef) (insertKeySender, error) {
		return &fakeInsertKeySender{}, nil
	}
	return home, inst
}

// Clicking the terminal window only to focus it often lands in the preview.
// That must never open whatever session happens to be selected (#3555).
func TestPreviewClickDoesNothing(t *testing.T) {
	rows := []string{"session", "window", "remote session"}
	for _, layout := range []struct {
		name          string
		width, height int
		mode          string
	}{
		{"dual", 100, 30, LayoutModeDual},
		{"stacked", 65, 40, LayoutModeStacked},
	} {
		for _, embedded := range []bool{false, true} {
			for cursor, row := range rows {
				for _, running := range []bool{true, false} {
					name := fmt.Sprintf("%s/embedded=%t/%s/running=%t", layout.name, embedded, row, running)
					t.Run(name, func(t *testing.T) {
						h, _ := newPreviewClickTestHome(layout.width, layout.height, embedded)
						h.sessionExists = func(*session.Instance) bool { return running }
						h.cursor = cursor
						if got := h.getLayoutMode(); got != layout.mode {
							t.Fatalf("layout = %v, want %v", got, layout.mode)
						}
						x, y := h.sessionsPaneWidth()+paneSeparatorWidth+5, 10
						if layout.mode == LayoutModeStacked {
							x, y = 15, h.stackedPreviewTopY()+1
						}
						// The second press of a double click must not open it either.
						for press := 1; press <= 2; press++ {
							_, cmd := h.Update(tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
							if cmd != nil {
								t.Errorf("press %d returned a command, want none", press)
							}
							if h.isAttaching.Load() || h.embeddedMode || h.insertMode || len(h.resumingSessions) > 0 {
								t.Errorf("press %d opened the selected row: attaching=%t embedded=%t insert=%t restarting=%d",
									press, h.isAttaching.Load(), h.embeddedMode, h.insertMode, len(h.resumingSessions))
							}
							if h.cursor != cursor {
								t.Errorf("press %d moved the cursor to %d, want %d", press, h.cursor, cursor)
							}
						}
					})
				}
			}
		}
	}
}

func TestEnterStillOpensSelectedSession(t *testing.T) {
	h, inst := newPreviewClickTestHome(100, 30, true)
	_, cmd := h.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !h.embeddedMode || h.insertModeSessionID != inst.ID || cmd == nil {
		t.Fatalf("Enter did not open %q (embedded=%t id=%q cmd=%t)", inst.ID, h.embeddedMode, h.insertModeSessionID, cmd != nil)
	}
}

// The cost dashboard covers the list, so a click must not reach the row behind it.
func TestClickBlockedOnCostDashboard(t *testing.T) {
	for _, embedded := range []bool{false, true} {
		t.Run(fmt.Sprintf("embedded=%t", embedded), func(t *testing.T) {
			h, _ := newPreviewClickTestHome(100, 30, embedded)
			h.cursor = 2
			h.showCostDashboard = true
			y := h.getListContentStartY()
			if h.mouseYToItemIndex(y) != 0 {
				t.Fatalf("precondition: row %d is not the first list item", y)
			}
			h.lastClickIndex, h.lastClickItemID, h.lastClickTime = 0, h.clickedItemID(0), time.Now()

			_, cmd := h.Update(tea.MouseMsg{X: 5, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
			if cmd != nil || h.cursor != 2 || h.isAttaching.Load() || h.embeddedMode {
				t.Fatalf("click reached the list behind the cost dashboard: cmd=%t cursor=%d attaching=%t embedded=%t",
					cmd != nil, h.cursor, h.isAttaching.Load(), h.embeddedMode)
			}
		})
	}
}
