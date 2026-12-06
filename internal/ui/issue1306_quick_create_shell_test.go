package ui

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Regression for #1306: quick-create (N) on a shell session, on a group whose
// newest session is a shell, or with default_tool = "shell" stored the tool
// name "shell" as the command, so the pane ran `bash -c 'shell'` and died with
// "command not found". A shell quick-create must keep tool "shell" and an
// empty command (start the user's login shell).
func TestRegression_Issue1306_QuickCreateShellSendsNoCommand(t *testing.T) {
	skipIfNoTmuxBinaryUI(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	configDir := filepath.Join(home, ".config", "agent-deck")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatalf("mkdir config: %v", err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "config.toml"), []byte("default_tool = \"shell\"\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)

	shellInst := func(title, group string) *session.Instance {
		inst := session.NewInstanceWithGroupAndTool(title, t.TempDir(), group, "shell")
		inst.Command = ""
		inst.CreatedAt = time.Now().Add(-time.Minute)
		return inst
	}

	tests := []struct {
		name   string
		create func() tea.Cmd
	}{
		{"issue1306 cursor on shell session", func() tea.Cmd {
			src := shellInst("shell-src", "g1306")
			h := &Home{
				instances: []*session.Instance{src},
				flatItems: []session.Item{{Type: session.ItemTypeSession, Session: src}},
			}
			return h.quickCreateSession()
		}},
		{"issue1306 cursor on group whose newest session is a shell", func() tea.Cmd {
			src := shellInst("shell-grp", "g1306b")
			h := &Home{
				instances: []*session.Instance{src},
				flatItems: []session.Item{
					{Type: session.ItemTypeGroup, Group: &session.Group{Path: "g1306b", Name: "g1306b"}},
					{Type: session.ItemTypeSession, Session: src},
				},
			}
			return h.quickCreateSession()
		}},
		{"issue1306 quick-create at path with default_tool shell", func() tea.Cmd {
			h := &Home{}
			return h.quickCreateSessionAt(t.TempDir())
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cmd := tc.create()
			if cmd == nil {
				t.Fatal("quick-create returned nil cmd")
			}
			raw := cmd()
			msg, ok := raw.(sessionCreatedMsg)
			if !ok {
				t.Fatalf("quick-create returned %T, want sessionCreatedMsg", raw)
			}
			if msg.err != nil {
				t.Fatalf("create session failed: %v", msg.err)
			}
			inst := msg.instance
			if inst == nil {
				t.Fatal("created instance is nil")
			}
			t.Cleanup(func() { _ = inst.KillAndWait() })
			if inst.Tool != "shell" {
				t.Errorf("Tool = %q, want %q", inst.Tool, "shell")
			}
			if inst.Command != "" {
				t.Errorf("Command = %q, want empty (a literal %q is run as `bash -c '%s'` -> command not found)", inst.Command, inst.Command, inst.Command)
			}
		})
	}
}
