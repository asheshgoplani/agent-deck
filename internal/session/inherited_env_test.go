package session

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/childenv"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// These tests cover values that no failing setup step is needed for: they are
// in the tmux server's environment and reach every shell. The rig is
// launch_env_exec_test.go's.

func init() {
	for tool, cmd := range map[string]string{"codex": "codex", "gemini": "gemini", "pi": "pi", "hermes": "hermes", "kimi": "kimi"} {
		launchEnvTools[tool] = cmd
	}
}

// fromSessionServer is a server first started inside another session.
func fromSessionServer(names ...string) map[string]string {
	out := map[string]string{"AGENTDECK_INSTANCE_ID": foreignMarker + "ID", IdentityFileEnv: foreignMarker + "FILE"}
	for _, n := range names {
		out[n] = foreignMarker + n
	}
	return out
}

func requireNoForeign(t *testing.T, env map[string]string, names ...string) {
	t.Helper()
	for _, n := range names {
		if v, ok := env[n]; ok {
			t.Errorf("%s = %q reached the agent", n, v)
		}
	}
}

// requireDropped is for OpenCode and Copilot: their launches leave a detection
// goroutine behind that no test can join, so the prepared pane is checked.
func requireDropped(t *testing.T, server map[string]string, names ...string) {
	t.Helper()
	for _, tool := range []string{"opencode", "copilot"} {
		t.Run(tool, func(t *testing.T) {
			newLaunchEnvRigOn(t, "bash", "clean", tool, server)
			inst := NewInstanceWithTool("kid", t.TempDir(), tool)
			inst.dropInheritedEnv()
			require.Subset(t, inst.tmuxSession.DropInherited, names)
		})
	}
}

func appendConfig(t *testing.T, toml string) {
	t.Helper()
	path, err := GetUserConfigPath()
	require.NoError(t, err)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, append(data, toml...), 0o600))
	ClearUserConfigCache()
}

func launchBoth(t *testing.T, rig *launchEnvRig, check func(*testing.T, *Instance, map[string]string)) {
	t.Helper()
	for _, path := range []string{"start", "message", "restart-live", "restart-dead"} {
		if path == "message" && rig.tool != "claude" && rig.tool != "antigravity" {
			continue // the stand-in shows no prompt to send to
		}
		t.Run(path, func(t *testing.T) {
			inst, env := rig.launch(t, path)
			check(t, inst, env)
		})
	}
}

// Every tool, not only Claude, starts without the bot of a conductor.
func TestInheritedEnv_OtherToolsLoseTelegram(t *testing.T) {
	names := []string{"TELEGRAM_STATE_DIR", "TELEGRAM_BOT_TOKEN"}
	for _, tool := range []string{"antigravity", "codex", "gemini", "pi", "crush", "hermes", "kimi"} {
		t.Run(tool, func(t *testing.T) {
			rig := newLaunchEnvRigOn(t, "bash", "clean", tool, fromSessionServer(names...))
			launchBoth(t, rig, func(t *testing.T, _ *Instance, env map[string]string) { requireNoForeign(t, env, names...) })
		})
	}
	requireDropped(t, fromSessionServer(names...), names...)
}

func TestInheritedEnv_OtherTelegramNames(t *testing.T) {
	names := []string{"TELEGRAM_API_HASH", "TELEGRAM_API_ID", "TELEGRAM_ACCESS_MODE", "TELEGRAM_USER_ID", "TELEGRAM_ALLOWED_USERS"}
	for _, shell := range []string{"bash", "zsh", "sh", "fish"} {
		t.Run(shell, func(t *testing.T) {
			rig := newLaunchEnvRigOn(t, shell, "clean", "claude", fromSessionServer(names...))
			launchBoth(t, rig, func(t *testing.T, _ *Instance, env map[string]string) { requireNoForeign(t, env, names...) })
		})
	}
}

