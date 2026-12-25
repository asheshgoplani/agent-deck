package childenv

import (
	"encoding/binary"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// channelWords are the chat services the source may read a variable for. Add
// a new channel here and in Channels.
var channelWords = `TELEGRAM|DISCORD|SLACK|MATTERMOST|IMESSAGE|FAKECHAT|WHATSAPP|SIGNAL|MATRIX|MSTEAMS|TEAMS|ZULIP|ROCKETCHAT|LINE|WECHAT|FEISHU|LARK|DINGTALK|IRC|XMPP|TWILIO`

var (
	// A quoted variable name, or a shell or Python use of one. Go and Python
	// constants of the same shape are not quoted.
	quotedVar = regexp.MustCompile("[\"'`$]\\{?((?:" + channelWords + ")_[A-Z][A-Z0-9_]*)")
	// A credential or state dir of any service at all, so that a new channel's
	// variable has to be sorted into Channels or notChannelVars.
	channelShaped = regexp.MustCompile("[\"'`$]\\{?([A-Z][A-Z0-9]*(?:_[A-Z0-9]+)*_(?:STATE_DIR|TOKEN|KEY|SECRET|PASSWORD|WEBHOOK|WEBHOOK_URL))\\b")
	// Any prefix a plugin id can carry in the source.
	pluginID = regexp.MustCompile(`plugin:([a-z]+)@claude-plugins-official`)
)

// notChannelVars look like a channel variable and are none, with the reason.
var notChannelVars = map[string]string{
	"XDG_STATE_DIR":             "base directory",
	"CLAUDE_VOICE_STATE_DIR":    "the voice daemon's own folder",
	"AGENTDECK_ASSISTANT_TOKEN": "agent-deck's own",
	"AGENTDECK_LAUNCH_TOKEN":    "agent-deck's own, one per launch (sessionOwnedEnv)",
	"AGENTDECK_POSTHOG_KEY":     "agent-deck's own, for builds",
	"API_KEY":                   "an example in help text",
	"ANTHROPIC_API_KEY":         "model provider",
	"ANTHROPIC_AUTH_TOKEN":      "model provider",
	"CLAUDE_CODE_OAUTH_TOKEN":   "model provider",
	"DEEPSEEK_API_KEY":          "model provider",
	"GEMINI_API_KEY":            "model provider",
	"GOOGLE_API_KEY":            "model provider",
	"OPENAI_API_KEY":            "model provider",
	"GH_TOKEN":                  "GitHub CLI",
	"GITHUB_TOKEN":              "GitHub CLI",
	"GITHUB_WEBHOOK_SECRET":     "read once by `watcher create`",
	"WEBHOOK_SECRET":            "read once by `watcher create`",
	"NTFY_TOKEN":                "read once by `watcher create`",
	"OPENCLAW_PASSWORD":         "read by `agent-deck openclaw`",
	"TG_TOKEN":                  "a prompt's local variable in conductor/setup.sh",
}

// Every channel variable the product's source names must be in Channels, or a
// session that does not own the channel inherits it.
func TestChannels_CoverEveryVariableTheSourceReads(t *testing.T) {
	root := filepath.Join("..", "..")
	seen := map[string]string{}
	plugins := map[string]string{}
	for _, dir := range []string{"internal", "cmd", "conductor", "scripts"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "node_modules" || d.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			switch filepath.Ext(path) {
			case ".go", ".py", ".sh", ".md", ".service", ".template":
			default:
				return nil
			}
			if strings.HasSuffix(path, "_test.go") || strings.HasPrefix(d.Name(), "test_") {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, re := range []*regexp.Regexp{quotedVar, channelShaped} {
				for _, m := range re.FindAllStringSubmatch(string(data), -1) {
					seen[m[1]] = path
				}
			}
			for _, m := range pluginID.FindAllStringSubmatch(string(data), -1) {
				plugins[m[1]] = path
			}
			return nil
		})
		require.NoError(t, err)
	}
	require.Contains(t, seen, "TELEGRAM_STATE_DIR", "the scan finds nothing")
	require.Contains(t, seen, "DISCORD_STATE_DIR", "the scan finds nothing")
	for name, path := range seen {
		if notChannelVars[name] != "" {
			continue
		}
		c, ok := ChannelOf(name)
		assert.True(t, ok, "%s (%s) is not covered by Channels: add its channel, or name it in notChannelVars with the reason", name, path)
		if ok && (strings.HasSuffix(name, "_STATE_DIR") || strings.HasSuffix(name, "_BOT_TOKEN") || strings.HasSuffix(name, "_APP_TOKEN")) {
			assert.Contains(t, c.Known, name, "%s (%s) must be in Known of channel %s", name, path, c.Name)
		}
	}
	for _, name := range []string{"VIBER_AUTH_TOKEN", "GOOGLECHAT_WEBHOOK", "WHATSAPP_API_KEY", "LINE_CHANNEL_SECRET", "MATRIX_STATE_DIR"} {
		assert.Regexp(t, channelShaped, `"`+name+`"`, "the scan would miss a new channel")
	}
	for name := range notChannelVars {
		_, ok := ChannelOf(name)
		assert.False(t, ok, "%s belongs to a channel", name)
	}
	for name, path := range plugins {
		_, ok := ChannelOf(strings.ToUpper(name) + "_X")
		assert.True(t, ok, "channel plugin %s (%s) has no entry in Channels", name, path)
	}
}

