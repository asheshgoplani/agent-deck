package main

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// foreignChannelRig is the real CLI on a private tmux server that another
// session left with values of every channel, and the conductor bob.
type foreignChannelRig struct {
	bin, home, dir string
	env            []string
}

const foreignChannelValue = "OTHER-SESSIONS-"

var foreignChannelVars = []string{
	"TELEGRAM_BOT_TOKEN", "TELEGRAM_STATE_DIR", "TELEGRAM_EXTRA",
	"DISCORD_BOT_TOKEN", "DISCORD_STATE_DIR", "DISCORD_EXTRA",
	"SLACK_BOT_TOKEN", "SLACK_APP_TOKEN",
}

func newForeignChannelRig(t *testing.T, shellConfig, config string) *foreignChannelRig {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	bin := agentDeckBinaryAs(t, "agent-deck")
	home := t.TempDir()
	r := &foreignChannelRig{bin: bin, home: home, dir: filepath.Join(home, "data/agent-deck/conductor/bob")}
	write := func(path, body string, mode os.FileMode) {
		path = filepath.Join(home, path)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte(body), mode))
	}
	write("bin/claude", "#!/bin/sh\n[ -n \"$TMUX_PANE\" ] && [ \"$1\" != --version ] || { echo 1.0.0; exit 0; }\nenv > \"$PWD/rec.tmp\" && mv \"$PWD/rec.tmp\" \"$PWD/rec\"\nexec sleep 300\n", 0o755)
	write(".claude/settings.json", "{}", 0o600)
	write("config/agent-deck/config.toml", "[conductor]\nrecovery_turn = false\n[tmux]\nsocket_name = \"s\"\nlaunch_as = \"direct\"\n[updates]\nauto_update = false\ncheck_enabled = false\n[shell]\n"+shellConfig+"\n"+config, 0o600)
	write("data/agent-deck/conductor/bob/meta.json", `{"name":"bob","agent":"claude","profile":"default","created_at":"2026-12-01T00:00:00Z"}`, 0o600)
	tmuxDir, err := os.MkdirTemp("", "fc") // short, for the socket path
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(tmuxDir) })
	r.env = []string{
		"HOME=" + home, "PATH=" + filepath.Join(home, "bin") + string(os.PathListSeparator) + filepath.Dir(bin) + string(os.PathListSeparator) + os.Getenv("PATH"),
		"XDG_CONFIG_HOME=" + filepath.Join(home, "config"), "XDG_DATA_HOME=" + filepath.Join(home, "data"), "XDG_STATE_HOME=" + filepath.Join(home, "state"),
		"XDG_RUNTIME_DIR=" + tmuxDir, "TMUX_TMPDIR=" + tmuxDir, "TERM=xterm-256color", "SHELL=/bin/bash", "LANG=C.UTF-8",
	}
	server := append([]string{"AGENTDECK_INSTANCE_ID=another", "AGENTDECK_TITLE=another"}, r.env...)
	for _, name := range foreignChannelVars {
		server = append(server, name+"="+foreignChannelValue+name)
	}
	hold := exec.Command("tmux", "-L", "s", "new-session", "-d", "-s", "hold", "sleep 900")
	hold.Env = server
	out, err := hold.CombinedOutput()
	require.NoError(t, err, string(out))
	t.Cleanup(func() {
		stop := exec.Command("tmux", "-L", "s", "kill-server")
		stop.Env = r.env
		_ = stop.Run()
	})
	return r
}

func (r *foreignChannelRig) cli(args ...string) string {
	cmd := exec.Command(r.bin, args...)
	cmd.Env, cmd.Dir = r.env, r.home
	out, _ := cmd.CombinedOutput()
	return string(out)
}

// launches starts the conductor, then restarts it with its pane alive, and
// gives check the agent's environment after each.
func (r *foreignChannelRig) launches(t *testing.T, plugin string, check func(t *testing.T, env map[string]string)) {
	t.Helper()
	for _, step := range []struct {
		name string
		args []string
	}{
		{"start", []string{"launch", r.dir, "-c", "claude", "-t", "conductor-bob", "-g", "conductor", "-channel", "plugin:" + plugin + "@claude-plugins-official"}},
		{"live restart", []string{"session", "restart", "conductor-bob", "--force"}},
	} {
		t.Run(step.name, func(t *testing.T) {
			rec := filepath.Join(r.dir, "rec")
			_ = os.Remove(rec)
			out := r.cli(step.args...)
			env := map[string]string{}
			require.Eventually(t, func() bool {
				data, err := os.ReadFile(rec)
				for _, line := range strings.Split(string(data), "\n") {
					if k, v, ok := strings.Cut(line, "="); ok {
						env[k] = v
					}
				}
				return err == nil
			}, 20*time.Second, 20*time.Millisecond, "the agent did not start: %s", out)
			require.NotContains(t, out, foreignChannelValue, "a value was printed")
			check(t, env)
		})
	}
}

