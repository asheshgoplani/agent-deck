package tmux

import (
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
)

// new-session -e (environment for the new session and its first pane) is
// tmux >= 3.2.
const (
	launchEnvMinTmuxMajor = 3
	launchEnvMinTmuxMinor = 2
)

// tmuxSupportsLaunchEnv reports whether ver (as parseTmuxVersion returns it)
// accepts new-session -e. An empty (unknown) version is unsupported, so the
// caller keeps its fallback; an unparseable one ("master") counts as new.
func tmuxSupportsLaunchEnv(ver string) bool {
	if ver == "" {
		return false
	}
	major, minor, _, ok := splitTmuxVersion(ver)
	if !ok {
		return true
	}
	return major > launchEnvMinTmuxMajor ||
		(major == launchEnvMinTmuxMajor && minor >= launchEnvMinTmuxMinor)
}

// SupportsLaunchEnv reports whether Session.LaunchEnv reaches the pane on
// this host's tmux. When it does not, Start ignores LaunchEnv and the caller
// has to deliver the variables some other way.
func SupportsLaunchEnv() bool {
	return tmuxSupportsLaunchEnv(hostTmuxVersionString())
}

// SupportsLaunchEnvOn is SupportsLaunchEnv for a session on socketName.
// Without AGENT_DECK_HOME it is exactly SupportsLaunchEnv. With it, it asks
// the tmux that spawns on that socket ([tmux.binaries]), which is what
// Start gates new-session -e on (launchEnvVersion).
func SupportsLaunchEnvOn(socketName string) bool {
	return tmuxSupportsLaunchEnv(launchEnvVersion(socketName))
}

// launchEnvVersion is the tmux version new-session -e is gated on: the
// host's without AGENT_DECK_HOME (unchanged), and with it the version of the
// binary that actually spawns on socketName, so a 3.1 [tmux.binaries] entry
// is never handed a flag it rejects and a missing home is caught
// (deckHomeNewSessionCheck).
func launchEnvVersion(socketName string) string {
	if _, ok := agentpaths.HomeOverride(); ok {
		return socketTmuxVersionString(socketName)
	}
	return hostTmuxVersionString()
}

// withDeckHomeEnv returns env plus AGENT_DECK_HOME=<home> when this deck runs
// with that override and env does not set it already. Every pane must resolve
// the same home as the deck that made it: `agent-deck hook-handler`, run by
// the agent's hooks, writes its status under the home it resolves, and a hook
// that fell back to ~/.agent-deck would report to the other deck. Inheriting
// it from the tmux server is not enough: a server started earlier without it
// (the shared default socket, or a deck restarted with a new home) hands its
// own environment to new panes.
func withDeckHomeEnv(env []string) []string {
	home, ok := agentpaths.HomeOverride()
	if !ok {
		return env
	}
	prefix := agentpaths.HomeEnv + "="
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			return env
		}
	}
	out := make([]string, 0, len(env)+1)
	out = append(out, env...)
	return append(out, prefix+home)
}

// launchEnvArgs returns the new-session `-e NAME=value` pairs for env, or
// nil when env is empty or the tmux for socketName has no -e
// (launchEnvVersion). Each pair is its own argv token, so a value needs no
// shell quoting; only a trailing ';' needs escaping (launchEnvToken).
func launchEnvArgs(socketName string, env []string) []string {
	if len(env) == 0 || !SupportsLaunchEnvOn(socketName) {
		return nil
	}
	args := make([]string, 0, 2*len(env))
	for _, kv := range env {
		args = append(args, "-e", launchEnvToken(kv))
	}
	return args
}

// launchEnvToken escapes kv for tmux's argv parser, which treats a token
// ending in ';' as a command separator: "T=a;" would end new-session at
// "T=a" and parse the next "-e" as a command. tmux drops a trailing ';' and,
// if the token then ends in '\', turns that '\' into ';'. So one '\' put
// before a trailing ';' gives back the value exactly, also for a value that
// already ends in "\;".
func launchEnvToken(kv string) string {
	if strings.HasSuffix(kv, ";") {
		return kv[:len(kv)-1] + `\;`
	}
	return kv
}
