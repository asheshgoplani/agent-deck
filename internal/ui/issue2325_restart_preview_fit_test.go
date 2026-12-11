package ui

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Regression for #2325: after restarting a TUI session the embedded preview
// kept the outer terminal's size, because the restarted tmux window was never
// fitted to the preview viewport. Both restart entry points (restartSession
// and the fresh variant) must fit the selected, detached embedded preview;
// anything that does not own detached geometry (classic layout, an interactive
// embedded viewer, a non-selected row) must be left alone.
func TestRegression_Issue2325_RestartFitsDetachedEmbeddedPreview(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}

	cases := []struct {
		name         string
		embedded     bool // embeddedLayout
		interactive  bool // embeddedMode (a viewer owns the geometry)
		selectOther  bool // cursor on another session
		wantResizeTo bool
	}{
		{name: "selected session in embedded layout is fitted", embedded: true, wantResizeTo: true},
		{name: "classic preview layout is left alone", embedded: false},
		{name: "interactive embedded viewer keeps its geometry", embedded: true, interactive: true},
		{name: "non-selected session is left alone", embedded: true, selectOther: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			socket := "ad2325-" + strings.NewReplacer(" ", "-", "/", "-").Replace(strings.ToLower(tc.name))
			if len(socket) > 30 {
				socket = socket[:30]
			}
			ctl := func(args ...string) string {
				t.Helper()
				out, err := exec.Command("tmux", append([]string{"-L", socket}, args...)...).CombinedOutput()
				if err != nil {
					t.Fatalf("tmux %v: %v: %s", args, err, out)
				}
				return strings.TrimSpace(string(out))
			}
			_ = exec.Command("tmux", "-L", socket, "kill-server").Run()
			ctl("new-session", "-d", "-x", "80", "-y", "24", "-s", "agentdeck_restart_2325", "sleep", "300")
			t.Cleanup(func() { _ = exec.Command("tmux", "-L", socket, "kill-server").Run() })
			ctl("set-option", "-t", "agentdeck_restart_2325", "status", "off")
			ctl("set-option", "-w", "-t", "agentdeck_restart_2325", "window-size", "latest")
			geometry := func() string {
				return ctl("display-message", "-p", "-t", "agentdeck_restart_2325", "#{window_width}x#{window_height}")
			}
			if got := geometry(); got != "80x24" {
				t.Fatalf("fixture geometry = %s, want 80x24", got)
			}

			restarted := session.NewInstanceWithTool("restarted", "/tmp/grp/proj", "claude")
			restarted.SetTmuxSessionForTest(&tmux.Session{Name: "agentdeck_restart_2325", SocketName: socket})
			other := session.NewInstanceWithTool("other", "/tmp/grp/proj", "claude")

			h := NewHome()
			h.width, h.height = 140, 44
			h.initialLoading = false
			h.embeddedLayout = tc.embedded
			h.embeddedMode = tc.interactive
			h.instancesMu.Lock()
			h.instances = []*session.Instance{restarted, other}
			h.instanceByID = map[string]*session.Instance{restarted.ID: restarted, other.ID: other}
			h.instancesMu.Unlock()
			h.groupTree = session.NewGroupTree(h.instances)
			h.rebuildFlatItems()
			selected := restarted.ID
			if tc.selectOther {
				selected = other.ID
			}
			found := false
			for i, item := range h.flatItems {
				if item.Type == session.ItemTypeSession && item.Session != nil && item.Session.ID == selected {
					h.cursor, found = i, true
				}
			}
			if !found {
				t.Fatal("fixture: session row not found")
			}
			if h.getLayoutMode() == LayoutModeSingle {
				t.Fatalf("fixture: layout is single column at width %d", h.width)
			}

			want := "80x24"
			if tc.wantResizeTo {
				size := h.embeddedTerminalSize()
				if size.Cols < 1 || size.Rows < 1 {
					t.Fatalf("fixture: embedded size %+v", size)
				}
				want = fmt.Sprintf("%dx%d", size.Cols, size.Rows)
				if want == "80x24" {
					t.Fatal("fixture: embedded size equals the initial geometry, the test cannot tell them apart")
				}
			}

			restartFresh := func(*session.Instance) error { return nil }
			persist := func(*session.Instance) error { return nil }
			msg := h.restartSessionFreshWith(restarted, persist, restartFresh)()
			done, ok := msg.(sessionRestartedMsg)
			if !ok || done.err != nil {
				t.Fatalf("restart result = %#v", msg)
			}
			if got := geometry(); got != want {
				t.Fatalf("window geometry after restart = %s, want %s", got, want)
			}
		})
	}
}