func TestInheritedEnv_EveryChannel(t *testing.T) {
	var names []string
	for _, c := range childenv.Channels {
		names = append(append(names, c.Known...), c.Prefix+"SOMETHING")
	}
	for _, tool := range []string{"claude", "codex"} {
		t.Run(tool, func(t *testing.T) {
			rig := newLaunchEnvRigOn(t, "bash", "clean", tool, fromSessionServer(names...))
			launchBoth(t, rig, func(t *testing.T, _ *Instance, env map[string]string) { requireNoForeign(t, env, names...) })
		})
	}
	// A session with a channel keeps that one and no other.
	t.Run("owner", func(t *testing.T) {
		rig := newLaunchEnvRigOn(t, "bash", "clean", "claude", fromSessionServer(names...))
		rig.prepare = func(i *Instance) { i.Channels = []string{"plugin:discord@claude-plugins-official"} }
		launchBoth(t, rig, func(t *testing.T, _ *Instance, env map[string]string) {
			require.Equal(t, foreignMarker+"DISCORD_STATE_DIR", env["DISCORD_STATE_DIR"])
			requireNoForeign(t, env, "SLACK_BOT_TOKEN", "TELEGRAM_BOT_TOKEN", "TELEGRAM_SOMETHING")
		})
	})
}

// Every way agent-deck starts a tmux server, with what that path leaves in the
// new server's environment.
func TestInheritedEnv_StartPaths(t *testing.T) {
	noService := func(t *testing.T) { t.Cleanup(childenv.SetProcDirForTest(t.TempDir())) }
	paths := map[string]struct {
		env   map[string]string // of the process that starts the server
		setup func(*testing.T)
		kept  bool
	}{
		// The TUI, web server, CLI and a remote's agent-deck add nothing.
		"from a session":                     {env: map[string]string{"AGENTDECK_INSTANCE_ID": "x"}, setup: noService},
		"detached child, session id removed": {env: map[string]string{"AGENTDECK_RESOLVED_SOURCE": "group", IdentityFileEnv: "/x"}, setup: noService},
		"systemd service": {setup: func(t *testing.T) {
			proc := t.TempDir()
			require.NoError(t, os.Mkdir(filepath.Join(proc, "self"), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(proc, "self", "cgroup"), []byte("0::/user.slice/user@1.service/app.slice/agent-deck-conductor-bridge.service\n"), 0o600))
			t.Cleanup(childenv.SetProcDirForTest(proc))
		}},
		"launchd service": {env: map[string]string{"XPC_SERVICE_NAME": "com.agentdeck.transition-notifier"}, setup: noService},
		"pane without agent-deck variables": {setup: func(t *testing.T) {
			noService(t)
			sock := fmt.Sprintf("lp%d", time.Now().UnixNano())
			t.Cleanup(func() { _ = exec.Command("tmux", "-L", sock, "kill-server").Run() })
			out, err := exec.Command("tmux", "-L", sock, "new-session", "-d", "-P", "-F", "#{socket_path},1,0 #{pane_id}", "-s", tmux.SessionPrefix+"x", "sleep 300").CombinedOutput()
			require.NoError(t, err, string(out))
			f := strings.Fields(string(out))
			t.Setenv("TMUX", f[0])
			t.Setenv("TMUX_PANE", f[1])
		}},
		"user shell or login": {env: map[string]string{"SSH_CONNECTION": "1 2 3 4", RemoteServedEnv: "1", "AGENTDECK_PROFILE": "work"}, setup: noService, kept: true},
	}
	for name, p := range paths {
		t.Run(name, func(t *testing.T) {
			rig := newLaunchEnvRigOn(t, "bash", "clean", "gemini", nil)
			p.setup(t)
			for k, v := range p.env {
				t.Setenv(k, v)
			}
			for _, n := range []string{"SLACK_BOT_TOKEN", "DISCORD_STATE_DIR", "TELEGRAM_BOT_TOKEN"} {
				t.Setenv(n, "starter")
			}
			check := func(env map[string]string) {
				t.Helper()
				require.NotContains(t, env, "TELEGRAM_BOT_TOKEN")
				if p.kept {
					require.Equal(t, "starter", env["SLACK_BOT_TOKEN"])
					require.Equal(t, "starter", env["DISCORD_STATE_DIR"])
				} else {
					requireNoForeign(t, env, "SLACK_BOT_TOKEN", "DISCORD_STATE_DIR")
				}
			}
			_, env := rig.launch(t, "start") // starts the server
			check(env)
			// Later launches come from the user's shell; the server tells.
			for k := range p.env {
				require.NoError(t, os.Unsetenv(k))
			}
			for _, k := range []string{"SLACK_BOT_TOKEN", "DISCORD_STATE_DIR", "TELEGRAM_BOT_TOKEN", "TMUX", "TMUX_PANE"} {
				require.NoError(t, os.Unsetenv(k))
			}
			t.Cleanup(childenv.SetProcDirForTest(t.TempDir()))
			for _, path := range []string{"start", "restart-live"} {
				_, env := rig.launch(t, path)
				check(env)
			}
			if exports := UserChannelExports(); p.kept {
				require.Len(t, exports, 2, "doctor names what every session gets")
				require.Contains(t, exports[1], "SLACK_BOT_TOKEN")
				require.NotContains(t, strings.Join(exports, ""), "starter", "a value was printed")
			} else {
				require.Empty(t, exports)
			}
		})
	}
}

