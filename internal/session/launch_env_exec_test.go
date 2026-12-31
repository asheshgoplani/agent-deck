package session

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The tmux server outlives the process that started it, so its environment can
// hold another session's values. These tests start a real private tmux server
// with such values, launch a stand-in agent through every path, and read the
// environment the agent got. All values are markers.

const foreignMarker = "FOREIGN-"

// launchEnvForeign is what the tmux server carries.
var launchEnvForeign = []string{
	"TELEGRAM_STATE_DIR", "TELEGRAM_BOT_TOKEN", "CLAUDE_JOB_DIR",
	"AGENTDECK_INSTANCE_ID", IdentityFileEnv, LaunchTokenEnv,
	"PLAIN_KEY", "ANTHROPIC_API_KEY", "SEC_MISSING", "RESTART_KEY",
}

// launchEnvTools maps a tool to the command its sessions run.
var launchEnvTools = map[string]string{"claude": "claude", "antigravity": "agy", "crush": "crush"}

// launchEnvPlain needs correct quoting in every shell.
const launchEnvPlain = `own's \ "$HOME" \\ value`

const launchEnvAgent = `#!/bin/sh
[ -n "$TMUX_PANE" ] || exit 0
env > "$PWD/rec.tmp" && mv "$PWD/rec.tmp" "$PWD/rec"
exec sleep 300
`

// launchEnvSetups are [shell] settings: a prelude that runs through, and user
// steps that fail before agent-deck's own steps.
var launchEnvSetups = map[string]string{
	"clean":       "",
	"envfile":     "env_files = [\"~/user.env\"]\n",
	"missingfile": "env_files = [\"/nonexistent/agent-deck.env\"]\nignore_missing_env_files = false\n",
	"initfails":   "init_script = \"false\"\n",
}

type launchEnvRig struct {
	tool, sock, home string
	prepare          func(*Instance) // applied to a new instance before its launch
	started          func(*Instance) // called between a first start and the next launch
}

// newLaunchEnvRig prepares a private tmux server with foreign values and a
// config with launch_shell on. It skips when shell is not installed.
func newLaunchEnvRig(t *testing.T, shell, setup, tool string) *launchEnvRig {
	t.Helper()
	server := map[string]string{}
	for _, k := range launchEnvForeign {
		server[k] = foreignMarker + k
	}
	return newLaunchEnvRigOn(t, shell, setup, tool, server)
}

// newLaunchEnvRigOn is newLaunchEnvRig for a tmux server with these values.
// With nil there is no server yet: the first launch starts it.
func newLaunchEnvRigOn(t *testing.T, shell, setup, tool string, server map[string]string) *launchEnvRig {
	t.Helper()
	shellPath, err := exec.LookPath(shell)
	if err != nil {
		t.Skipf("%s is not installed", shell)
	}
	bin := remoteTestEnv(t)
	prev := startMessageSender
	startMessageSender = func(*Instance, string) error { return nil }
	t.Cleanup(func() { startMessageSender = prev })
	t.Cleanup(codexDetections.Wait)
	r := &launchEnvRig{tool: tool, home: os.Getenv("HOME"), sock: fmt.Sprintf("le%d", time.Now().UnixNano())}
	for _, k := range launchEnvForeign {
		t.Setenv(k, "")
		require.NoError(t, os.Unsetenv(k))
	}
	// A symlink, so that the shell's own name decides (sh may be bash).
	link := filepath.Join(t.TempDir(), shell)
	require.NoError(t, os.Symlink(shellPath, link))
	t.Setenv("SHELL", link)
	t.Setenv("TERM", "xterm")
	require.NoError(t, os.WriteFile(filepath.Join(r.home, ".zshrc"), nil, 0o600)) // no first-run dialog
	require.NoError(t, os.WriteFile(filepath.Join(r.home, "user.env"), []byte("export PLAIN_KEY=user-file\nexport USER_FILE=yes\n"), 0o600))
	// Keep fish from building man page completions on its first start.
	require.NoError(t, os.MkdirAll(filepath.Join(r.home, ".local/share/fish/generated_completions"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(os.Getenv("XDG_DATA_HOME"), "fish/generated_completions"), 0o755))
	for _, name := range launchEnvTools {
		require.NoError(t, os.WriteFile(filepath.Join(bin, name), []byte(launchEnvAgent), 0o755))
	}

	// recovery_turn: the fake agent has no prompt to wait for.
	cfg := fmt.Sprintf("[conductor]\nrecovery_turn = false\n[tmux]\nsocket_name = %q\n[secrets]\nbackend = \"file\"\n[shell]\nlaunch_shell = true\n%s", r.sock, launchEnvSetups[setup]) +
		fmt.Sprintf("[groups.g.claude.env]\nPLAIN_KEY = %q\nANTHROPIC_API_KEY = \"secret:tok\"\nSEC_MISSING = \"secret:nope\"\n", launchEnvPlain)
	path, err := GetUserConfigPath()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(cfg), 0o600))
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	store, err := OpenConfiguredSecretStore(resolvedProcessProfile())
	require.NoError(t, err)
	require.NoError(t, store.Set("tok", []byte("own-secret")))

	t.Cleanup(func() { _ = exec.Command("tmux", "-L", r.sock, "kill-server").Run() })
	if server == nil {
		return r
	}
	hold := exec.Command("tmux", "-L", r.sock, "new-session", "-d", "-s", "hold", "sleep 900")
	hold.Env = os.Environ()
	for k, v := range server {
		hold.Env = append(hold.Env, k+"="+v)
	}
	out, err := hold.CombinedOutput()
	require.NoError(t, err, string(out))
	return r
}