// warnings is what each report says, checked to print no value.
func (r *foreignChannelRig) warnings(t *testing.T) map[string]string {
	t.Helper()
	reports := map[string]string{
		"session show":     r.cli("session", "show", "conductor-bob"),
		"conductor status": r.cli("conductor", "status", "bob"),
		"doctor":           r.cli("doctor"),
	}
	for name, out := range reports {
		require.NotContains(t, out, foreignChannelValue, name)
	}
	require.NoError(t, filepath.WalkDir(r.home, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() || path == filepath.Join(r.dir, "rec") {
			return err
		}
		data, err := os.ReadFile(path)
		if err == nil {
			require.False(t, bytes.Contains(data, []byte(foreignChannelValue)), "a value is in %s", path)
		}
		return err
	}))
	return reports
}

// The token in the folder a channel plugin reads by itself is the conductor's
// own. Nothing of that channel then comes from another session.
func TestConductorWithBotInAccountFolder(t *testing.T) {
	ownDir := "[conductors.bob.claude]\nconfig_dir = \"~/.claude-bob\"\n"
	for name, tc := range map[string]struct{ plugin, config, folder string }{
		"telegram":                 {"telegram", "", ".claude"},
		"telegram, own config_dir": {"telegram", ownDir, ".claude-bob"},
		"discord":                  {"discord", "", ".claude"},
		"discord, own config_dir":  {"discord", ownDir, ".claude"}, // the plugin ignores CLAUDE_CONFIG_DIR
	} {
		t.Run(name, func(t *testing.T) {
			r := newForeignChannelRig(t, "", tc.config)
			prefix := strings.ToUpper(tc.plugin) + "_"
			folder := filepath.Join(r.home, tc.folder, "channels", tc.plugin)
			require.NoError(t, os.MkdirAll(folder, 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(folder, ".env"), []byte(prefix+"BOT_TOKEN=own\n"), 0o600))
			r.launches(t, tc.plugin, func(t *testing.T, env map[string]string) {
				for k, v := range env {
					if strings.HasPrefix(k, prefix) {
						t.Errorf("%s = %q, want the plugin to read its own folder", k, v)
					}
				}
				require.Equal(t, foreignChannelValue+"SLACK_BOT_TOKEN", env["SLACK_BOT_TOKEN"], "a channel without its own setting")
				if dir := env["CLAUDE_CONFIG_DIR"]; dir != "" && tc.plugin == "telegram" {
					require.FileExists(t, filepath.Join(dir, "channels/telegram/.env"), "the plugin finds its token there")
				}
			})
			for report, out := range r.warnings(t) {
				require.NotContains(t, out, prefix+"BOT_TOKEN", "%s: it has its own", report)
				require.Contains(t, out, prefix+"STATE_DIR was left in the tmux server", report)
			}
		})
	}
}

// Without a token of its own the conductor keeps the inherited channel, and
// every report says so.
func TestConductorWithoutOwnBotKeepsInheritedChannel(t *testing.T) {
	for name, tc := range map[string]struct{ plugin, config, file, body string }{
		"telegram, nothing":                     {"telegram", "", "", ""},
		"telegram, folder without a token":      {"telegram", "", ".claude/channels/telegram/access.json", "{}"},
		"telegram, .env without a token":        {"telegram", "", ".claude/channels/telegram/.env", "TELEGRAM_BOT_TOKEN=\nOTHER=1\n"},
		"telegram, token of another account":    {"telegram", "[conductors.bob.claude]\nconfig_dir = \"~/.claude-bob\"\n", ".claude/channels/telegram/.env", "TELEGRAM_BOT_TOKEN=x\n"},
		"discord, nothing":                      {"discord", "", "", ""},
		"discord, folder the plugin ignores":    {"discord", "[conductors.bob.claude]\nconfig_dir = \"~/.claude-bob\"\n", ".claude-bob/channels/discord/.env", "DISCORD_BOT_TOKEN=x\n"},
		"slack, which has no folder it can use": {"slack", "", ".claude/channels/slack/.env", "SLACK_BOT_TOKEN=x\n"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newForeignChannelRig(t, "", tc.config)
			if tc.file != "" {
				path := filepath.Join(r.home, tc.file)
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
				require.NoError(t, os.WriteFile(path, []byte(tc.body), 0o600))
			}
			r.launches(t, tc.plugin, func(t *testing.T, env map[string]string) {
				for _, name := range foreignChannelVars {
					require.Equal(t, foreignChannelValue+name, env[name])
				}
			})
			for report, out := range r.warnings(t) {
				require.Contains(t, out, strings.ToUpper(tc.plugin)+"_BOT_TOKEN comes only from the tmux server", report)
				require.Contains(t, out, "under [conductors.bob.claude.env] in", report)
			}
		})
	}
}