// Someone took AGENTDECK_INSTANCE_ID out of the server by hand; one other sign
// that a session was there is enough.
func TestInheritedEnv_SessionIDRemovedFromServer(t *testing.T) {
	for _, sign := range []string{IdentityFileEnv, LaunchTokenEnv, "AGENTDECK_RESOLVED_CONFIG_DIR", "AGENTDECK_RESOLVED_GROUP", "AGENTDECK_RESOLVED_SOURCE", "AGENTDECK_TITLE", "AGENTDECK_TOOL"} {
		t.Run(sign, func(t *testing.T) {
			rig := newLaunchEnvRigOn(t, "bash", "clean", "claude", fromSessionServer("SLACK_BOT_TOKEN", "DISCORD_BOT_TOKEN", "CLAUDE_CONFIG_DIR", sign))
			for _, k := range []string{"AGENTDECK_INSTANCE_ID", IdentityFileEnv} {
				if k != sign {
					require.NoError(t, exec.Command("tmux", "-L", rig.sock, "set-environment", "-gu", k).Run())
				}
			}
			_, env := rig.launch(t, "restart-live")
			requireNoForeign(t, env, "SLACK_BOT_TOKEN", "DISCORD_BOT_TOKEN")
		})
	}
}

// Inside a session: a value the user gives to this one launch reaches it, the
// session's own value does not.
func TestInheritedEnv_SetForThisLaunch(t *testing.T) {
	for name, parent := range map[string]string{"set for this launch": "", "inherited": "SLACK_BOT_TOKEN=mine"} {
		t.Run(name, func(t *testing.T) {
			rig := newLaunchEnvRigOn(t, "bash", "clean", "claude", nil)
			proc := t.TempDir()
			dir := filepath.Join(proc, strconv.Itoa(os.Getppid()))
			require.NoError(t, os.Mkdir(dir, 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "environ"), []byte("AGENTDECK_INSTANCE_ID=conductor\x00"+parent+"\x00"), 0o600))
			t.Cleanup(childenv.SetProcDirForTest(proc))
			t.Setenv("AGENTDECK_INSTANCE_ID", "conductor")
			t.Setenv("SLACK_BOT_TOKEN", "mine")
			t.Setenv("TELEGRAM_BOT_TOKEN", "mine")
			ScrubProcessEnvForChildLaunch(NewInstanceWithTool("kid", rig.home, "claude")) // as `launch` does
			_, env := rig.launch(t, "start")
			if parent == "" {
				require.Equal(t, "mine", env["SLACK_BOT_TOKEN"])
			} else {
				requireNoForeign(t, env, "SLACK_BOT_TOKEN")
			}
			require.NotContains(t, env, "TELEGRAM_BOT_TOKEN", "as strict as before")
			// The value is in the server now. The next session does not get it.
			require.NoError(t, os.Unsetenv("SLACK_BOT_TOKEN"))
			_, env = rig.launch(t, "start")
			requireNoForeign(t, env, "SLACK_BOT_TOKEN")
		})
	}
}