// launch runs one launch path and returns the instance and the environment its
// agent recorded.
func (r *launchEnvRig) launch(t *testing.T, path string) (*Instance, map[string]string) {
	t.Helper()
	dir, err := os.MkdirTemp(r.home, "p")
	require.NoError(t, err)
	inst := NewInstanceWithTool("kid", dir, r.tool)
	inst.Command = launchEnvTools[r.tool]
	inst.GroupPath = "g"
	if r.prepare != nil {
		r.prepare(inst)
	}
	t.Cleanup(func() { _ = inst.Kill() })
	switch path {
	case "start":
		require.NoError(t, inst.Start())
		return inst, readLaunchEnvRecord(t, dir)
	case "message":
		require.NoError(t, inst.StartWithMessage("hello"))
		return inst, readLaunchEnvRecord(t, dir)
	case "fork":
		const parentID = "0199aaaa-bbbb-7ccc-8ddd-000000000001"
		inst.ClaudeSessionID, inst.ClaudeDetectedAt = parentID, time.Now()
		inst.markClaudeSessionIDVerified()
		fork, _, err := inst.CreateForkedInstanceForTool("kidfork", "g", nil)
		require.NoError(t, err)
		t.Cleanup(func() { _ = fork.Kill() })
		require.NoError(t, fork.Start())
		return fork, readLaunchEnvRecord(t, dir)
	}
	require.NoError(t, inst.Start())
	readLaunchEnvRecord(t, dir)
	require.NoError(t, os.Remove(filepath.Join(dir, "rec")))
	codexDetections.Wait() // it reads the tmux binding a restart replaces
	if r.started != nil {
		r.started(inst)
	}
	switch path {
	case "resume": // a transcript, so that the restart is `claude --resume`
		d := filepath.Join(GetClaudeConfigDirForInstance(inst), "projects", ConvertToClaudeDirName(dir))
		require.NoError(t, os.MkdirAll(d, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(d, inst.ClaudeSessionID+".jsonl"),
			[]byte(`{"type":"user","sessionId":"`+inst.ClaudeSessionID+`","message":{"role":"user","content":"hi"}}`+"\n"), 0o600))
	case "restart-dead":
		require.NoError(t, inst.tmuxSession.Kill())
		// Kill removes the tmux session before its processes finish exiting.
		// Establish a dead generation before asking for a single restart.
		require.Eventually(t, func() bool {
			status := inst.OwnershipStatus()
			return !status.PaneAttached && status.Admissible()
		}, 3*time.Second, 20*time.Millisecond, "previous launch still owns processes after tmux exit")
	case "start-again":
		require.NoError(t, inst.Kill())
		require.NoError(t, inst.Start())
		return inst, readLaunchEnvRecord(t, dir)
	}
	require.NoError(t, inst.RestartWithEnv(map[string]string{"RESTART_KEY": "own-restart"}))
	return inst, readLaunchEnvRecord(t, dir)
}

