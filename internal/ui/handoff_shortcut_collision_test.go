package ui

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

func TestSwitchHarnessRefusesKeysTerminalsShare(t *testing.T) {
	for _, key := range []string{"ctrl+i", "ctrl+m", "ctrl+g"} {
		if got := ResolvedSwitchHarnessByte(map[string]string{"switch_harness": key}); got != 0 {
			t.Errorf("switch_harness = %q resolves to %#x, want it refused", key, got)
		}
	}
}

func TestInsertModeHandoffKeyYieldsToSwitchSession(t *testing.T) {
	withTempAgentDeckHome(t, "[hotkeys]\nswitch_session = \"ctrl+x\"\nswitch_harness = \"ctrl+x\"\n")
	home := NewHome()
	home.insertMode, home.insertModeSessionID = true, "s"
	if home.isHandoffKey(tea.KeyMsg{Type: tea.KeyCtrlX}) {
		t.Fatal("the colliding chord opened the harness switcher")
	}
}

func TestLegacyInsertModeHandoffKeyWorksForRemoteSession(t *testing.T) {
	withTempAgentDeckHome(t, "[hotkeys]\nswitch_harness = \"ctrl+x\"\n[remotes.lab]\nhost = \"alice@lab.example\"\n")
	home := NewHome()
	home.width, home.height = 120, 40
	home.remoteSessions = map[string][]session.RemoteSessionInfo{"lab": {{ID: "r1", Title: "remote", Tool: "gemini", Status: "idle", RemoteName: "lab"}}}
	home.insertMode, home.insertModeRemoteName, home.insertModeRemoteID = true, "lab", "r1"
	_, _ = home.handleInsertModeKey(tea.KeyMsg{Type: tea.KeyCtrlX})
	if home.insertMode || !home.editSessionDialog.IsVisible() || home.editSessionDialog.SessionID() != "r1" {
		t.Fatalf("insert mode = %v, dialog session = %q; want the remote switcher", home.insertMode, home.editSessionDialog.SessionID())
	}
}

func TestWindowAttachLeavesScrollbackKeysAlone(t *testing.T) {
	withTempAgentDeckHome(t, "[hotkeys]\nswitch_harness = \"ctrl+x\"\nscrollback = \"ctrl+y\"\n")
	home := NewHome()
	opts, stop := home.windowAttachOptions(tmux.NewSession("w", t.TempDir()), "gemini")
	defer stop()
	if opts.ScrollbackOnPageUp || opts.ScrollbackKeyByte != 0 {
		t.Fatalf("window attach takes scrollback keys: %+v", opts)
	}
	if opts.HandoffKeyByte != 0x18 {
		t.Fatalf("window attach handoff key = %#x, want ctrl+x", opts.HandoffKeyByte)
	}
}

func TestTakeNotifSwitchTargetConsumesTheSwitch(t *testing.T) {
	withTempAgentDeckHome(t, "")
	home := NewHome()
	other := session.NewInstanceWithTool("other", t.TempDir(), "gemini")
	home.instanceByID = map[string]*session.Instance{other.ID: other}
	home.lastNotifSwitchID = other.ID
	if got := home.takeNotifSwitchTarget("attached"); got != other {
		t.Fatalf("target = %v, want the session on screen", got)
	}
	if home.lastNotifSwitchID != "" || home.takeNotifSwitchTarget("attached") != nil {
		t.Fatal("the switch was not consumed")
	}
}