// What the user's shell exported stays, but never wins over what is configured
// for the session.
func TestInheritedEnv_ConfiguredWinsOverUserExport(t *testing.T) {
	server := map[string]string{
		"SLACK_BOT_TOKEN": "shell", "DISCORD_BOT_TOKEN": "shell", "SLACK_APP_TOKEN": "shell", "SLACK_TEAM_ID": "shell",
		"ANTHROPIC_API_KEY": "shell", "CLAUDE_CONFIG_DIR": "/shell/claude", "RESTART_KEY": "shell",
	}
	for _, shell := range []string{"bash", "zsh", "sh", "fish"} {
		for _, setup := range []string{"clean", "initfails"} {
			t.Run(shell+"/"+setup, func(t *testing.T) {
				rig := newLaunchEnvRigOn(t, shell, setup, "claude", server)
				account := filepath.Join(rig.home, "group-account")
				require.NoError(t, os.MkdirAll(account, 0o700))
				appendConfig(t, "SLACK_BOT_TOKEN = \"group\"\nDISCORD_BOT_TOKEN = \"secret:tok\"\n[groups.g.claude]\nconfig_dir = \""+account+"\"\n")
				launchBoth(t, rig, func(t *testing.T, inst *Instance, env map[string]string) {
					require.Equal(t, "group", env["SLACK_BOT_TOKEN"])
					require.Equal(t, "own-secret", env["DISCORD_BOT_TOKEN"])
					require.Equal(t, "own-secret", env["ANTHROPIC_API_KEY"])
					require.Equal(t, account, env["CLAUDE_CONFIG_DIR"])
					require.Equal(t, "shell", env["SLACK_APP_TOKEN"], "the user's export")
					require.Equal(t, "shell", env["SLACK_TEAM_ID"], "the user's export")
					if strings.Contains(t.Name(), "/restart") {
						require.Equal(t, "own-restart", env["RESTART_KEY"])
					}
					require.Empty(t, inst.tmuxSession.InheritNotice)
				})
			})
		}
	}
}

// v1.16.46 stripped these from every Claude session without the bot, whatever
// started the server.
func TestInheritedEnv_TelegramGoesFromUserServerToo(t *testing.T) {
	names := []string{"TELEGRAM_STATE_DIR", "TELEGRAM_BOT_TOKEN", "TELEGRAM_API_HASH"}
	server := map[string]string{}
	for _, n := range names {
		server[n] = foreignMarker + n
	}
	for _, tool := range []string{"claude", "codex"} {
		t.Run(tool, func(t *testing.T) {
			rig := newLaunchEnvRigOn(t, "bash", "clean", tool, server)
			launchBoth(t, rig, func(t *testing.T, _ *Instance, env map[string]string) { requireNoForeign(t, env, names...) })
		})
	}
	// The CLI's own process, where 1.16.46 removed the whole prefix.
	for _, n := range names {
		t.Setenv(n, "x")
	}
	t.Setenv("SLACK_BOT_TOKEN", "user")
	t.Cleanup(childenv.SetProcDirForTest(t.TempDir()))
	ScrubProcessEnvForChildLaunch(&Instance{Tool: "claude"})
	for _, n := range names {
		require.Empty(t, os.Getenv(n), n)
	}
	require.Equal(t, "user", os.Getenv("SLACK_BOT_TOKEN"))
}