func readLaunchEnvRecord(t *testing.T, dir string) map[string]string {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		data, err := os.ReadFile(filepath.Join(dir, "rec"))
		if err == nil {
			env := map[string]string{}
			for _, line := range strings.Split(string(data), "\n") {
				if k, v, ok := strings.Cut(line, "="); ok {
					env[k] = v
				}
			}
			return env
		}
		if !errors.Is(err, os.ErrNotExist) || time.Now().After(deadline) {
			t.Fatalf("the agent did not start: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestLaunchEnv_AgentGetsOnlyItsOwnValues(t *testing.T) {
	paths := map[string][]string{
		"claude":      {"start", "message", "restart-live", "restart-dead", "resume", "fork"},
		"antigravity": {"start", "message", "restart-live", "restart-dead"}, // a fork is a first start of the same builder, then /fork
	}
	for _, shell := range []string{"bash", "zsh", "sh", "fish"} {
		for _, setup := range []string{"clean", "envfile", "missingfile", "initfails"} {
			for _, tool := range []string{"claude", "antigravity"} {
				t.Run(shell+"/"+setup+"/"+tool, func(t *testing.T) {
					rig := newLaunchEnvRig(t, shell, setup, tool)
					for _, path := range paths[tool] {
						t.Run(path, func(t *testing.T) {
							inst, env := rig.launch(t, path)
							assertOwnLaunchEnv(t, inst, env, strings.HasPrefix(path, "restart") || path == "resume")
							if setup == "envfile" {
								require.Equal(t, "yes", env["USER_FILE"], "the user's env file was not applied")
							}
							require.Empty(t, secretLaunchEnvFiles(inst.ID), "a launch file with a secret was left on disk")
						})
					}
				})
			}
		}
	}
}

// The sessions that may have the Telegram variables still get them.
func TestLaunchEnv_BotOwnersKeepTelegram(t *testing.T) {
	owners := map[string]func(*Instance){
		"channel owner":  func(i *Instance) { i.Channels = []string{"plugin:telegram@claude-plugins-official"} },
		"inherit opt-in": func(i *Instance) { i.InheritTelegramEnv = true },
		"conductor":      func(i *Instance) { i.Title, i.IsConductor = "conductor-bob", true },
		"not an owner":   nil,
	}
	for _, shell := range []string{"bash", "fish"} {
		t.Run(shell, func(t *testing.T) {
			rig := newLaunchEnvRig(t, shell, "clean", "claude")
			for name, prepare := range owners {
				t.Run(name, func(t *testing.T) {
					rig.prepare = prepare
					for _, path := range []string{"start", "restart-live"} {
						_, env := rig.launch(t, path)
						for _, k := range telegramEnvVarsToStrip {
							_, has := env[k]
							require.Equal(t, prepare != nil, has, "%s after %s", k, path)
						}
						require.NotContains(t, env, "CLAUDE_JOB_DIR")
					}
				})
			}
		})
	}
}

// A conductor's own env beats the server's even when its env_file is missing.
func TestLaunchEnv_ConductorEnvSurvivesMissingEnvFile(t *testing.T) {
	for _, shell := range []string{"bash", "fish"} {
		t.Run(shell, func(t *testing.T) {
			rig := newLaunchEnvRig(t, shell, "missingfile", "claude")
			rig.prepare = func(i *Instance) { i.Title, i.IsConductor = "conductor-bob", true }
			require.NoError(t, SaveConductorMeta(&ConductorMeta{
				Name: "bob", Profile: resolvedProcessProfile(), EnvFile: "/nonexistent/bob.env",
				Env: map[string]string{"PLAIN_KEY": "conductor", "ANTHROPIC_API_KEY": "secret:tok"},
			}))
			_, env := rig.launch(t, "start")
			require.Equal(t, "conductor", env["PLAIN_KEY"])
			require.Equal(t, "own-secret", env["ANTHROPIC_API_KEY"])
		})
	}
}

// Start used to run crush without any env prelude, unlike StartWithMessage and
// restart, so its first start kept the server's session id. It also started
// when a setup step fails, and must still do so.
func TestLaunchEnv_CrushFirstStartHasOwnIdentity(t *testing.T) {
	for _, shell := range []string{"bash", "zsh", "sh", "fish"} {
		for _, setup := range []string{"clean", "missingfile", "initfails"} {
			t.Run(shell+"/"+setup, func(t *testing.T) {
				rig := newLaunchEnvRig(t, shell, setup, "crush")
				for _, path := range []string{"start", "message", "restart-live", "restart-dead", "start-again"} {
					t.Run(path, func(t *testing.T) {
						inst, env := rig.launch(t, path)
						assertOwnLaunchEnv(t, inst, env, strings.HasPrefix(path, "restart"))
					})
				}
			})
		}
	}
}

// launchEnvCaptureAgent reports a session id when asked for one, and records
// its arguments with its environment.
const launchEnvCaptureAgent = `#!/bin/sh
[ -n "$TMUX_PANE" ] || exit 0
if [ "$1" = --json ]; then echo x >> "$PWD/captures"; echo '{"id":"conv-1"}'; exit 0; fi
{ env; echo "ARGS=$*"; } > "$PWD/rec.tmp" && mv "$PWD/rec.tmp" "$PWD/rec"
exec sleep 300
`

// A custom tool whose session id is captured starts even when a setup step
// failed, with its own values and not the server's. Once the id is known every
// later launch resumes it, and must start in the same cases.
func TestLaunchEnv_CustomToolWithCapture(t *testing.T) {
	launchEnvTools["mycap"] = "mycap"
	t.Cleanup(func() { delete(launchEnvTools, "mycap") })
	for _, shell := range []string{"bash", "zsh", "sh"} {
		for _, setup := range []string{"clean", "missingfile", "initfails"} {
			t.Run(shell+"/"+setup, func(t *testing.T) {
				rig := newLaunchEnvRig(t, shell, setup, "mycap")
				bin, _, _ := strings.Cut(os.Getenv("PATH"), string(os.PathListSeparator))
				require.NoError(t, os.WriteFile(filepath.Join(bin, "mycap"), []byte(launchEnvCaptureAgent), 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(bin, "jq"), []byte("#!/bin/sh\nsed 's/.*:\"//; s/\".*//'\n"), 0o755))
				path, err := GetUserConfigPath()
				require.NoError(t, err)
				data, err := os.ReadFile(path)
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(path, append(data, `[tools.mycap]
command = "mycap"
resume_flag = "--resume"
output_format_flag = "--json"
session_id_json_path = ".id"
env = { PLAIN_KEY = "own", ANTHROPIC_API_KEY = "secret:tok" }
`...), 0o600))
				ClearUserConfigCache()
				for _, path := range []string{"start", "message", "restart-live", "restart-dead", "start-again"} {
					t.Run(path, func(t *testing.T) {
						// The next CLI command finds the captured id in storage.
						rig.started = func(i *Instance) {
							i.tmuxSession.InvalidateEnvCache()
							i.SyncSessionIDsFromTmux()
							require.Equal(t, "conv-1", i.GenericSessionID)
						}
						inst, env := rig.launch(t, path)
						captures, err := os.ReadFile(filepath.Join(inst.ProjectPath, "captures"))
						require.NoError(t, err)
						require.Equal(t, "x\n", string(captures), "a later launch did not resume the captured id")
						assertOwnLaunchEnv(t, inst, env, strings.HasPrefix(path, "restart"))
						require.Equal(t, "own", env["PLAIN_KEY"])
						require.Equal(t, "own-secret", env["ANTHROPIC_API_KEY"])
						require.Equal(t, "--resume conv-1", env["ARGS"])
						require.Empty(t, secretLaunchEnvFiles(inst.ID), "a launch file with a secret was left on disk")
					})
				}
			})
		}
	}
}

func assertOwnLaunchEnv(t *testing.T, inst *Instance, env map[string]string, restarted bool) {
	t.Helper()
	want := map[string]string{"AGENTDECK_INSTANCE_ID": inst.ID}
	unset := []string{"CLAUDE_JOB_DIR"}
	if inst.Tool == "claude" {
		want["PLAIN_KEY"] = launchEnvPlain
		want["ANTHROPIC_API_KEY"] = "own-secret"
		unset = append(unset, "TELEGRAM_STATE_DIR", "TELEGRAM_BOT_TOKEN", "SEC_MISSING")
		if got := env[LaunchTokenEnv]; got == "" || strings.HasPrefix(got, foreignMarker) {
			t.Errorf("%s = %q, want this launch's token", LaunchTokenEnv, got)
		}
	}
	if restarted {
		want["RESTART_KEY"] = "own-restart"
	}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("%s = %q, want %q", k, env[k], v)
		}
	}
	for _, k := range unset {
		if v, ok := env[k]; ok {
			t.Errorf("%s = %q reached the agent, want it removed", k, v)
		}
	}
	if got := env[IdentityFileEnv]; !strings.Contains(got, inst.ID) {
		t.Errorf("%s = %q, want this session's own file", IdentityFileEnv, got)
	}
}
