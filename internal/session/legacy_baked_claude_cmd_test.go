package session

import (
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadWithGroups_NormalizesLegacyBakedClaudeCommands(t *testing.T) {
	const sid = "3f2b8c1e-9a4d-4e7f-b6c5-0d1e2f3a4b5c"

	bakedCases := []struct {
		name    string
		command string
	}{
		{
			name:    "exec claude --resume",
			command: "exec claude --resume " + sid,
		},
		{
			name:    "exec claude --resume with skip permissions",
			command: "exec claude --resume " + sid + " --dangerously-skip-permissions",
		},
		{
			name:    "CLAUDE_CONFIG_DIR before exec claude --resume",
			command: "CLAUDE_CONFIG_DIR=/tmp/claude-work exec claude --resume " + sid + " --allow-dangerously-skip-permissions",
		},
		{
			name:    "quoted CLAUDE_CONFIG_DIR before exec claude --session-id",
			command: "CLAUDE_CONFIG_DIR='/tmp/my claude' exec claude --session-id " + sid,
		},
		{
			name:    "exec CLAUDE_CONFIG_DIR claude --resume",
			command: "exec CLAUDE_CONFIG_DIR=/tmp/claude-work claude --resume " + sid,
		},
		{
			name:    "exec CLAUDE_CONFIG_DIR claude",
			command: "exec CLAUDE_CONFIG_DIR=/tmp/claude-work claude",
		},
		{
			name:    "exec quoted CLAUDE_CONFIG_DIR claude with perm flag",
			command: "exec CLAUDE_CONFIG_DIR='/tmp/my claude' claude --dangerously-skip-permissions",
		},
	}

	for _, tc := range bakedCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			storage := newTestStorage(t)
			proj := t.TempDir()
			row := &statedb.InstanceRow{
				ID:          "baked-1",
				Title:       "baked",
				ProjectPath: proj,
				GroupPath:   "my-sessions",
				Command:     tc.command,
				Tool:        "claude",
				Status:      string(StatusIdle),
				ToolData:    []byte(`{"claude_session_id":"` + sid + `"}`),
			}
			if err := storage.GetDB().SaveInstance(row); err != nil {
				t.Fatalf("SaveInstance: %v", err)
			}

			loaded, _, err := storage.LoadWithGroups()
			if err != nil || len(loaded) != 1 {
				t.Fatalf("LoadWithGroups: err=%v len=%d", err, len(loaded))
			}
			inst := loaded[0]
			if inst.Command != "claude" {
				t.Fatalf("loaded Command = %q, want %q", inst.Command, "claude")
			}
			resumeCmd := inst.buildClaudeResumeCommand()
			if strings.Contains(resumeCmd, "exec exec ") || strings.Contains(resumeCmd, "exec CLAUDE_CONFIG_DIR=") {
				t.Fatalf("buildClaudeResumeCommand produced broken exec splice: %q", resumeCmd)
			}

			// Persisting the loaded instance commits the normalised command to SQLite.
			if err := storage.SaveWithGroups(loaded, nil); err != nil {
				t.Fatalf("SaveWithGroups: %v", err)
			}
			rows, err := storage.GetDB().LoadInstances()
			if err != nil || len(rows) != 1 {
				t.Fatalf("LoadInstances: err=%v len=%d", err, len(rows))
			}
			if rows[0].Command != "claude" {
				t.Fatalf("persisted Command after save = %q, want %q", rows[0].Command, "claude")
			}
		})
	}

	untouchedCases := []struct {
		name    string
		tool    string
		command string
	}{
		{
			name:    "custom wrapper command",
			tool:    "claude",
			command: "claude-dbx",
		},
		{
			name:    "custom wrapper with exec",
			tool:    "claude",
			command: "exec my-claude --resume " + sid,
		},
		{
			name:    "fork compound command",
			tool:    "claude",
			command: "cd '/tmp/p' && exec claude --session-id \"uuid\" --resume " + sid + " --fork-session",
		},
		{
			name:    "extra unknown flag",
			tool:    "claude",
			command: "exec claude --resume " + sid + " --model opus",
		},
		{
			name:    "unrelated env var prefix",
			tool:    "claude",
			command: "FOO=bar exec claude --resume " + sid,
		},
		{
			name:    "compound command with trailing semicolon",
			tool:    "claude",
			command: "exec claude --resume " + sid + "; echo done",
		},
		{
			name:    "non-claude tool",
			tool:    "shell",
			command: "exec claude --resume " + sid,
		},
		{
			name:    "plain exec claude without resume or config dir",
			tool:    "claude",
			command: "exec claude",
		},
	}

	for _, tc := range untouchedCases {
		t.Run("untouched/"+tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			storage := newTestStorage(t)
			row := &statedb.InstanceRow{
				ID:          "keep-1",
				Title:       "keep",
				ProjectPath: t.TempDir(),
				GroupPath:   "my-sessions",
				Command:     tc.command,
				Tool:        tc.tool,
				Status:      string(StatusIdle),
			}
			if err := storage.GetDB().SaveInstance(row); err != nil {
				t.Fatalf("SaveInstance: %v", err)
			}

			loaded, _, err := storage.LoadWithGroups()
			if err != nil || len(loaded) != 1 {
				t.Fatalf("LoadWithGroups: err=%v len=%d", err, len(loaded))
			}
			if loaded[0].Command != tc.command {
				t.Fatalf("loaded Command = %q, want untouched %q", loaded[0].Command, tc.command)
			}
		})
	}
}

func TestLegacyClaudeCommandKeepsUnmatchedID(t *testing.T) {
	const explicit = "3f2b8c1e-9a4d-4e7f-b6c5-0d1e2f3a4b5c"
	for _, flag := range []string{"--session-id", "--resume"} {
		for name, stored := range map[string]string{"missing": "", "different": "11111111-2222-3333-4444-555555555555"} {
			t.Run(flag+"/"+name, func(t *testing.T) {
				storage := newTestStorage(t)
				command := "exec claude " + flag + " " + explicit
				row := &statedb.InstanceRow{ID: "legacy", Title: "legacy", Tool: "claude",
					ProjectPath: t.TempDir(), Command: command, Status: string(StatusIdle)}
				if stored != "" {
					row.ToolData = []byte(`{"claude_session_id":"` + stored + `"}`)
				}
				require.NoError(t, storage.GetDB().SaveInstance(row))
				lite, _, err := storage.LoadLite()
				require.NoError(t, err)
				require.Len(t, lite, 1)
				assert.Equal(t, command, lite[0].Command)
				assert.Equal(t, stored, lite[0].ClaudeSessionID)

				loaded, _, err := storage.LoadWithGroups()
				require.NoError(t, err)
				require.Len(t, loaded, 1)
				assert.Equal(t, command, loaded[0].Command)
				assert.Equal(t, stored, loaded[0].ClaudeSessionID)
				require.NoError(t, storage.SaveWithGroups(loaded, nil))
				rows, err := storage.GetDB().LoadInstances()
				require.NoError(t, err)
				require.Len(t, rows, 1)
				assert.Equal(t, command, rows[0].Command)
				reloaded, err := storage.Load()
				require.NoError(t, err)
				assert.Equal(t, stored, reloaded[0].ClaudeSessionID)
				assert.True(t, reloaded[0].adoptExplicitClaudeSessionID("test"))
				assert.Equal(t, explicit, reloaded[0].ClaudeSessionID)
			})
		}
	}
}