// A value the launch itself sets survives, wherever it is set.
func TestInheritedEnv_ConfiguredChannelValuesStay(t *testing.T) {
	rig := newLaunchEnvRigOn(t, "bash", "envfile", "codex", fromSessionServer("TELEGRAM_BOT_TOKEN", "SLACK_BOT_TOKEN"))
	require.NoError(t, os.WriteFile(filepath.Join(rig.home, ".bashrc"), []byte("export SLACK_BOT_TOKEN=rc\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(rig.home, "user.env"), []byte("export TELEGRAM_BOT_TOKEN=file\n"), 0o600))
	launchBoth(t, rig, func(t *testing.T, _ *Instance, env map[string]string) {
		require.Equal(t, "file", env["TELEGRAM_BOT_TOKEN"])
		require.Equal(t, "rc", env["SLACK_BOT_TOKEN"])
	})
}

func conductorRig(t *testing.T, shell, claudeConfig string, meta ConductorMeta, server map[string]string) *launchEnvRig {
	t.Helper()
	rig := newLaunchEnvRigOn(t, shell, "clean", "claude", server)
	rig.prepare = func(i *Instance) {
		i.Title, i.IsConductor = "conductor-bob", true
		i.Channels = []string{"plugin:telegram@claude-plugins-official"}
	}
	meta.Name, meta.Profile = "bob", resolvedProcessProfile()
	require.NoError(t, SaveConductorMeta(&meta))
	appendConfig(t, claudeConfig)
	return rig
}

// A conductor with its own bot folder runs its own bot: the plugin prefers
// the environment over the folder, so an inherited token must not be there.
func TestInheritedEnv_ConductorKeepsItsOwnBot(t *testing.T) {
	server := fromSessionServer("TELEGRAM_BOT_TOKEN", "TELEGRAM_STATE_DIR")
	folder := func(t *testing.T, env string) string {
		dir, err := ConductorNameDir("bob")
		require.NoError(t, err)
		dir = filepath.Join(dir, "telegram")
		require.NoError(t, os.MkdirAll(dir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, ".env"), []byte(env), 0o600))
		return dir
	}
	for _, shell := range []string{"bash", "fish"} {
		t.Run(shell, func(t *testing.T) {
			rig := conductorRig(t, shell, "", ConductorMeta{}, server)
			dir := folder(t, "TELEGRAM_BOT_TOKEN=own\n")
			launchBoth(t, rig, func(t *testing.T, inst *Instance, env map[string]string) {
				require.Equal(t, dir, env["TELEGRAM_STATE_DIR"])
				requireNoForeign(t, env, "TELEGRAM_BOT_TOKEN")
			})
			require.Empty(t, ConductorInheritedChannelWarnings(), "doctor")
		})
	}
	t.Run("token from the user's shell", func(t *testing.T) {
		rig := conductorRig(t, "bash", "", ConductorMeta{}, map[string]string{"TELEGRAM_BOT_TOKEN": "user", "TELEGRAM_STATE_DIR": "/user"})
		dir := folder(t, "TELEGRAM_BOT_TOKEN=own\n")
		_, env := rig.launch(t, "restart-live")
		require.Equal(t, dir, env["TELEGRAM_STATE_DIR"])
		require.NotContains(t, env, "TELEGRAM_BOT_TOKEN")
	})
	t.Run("folder without a token", func(t *testing.T) {
		rig := conductorRig(t, "bash", "", ConductorMeta{}, server)
		folder(t, "OTHER=1\n")
		_, env := rig.launch(t, "restart-live")
		require.Equal(t, foreignMarker+"TELEGRAM_BOT_TOKEN", env["TELEGRAM_BOT_TOKEN"], "the only token it has")
	})
	t.Run("own token in its config", func(t *testing.T) {
		rig := conductorRig(t, "bash", "", ConductorMeta{Env: map[string]string{"TELEGRAM_BOT_TOKEN": "own-config"}}, server)
		folder(t, "TELEGRAM_BOT_TOKEN=own\n")
		_, env := rig.launch(t, "restart-live")
		require.Equal(t, "own-config", env["TELEGRAM_BOT_TOKEN"])
	})
}

// A conductor's configured channel value wins. One it only inherits keeps
// working, and is reported in the pane, the log and by the CLI.
func TestInheritedEnv_ConductorChannelValue(t *testing.T) {
	server := fromSessionServer("DISCORD_STATE_DIR")
	configured := map[string]struct {
		config string
		meta   ConductorMeta
	}{
		"claude env_file": {config: "[conductors.bob.claude]\nenv_file = \"~/bob.env\"\n"},
		"claude env":      {config: "[conductors.bob.claude.env]\nDISCORD_STATE_DIR = \"/own/discord\"\n"},
		"meta env":        {meta: ConductorMeta{Env: map[string]string{"DISCORD_STATE_DIR": "/own/discord"}}},
		"meta env_file":   {meta: ConductorMeta{EnvFile: "~/bob.env"}},
	}
	for name, tc := range configured {
		t.Run(name, func(t *testing.T) {
			rig := conductorRig(t, "bash", tc.config, tc.meta, server)
			require.NoError(t, os.WriteFile(filepath.Join(rig.home, "bob.env"), []byte("export DISCORD_STATE_DIR=/own/discord\n"), 0o600))
			launchBoth(t, rig, func(t *testing.T, inst *Instance, env map[string]string) {
				require.Equal(t, "/own/discord", env["DISCORD_STATE_DIR"])
				require.Empty(t, inst.tmuxSession.InheritNotice)
				require.Empty(t, inst.InheritedChannelWarnings())
			})
		})
	}
	t.Run("only inherited", func(t *testing.T) {
		rig := conductorRig(t, "bash", "", ConductorMeta{}, server)
		launchBoth(t, rig, func(t *testing.T, inst *Instance, env map[string]string) {
			require.Equal(t, foreignMarker+"DISCORD_STATE_DIR", env["DISCORD_STATE_DIR"], "the conductor lost its channel")
			pane, err := inst.tmuxSession.CapturePaneFresh()
			require.NoError(t, err)
			require.Contains(t, strings.ReplaceAll(pane, "\n", ""), "WARNING: DISCORD_STATE_DIR comes only from the tmux server")
			require.Len(t, inst.InheritedChannelWarnings(), 1)
			path, err := GetUserConfigPath()
			require.NoError(t, err)
			require.Contains(t, inst.InheritedChannelWarnings()[0], "under [conductors.bob.claude.env] in "+path)
		})
		require.Len(t, ConductorInheritedChannelWarnings(), 1, "doctor")
		require.NotContains(t, strings.Join(ConductorInheritedChannelWarnings(), ""), foreignMarker, "a value was printed")
	})
}

// A conductor with its own setting for a channel gets nothing of that channel
// from another session, whichever of the channel's variables it sets. Channels
// it has no setting for keep working and are reported.
func TestInheritedEnv_ConductorWithOwnSettingGetsNoForeignValue(t *testing.T) {
	var names []string
	for _, c := range childenv.Channels {
		names = append(append(names, c.Known...), c.Prefix+"SOMETHING")
	}
	for _, c := range childenv.Channels {
		for _, own := range c.Known {
			t.Run(own, func(t *testing.T) {
				rig := conductorRig(t, "bash", "[conductors.bob.claude]\nenv_file = \"~/bob.env\"\n", ConductorMeta{}, fromSessionServer(names...))
				require.NoError(t, os.WriteFile(filepath.Join(rig.home, "bob.env"), []byte("export "+own+"=/own/value\n"), 0o600))
				launchBoth(t, rig, func(t *testing.T, inst *Instance, env map[string]string) {
					require.Equal(t, "/own/value", env[own])
					var unset []string
					for _, name := range append([]string{c.Prefix + "SOMETHING"}, c.Known...) {
						if name != own {
							requireNoForeign(t, env, name)
							unset = append(unset, name)
						}
					}
					warnings := strings.Join(inst.InheritedChannelWarnings(), "\n")
					for _, name := range unset {
						require.Contains(t, warnings, name+" was left in the tmux server", "a missing value is never silent")
					}
					for _, other := range childenv.Channels {
						if other.Name != c.Name && len(other.Known) > 0 {
							require.Equal(t, foreignMarker+other.Known[0], env[other.Known[0]], "no setting of its own")
							require.Contains(t, warnings, other.Known[0]+" comes only from the tmux server")
						}
					}
					require.NotContains(t, warnings, foreignMarker, "a value was printed")
				})
			})
		}
	}
}

// The notice is part of the command tmux gets, which has a size limit.
func TestInheritedEnv_ManyVariablesStillStart(t *testing.T) {
	var names []string
	for k := range 120 {
		names = append(names, fmt.Sprintf("SLACK_WORKSPACE_%03d_TOKEN", k))
	}
	rig := conductorRig(t, "bash", "", ConductorMeta{}, fromSessionServer(names...))
	launchBoth(t, rig, func(t *testing.T, inst *Instance, env map[string]string) {
		require.Equal(t, foreignMarker+names[119], env[names[119]])
		notice := inst.tmuxSession.InheritNotice
		require.LessOrEqual(t, len(notice), maxPaneNotice+200)
		require.Contains(t, notice, names[0])
		require.Regexp(t, `\d+ more variables like this; .agent-deck doctor.`, notice)
		require.Len(t, inst.InheritedChannelWarnings(), len(names), "session show lists all")
	})
	require.Len(t, ConductorInheritedChannelWarnings(), len(names), "doctor lists all")
	// A session without the channel loses all of them, and starts too.
	rig.prepare = nil
	_, env := rig.launch(t, "restart-live")
	requireNoForeign(t, env, names...)
}

// agent-deck's own per-session variables are never another session's.
func TestInheritedEnv_LaunchTokenOfAnotherSession(t *testing.T) {
	server := fromSessionServer(LaunchTokenEnv, "CLAUDE_JOB_DIR")
	for _, tool := range []string{"antigravity", "codex", "gemini", "pi", "crush", "hermes", "kimi"} {
		t.Run(tool, func(t *testing.T) {
			rig := newLaunchEnvRigOn(t, "bash", "clean", tool, server)
			launchBoth(t, rig, func(t *testing.T, inst *Instance, env map[string]string) {
				requireNoForeign(t, env, "CLAUDE_JOB_DIR")
				if tool == "antigravity" {
					// Local Antigravity hooks now receive this launch's own token.
					current, ok := currentLaunchToken(inst.ID)
					require.True(t, ok)
					require.True(t, env[LaunchTokenEnv] == current && current != server[LaunchTokenEnv], "expected only this launch's token")
				} else {
					requireNoForeign(t, env, LaunchTokenEnv)
				}
				require.Equal(t, inst.ID, env["AGENTDECK_INSTANCE_ID"])
			})
		})
	}
	requireDropped(t, server, LaunchTokenEnv, "CLAUDE_JOB_DIR")
}

// A tool agent-deck has no command builder for starts without a session id, as
// on a clean server; the tmux session's own id survives a respawn (Cursor).
func TestInheritedEnv_SessionIDIsNeverForeign(t *testing.T) {
	launchEnvTools["mytool"], launchEnvTools["cursor"] = "mytool", "cursor-agent"
	for _, tool := range []string{"mytool", "cursor"} {
		t.Run(tool, func(t *testing.T) {
			rig := newLaunchEnvRigOn(t, "bash", "clean", tool, fromSessionServer())
			launchBoth(t, rig, func(t *testing.T, inst *Instance, env map[string]string) {
				require.NotContains(t, env["AGENTDECK_INSTANCE_ID"], foreignMarker)
				if tool == "cursor" {
					require.Equal(t, inst.ID, env["AGENTDECK_INSTANCE_ID"])
				}
			})
		})
	}
	// Set on the tmux session itself, so not inherited.
	rig := newLaunchEnvRigOn(t, "bash", "clean", "codex", fromSessionServer(LaunchTokenEnv))
	inst, _ := rig.launch(t, "start")
	inst.dropInheritedEnv()
	require.Contains(t, inst.tmuxSession.DropInherited, LaunchTokenEnv)
	require.NotContains(t, inst.tmuxSession.DropInherited, "AGENTDECK_INSTANCE_ID")
}

// An account variable another session left in the server does not decide the
// account; one the user set does.
func TestInheritedEnv_AccountVariables(t *testing.T) {
	names := []string{"CLAUDE_CONFIG_DIR", "CLAUDE_SECURESTORAGE_CONFIG_DIR", "AGENTDECK_ACCOUNT"}
	for _, shell := range []string{"bash", "fish"} {
		t.Run("left by a session/"+shell, func(t *testing.T) {
			rig := newLaunchEnvRigOn(t, shell, "clean", "claude", fromSessionServer(names...))
			launchBoth(t, rig, func(t *testing.T, _ *Instance, env map[string]string) { requireNoForeign(t, env, names...) })
		})
	}
	t.Run("server started from the user's shell", func(t *testing.T) {
		rig := newLaunchEnvRigOn(t, "bash", "clean", "claude", map[string]string{"CLAUDE_CONFIG_DIR": "/user/claude"})
		launchBoth(t, rig, func(t *testing.T, _ *Instance, env map[string]string) {
			require.Equal(t, "/user/claude", env["CLAUDE_CONFIG_DIR"])
		})
	})
	set := map[string]func(*testing.T, *launchEnvRig, string){
		"shell that runs agent-deck": func(t *testing.T, _ *launchEnvRig, dir string) { t.Setenv("CLAUDE_CONFIG_DIR", dir) },
		"shell startup file": func(t *testing.T, r *launchEnvRig, dir string) {
			require.NoError(t, os.WriteFile(filepath.Join(r.home, ".bashrc"), []byte("export CLAUDE_CONFIG_DIR="+dir+"\n"), 0o600))
		},
		"group env": func(t *testing.T, _ *launchEnvRig, dir string) {
			appendConfig(t, "CLAUDE_CONFIG_DIR = \""+dir+"\"\n")
		},
		"session config": func(t *testing.T, _ *launchEnvRig, dir string) {
			appendConfig(t, "[groups.g.claude]\nconfig_dir = \""+dir+"\"\n")
		},
	}
	for name, apply := range set {
		t.Run("set for this launch/"+name, func(t *testing.T) {
			rig := newLaunchEnvRigOn(t, "bash", "clean", "claude", fromSessionServer(names...))
			dir := filepath.Join(rig.home, "mine")
			require.NoError(t, os.MkdirAll(dir, 0o700))
			apply(t, rig, dir)
			launchBoth(t, rig, func(t *testing.T, _ *Instance, env map[string]string) {
				require.Equal(t, dir, env["CLAUDE_CONFIG_DIR"])
			})
		})
	}
}

// A server that does not answer: what must not reach the agent is removed by
// name, and an owner's channel is not.
func TestInheritedEnv_ServerDoesNotAnswer(t *testing.T) {
	worker := (&Instance{Tool: "codex"}).dropWithoutServerEnv()
	for _, n := range []string{"TELEGRAM_BOT_TOKEN", "DISCORD_STATE_DIR", "SLACK_BOT_TOKEN", LaunchTokenEnv, IdentityFileEnv} {
		require.Contains(t, worker, n)
	}
	owner := (&Instance{Tool: "claude", Channels: []string{"plugin:telegram@x"}}).dropWithoutServerEnv()
	require.NotContains(t, owner, "TELEGRAM_BOT_TOKEN")
	require.Contains(t, owner, "DISCORD_BOT_TOKEN")
}