func TestFilterEnv_OtherChannels(t *testing.T) {
	user := []string{"SLACK_BOT_TOKEN=u", "PATH=/bin"}
	assert.Equal(t, user, FilterEnv(user, ""), "the user's own token for an MCP server stays")
	assert.Equal(t, []string{"AGENTDECK_INSTANCE_ID=x", "PATH=/bin"},
		FilterEnv([]string{"AGENTDECK_INSTANCE_ID=x", "SLACK_BOT_TOKEN=u", "DISCORD_STATE_DIR=d", "PATH=/bin"}, ""))
}

func TestLeftover_OneSignIsEnough(t *testing.T) {
	assert.False(t, Leftover(map[string]string{"SLACK_BOT_TOKEN": "u", "AGENTDECK_PROFILE": "work", "AGENTDECK_ACCOUNT": "a", "CLAUDE_CONFIG_DIR": "/home/u/.claude-work", "XPC_SERVICE_NAME": "application.com.apple.Terminal"}), "a user's shell")
	for _, name := range sessionSigns {
		assert.True(t, Leftover(map[string]string{name: "x"}), name)
		assert.False(t, Leftover(map[string]string{name: ""}), name)
	}
	assert.True(t, Leftover(map[string]string{"CLAUDE_CONFIG_DIR": "/home/u/.local/share/agent-deck/worker-scratch/ab"}))
	assert.True(t, Leftover(map[string]string{"XPC_SERVICE_NAME": "com.agentdeck.conductor-bridge"}))
}

func TestInService(t *testing.T) {
	t.Setenv("XPC_SERVICE_NAME", "")
	proc := t.TempDir()
	t.Cleanup(SetProcDirForTest(proc))
	assert.False(t, InService(), "no /proc")
	require.NoError(t, os.Mkdir(filepath.Join(proc, "self"), 0o755))
	const base = "0::/user.slice/user-1000.slice/user@1000.service/app.slice/"
	for unit, want := range map[string]bool{
		"agent-deck-conductor-bridge.service":        true,
		"agent-deck-transition-notifier.service":     true,
		"agent-deck-conductor-heartbeat-bob.service": true,
		"agent-deck-orders.service":                  true,
		"agent-deck-autoupdate.service":              true,
		"agent-deck-gh-watcher.service":              true,
		"agentdeck-tmux-x.scope":                     false,
		"tmux-spawn-1.scope":                         false,
		"my-own.service":                             false,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(proc, "self", "cgroup"), []byte(base+unit+"\n"), 0o600))
		assert.Equal(t, want, InService(), unit)
	}
	t.Setenv("XPC_SERVICE_NAME", "com.agentdeck.transition-notifier")
	assert.True(t, InService())
}

// The real processes: a shell that belongs to a session runs this binary.
func TestSetForThisRun(t *testing.T) {
	if os.Getenv("SET_FOR_THIS_RUN_CHILD") != "" {
		fmt.Printf("set=%v\n", SetForThisRun("SLACK_BOT_TOKEN"))
		return
	}
	if _, err := os.Stat("/proc/self/environ"); err != nil {
		t.Skip("no /proc")
	}
	run := func(script string, env ...string) string {
		cmd := exec.Command("/bin/sh", "-c", script+"; :", os.Args[0])
		cmd.Env = append([]string{"SET_FOR_THIS_RUN_CHILD=1", "HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}, env...)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		return string(out)
	}
	const self = `"$0" -test.run '^TestSetForThisRun$' -test.v`
	const sign = "AGENTDECK_RESOLVED_SOURCE=group"
	assert.Contains(t, run("SLACK_BOT_TOKEN=mine "+self, sign), "set=true")
	assert.Contains(t, run("SLACK_BOT_TOKEN=mine "+self, sign, "SLACK_BOT_TOKEN=session"), "set=true")
	assert.Contains(t, run("export SLACK_BOT_TOKEN=mine; "+self, sign), "set=true")
	assert.Contains(t, run(self, sign, "SLACK_BOT_TOKEN=session"), "set=false", "the session's own")
	assert.Contains(t, run("SLACK_BOT_TOKEN=mine "+self), "set=false", "the parent is not in a session")
}

// macOS has no /proc; the same rule reads the parent from kern.procargs2.
func TestSetForThisRun_MacOSProcessData(t *testing.T) {
	buf := func(argv, env []string) []byte {
		b := binary.LittleEndian.AppendUint32(nil, uint32(len(argv)))
		b = append(b, "/opt/homebrew/bin/bash\x00\x00\x00\x00"...)
		for _, s := range append(argv, env...) {
			b = append(b, s+"\x00"...)
		}
		return append(b, "\x00executable_path=/opt/homebrew/bin/bash\x00"...)
	}
	given := func(parentEnv ...string) bool {
		env, ok := EnvironFromProcargs2(buf([]string{"bash", "", "SLACK_BOT_TOKEN=an argument"}, parentEnv))
		require.True(t, ok)
		return givenBeyond(env, "SLACK_BOT_TOKEN", "mine")
	}
	const sign = "AGENTDECK_INSTANCE_ID=x"
	assert.True(t, given(sign, "PATH=/bin"), "typed for this launch")
	assert.True(t, given(sign, "SLACK_BOT_TOKEN=session"), "typed over the session's value")
	assert.False(t, given(sign, "SLACK_BOT_TOKEN=mine"), "the session's own")
	assert.False(t, given("PATH=/bin"), "the parent is not in a session")
	assert.False(t, given(), "macOS hides the environment")
	for _, bad := range [][]byte{nil, {1, 0, 0}, {9, 0, 0, 0, 'x'}, {9, 0, 0, 0, 'x', 0, 'y', 0}} {
		_, ok := EnvironFromProcargs2(bad)
		assert.False(t, ok)
	}
}
