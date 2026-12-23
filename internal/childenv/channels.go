package childenv

import (
	"os"
	"path/filepath"
	"strings"
)

// Channel is one chat channel a session can own: the variables its plugin or
// the conductor bridge reads.
type Channel struct {
	// Name is the plugin name in a channel id ("plugin:<Name>@...").
	Name string
	// Prefix is what every variable of the channel starts with.
	Prefix string
	// Known are the variables that carry the channel itself: its bot's state
	// dir first when it has one, then its tokens.
	Known []string
}

// Channels is the one list of channel variables. Every layer that keeps them
// from a session that does not own the channel reads it: the env prelude, the
// exec of the agent, the pane's process, FilterEnv and agent-deck's own
// process. A channel variable read anywhere in the source must belong to an
// entry (TestChannels_CoverEveryVariableTheSourceReads).
var Channels = []Channel{
	{Name: "telegram", Prefix: "TELEGRAM_", Known: []string{"TELEGRAM_STATE_DIR", "TELEGRAM_BOT_TOKEN"}},
	{Name: "discord", Prefix: "DISCORD_", Known: []string{"DISCORD_STATE_DIR", "DISCORD_BOT_TOKEN"}},
	{Name: "slack", Prefix: "SLACK_", Known: []string{"SLACK_BOT_TOKEN", "SLACK_APP_TOKEN"}},
	{Name: "mattermost", Prefix: "MATTERMOST_", Known: []string{"MATTERMOST_BOT_TOKEN"}},
	{Name: "imessage", Prefix: "IMESSAGE_", Known: []string{"IMESSAGE_STATE_DIR"}},
	{Name: "fakechat", Prefix: "FAKECHAT_"},
}

// ChannelOf returns the channel the variable name belongs to.
func ChannelOf(name string) (Channel, bool) {
	for _, c := range Channels {
		if strings.HasPrefix(name, c.Prefix) {
			return c, true
		}
	}
	return Channel{}, false
}

// OriginVar marks the environment of a tmux server that agent-deck starts
// from one of its sessions or services when nothing else in that environment
// says so (tmux.spawnEnv).
const OriginVar = "AGENTDECK_STARTED_FROM"

// sessionSigns are exported by agent-deck to the agents it starts and by
// nothing else. One is enough: a cleaned-up environment often keeps others.
// AGENTDECK_PROFILE and AGENTDECK_ACCOUNT are not here, users set those.
var sessionSigns = []string{
	"AGENTDECK_INSTANCE_ID", "AGENTDECK_IDENTITY_FILE", "AGENTDECK_LAUNCH_TOKEN",
	"AGENTDECK_RESOLVED_CONFIG_DIR", "AGENTDECK_RESOLVED_GROUP", "AGENTDECK_RESOLVED_SOURCE",
	"AGENTDECK_TITLE", "AGENTDECK_TOOL", "AGENTDECK_HOOK_GENERATION", "AGENTDECK_TOOL_SESSION_ID",
	OriginVar,
}

// Leftover reports whether env was handed down by an agent-deck session or
// service, as opposed to the user's own shell or login.
func Leftover(env map[string]string) bool {
	for _, name := range sessionSigns {
		if env[name] != "" {
			return true
		}
	}
	// A config dir agent-deck made for one worker; launchd's name for the job.
	return strings.Contains(env["CLAUDE_CONFIG_DIR"], "agent-deck/worker-scratch/") || agentDeckLaunchdJob(env["XPC_SERVICE_NAME"])
}

func agentDeckLaunchdJob(label string) bool {
	return strings.HasPrefix(label, "com.agentdeck.") || strings.HasPrefix(label, "com.agent-deck.")
}

var procDir = "/proc"

// SetProcDirForTest replaces /proc and returns the function that restores it.
func SetProcDirForTest(dir string) (restore func()) {
	prev := procDir
	procDir = dir
	return func() { procDir = prev }
}

// InService reports whether this process runs in one of agent-deck's own
// background services (bridge, notifier, heartbeat, orders, update, watcher),
// itself or as a child. systemd leaves no name in the environment, so the
// unit is read from the cgroup, which children keep.
func InService() bool {
	if agentDeckLaunchdJob(os.Getenv("XPC_SERVICE_NAME")) {
		return true
	}
	data, err := os.ReadFile(filepath.Join(procDir, "self", "cgroup"))
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if unit := filepath.Base(line); strings.HasPrefix(unit, "agent-deck-") && strings.HasSuffix(unit, ".service") {
			return true
		}
	}
	return false
}

// SetForThisRun reports whether this process, running inside a session, was
// given name for this one command (`NAME=x agent-deck launch`) and did not
// inherit it from the session: the process that started it belongs to the
// session too and has no such value. Where that process's environment cannot
// be read, the answer is false: macOS hides it for the programs it ships
// (/bin/zsh), but shows a shell or an agent the user installed.
func SetForThisRun(name string) bool {
	value, ok := os.LookupEnv(name)
	if !ok {
		return false
	}
	parent, ok := procEnviron(os.Getppid())
	return ok && givenBeyond(parent, name, value)
}

// givenBeyond reports whether name=value is not from the session that the
// process with this NUL-separated environment belongs to.
func givenBeyond(parentEnviron []byte, name, value string) bool {
	parent := Map(strings.Split(string(parentEnviron), "\x00"))
	return Leftover(parent) && parent[name] != value
}

// Map returns env ("NAME=value" entries) as a map.
func Map(env []string) map[string]string {
	out := make(map[string]string, len(env))
	for _, kv := range env {
		if name, value, ok := strings.Cut(kv, "="); ok && name != "" {
			out[name] = value
		}
	}
	return out
}

// Current is this process's environment as a map: what a tmux server it
// starts hands to its panes.
func Current() map[string]string { return Map(os.Environ()) }
