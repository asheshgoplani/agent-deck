package tmux

import (
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/childenv"
)

// Every pane a custom deck (AGENT_DECK_HOME) makes must resolve that deck's
// home: `agent-deck hook-handler`, run by the agent's hooks inside the pane,
// writes status under the home it resolves. new-session passes it with -e
// (withDeckHomeEnv, launchEnvArgs); respawn-pane, new-window and
// split-window pass it here, because they otherwise inherit the session's
// environment, which cannot repair a session that never got the home.
//
// Same trust boundary, out of scope: a process in the pane runs as the same
// user and can change its own environment before it runs the hook. The
// managed launch layers (internal/session/env.go) cannot.
//
// None of this runs without an active override: unset, empty or relative
// AGENT_DECK_HOME leaves every argv as it was.

// paneEnvMinTmux* is the first tmux with -e on new-window, split-window,
// respawn-pane and respawn-window (tmux 3.0 CHANGES); new-session -e came
// in 3.2 (launchEnvMinTmux*).
const (
	paneEnvMinTmuxMajor = 3
	paneEnvMinTmuxMinor = 0
)

// tmuxSupportsPaneEnv reports whether ver accepts -e on respawn-pane,
// new-window and split-window. Same conventions as tmuxSupportsLaunchEnv:
// unknown ("") is unsupported, unparseable ("master") is new.
func tmuxSupportsPaneEnv(ver string) bool {
	if ver == "" {
		return false
	}
	major, minor, _, ok := splitTmuxVersion(ver)
	if !ok {
		return true
	}
	return major > paneEnvMinTmuxMajor ||
		(major == paneEnvMinTmuxMajor && minor >= paneEnvMinTmuxMinor)
}

// isDeckHomeSocket reports whether socketName is the active home's own
// derived socket (agentpaths.HomeSocketName). Only this deck computes that
// name, so the clients that start its server carry this home and the
// server's environment hands it to every pane, also on a tmux without -e.
func isDeckHomeSocket(socketName string) bool {
	name, ok := agentpaths.HomeSocketName()
	return ok && strings.TrimSpace(socketName) == name
}

// deckHomeSpawnEnv returns env for a client that may start socketName's
// server (new-session, directly or through systemd-run --scope). A server
// keeps the environment of the client that started it as its global
// environment and hands it to every pane that does not override it. So on
// a shared socket ([tmux] socket_name or --tmux-socket naming one other
// than this home's own) the client must not carry AGENT_DECK_HOME, or the
// default deck's panes there, which pass no -e, would get this custom home.
// This deck's own pane gets it with new-session -e (a tmux without it is
// refused there, deckHomeNewSessionCheck). On the home's own socket env is
// returned unchanged: that server serves only this deck. Without an override
// env is returned unchanged. env nil means the process environment.
func deckHomeSpawnEnv(socketName string, env []string) []string {
	if _, ok := agentpaths.HomeOverride(); !ok || isDeckHomeSocket(socketName) {
		return env
	}
	if env == nil {
		return childenv.ForSelfReexec(agentpaths.HomeEnv)
	}
	return childenv.SelfReexecFilter(env, agentpaths.HomeEnv)
}

// deckHomeEnvRefusal is the error for a pane that cannot get the home: the
// socket's tmux lacks `command -e` and the server is not this deck's own.
func deckHomeEnvRefusal(home, socketName, command, ver, minVer string) error {
	server := "the default tmux server"
	if name := strings.TrimSpace(socketName); name != "" {
		server = "tmux socket " + strconv.Quote(name)
	}
	if ver == "" {
		ver = "of unknown version"
	}
	own, _ := agentpaths.HomeSocketName()
	return fmt.Errorf("refusing %s for %s=%s: tmux %s on %s has no %s -e (tmux %s or newer), and a shared server would give the pane another deck's environment; leave [tmux] socket_name empty so this deck uses its own socket %q, or use tmux %s or newer",
		command, agentpaths.HomeEnv, agentpaths.DisplayPath(home), ver, server, command, minVer, own, minVer)
}

// newSessionCommandName names new-session in a refusal message. It is a
// package constant, not a literal in the function, so the #1694 lint
// (TestNewSessionSpawnsCarryExplicitSize) does not take a message for a spawn.
const newSessionCommandName = "new-session"

// deckHomeNewSessionCheck refuses a new-session on socketName when the
// active home cannot reach the new pane: that socket's tmux has no
// new-session -e (< 3.2) and the server is not this deck's own socket. nil
// without an override.
func deckHomeNewSessionCheck(socketName string) error {
	home, ok := agentpaths.HomeOverride()
	if !ok || isDeckHomeSocket(socketName) {
		return nil
	}
	ver := socketTmuxVersionString(socketName)
	if tmuxSupportsLaunchEnv(ver) {
		return nil
	}
	return deckHomeEnvRefusal(home, socketName, newSessionCommandName, ver,
		fmt.Sprintf("%d.%d", launchEnvMinTmuxMajor, launchEnvMinTmuxMinor))
}

// deckHomePaneEnvArgs returns the `-e AGENT_DECK_HOME=<home>` pair for
// command (respawn-pane, new-window or split-window) on socketName: nil
// without an override, nil on this deck's own socket when its tmux has no
// -e there (the server environment carries the home), and an error on any
// other socket whose tmux has no -e.
func deckHomePaneEnvArgs(socketName, command string) ([]string, error) {
	home, ok := agentpaths.HomeOverride()
	if !ok {
		return nil, nil
	}
	ver := socketTmuxVersionString(socketName)
	if tmuxSupportsPaneEnv(ver) {
		return []string{"-e", launchEnvToken(agentpaths.HomeEnv + "=" + home)}, nil
	}
	if isDeckHomeSocket(socketName) {
		return nil, nil
	}
	return nil, deckHomeEnvRefusal(home, socketName, command, ver,
		fmt.Sprintf("%d.%d", paneEnvMinTmuxMajor, paneEnvMinTmuxMinor))
}

// systemd-run and the literal home.
//
// The service and scope launch modes hand the tmux argv to systemd-run.
// With a transient .service the service manager expands $VAR and ${VAR} in
// the command line (systemd-run(1): "$" that should not be expanded must be
// "$$"), on every systemd version. With --scope, systemd >= 254 can expand
// too (--expand-environment=, off by default for --scope, documented to be
// switched on in a future release); older systemd-run never expands under
// --scope and has no such flag. %-specifiers are resolved only when a unit
// file is loaded, never in a command line sent over the bus, so '%' needs
// nothing. Hence, only with an active override:
//   - service: the AGENT_DECK_HOME token gets "$" -> "$$" (exact on every
//     version; nothing else in the argv changes), and on this home's own
//     socket the unit gets --setenv=AGENT_DECK_HOME=<home> (environment
//     values are not expanded) so a server the unit starts carries the
//     home, also for tmux < 3.2 (never on a shared socket: deckHomeSpawnEnv);
//   - scope: --expand-environment=no when systemd-run is 254 or newer.

// systemdRunBinary is what the systemd-run version probe runs; tests point
// it at a fake.
var systemdRunBinary = "systemd-run"

// systemdRunExpandEnvMinVersion is the first systemd-run with
// --expand-environment=.
const systemdRunExpandEnvMinVersion = 254

var (
	systemdRunVersionMu     sync.Mutex
	systemdRunVersionCached bool
	systemdRunVersionValue  int
	systemdRunVersionRe     = regexp.MustCompile(`^systemd (\d+)`)
)

// systemdRunVersion returns systemd-run's major version, 0 when the probe
// fails. Probed once per process (`systemd-run --version` starts no unit).
func systemdRunVersion() int {
	systemdRunVersionMu.Lock()
	defer systemdRunVersionMu.Unlock()
	if systemdRunVersionCached {
		return systemdRunVersionValue
	}
	systemdRunVersionCached = true
	out, err := commandCombinedOutput(exec.Command(systemdRunBinary, "--version")) // #nosec G204 -- fixed binary name (test seam), fixed argv
	if err != nil {
		return 0
	}
	if m := systemdRunVersionRe.FindStringSubmatch(strings.TrimSpace(string(out))); m != nil {
		systemdRunVersionValue, _ = strconv.Atoi(m[1])
	}
	return systemdRunVersionValue
}

// resetSystemdRunVersionCache forgets the probed version (tests).
func resetSystemdRunVersionCache() {
	systemdRunVersionMu.Lock()
	defer systemdRunVersionMu.Unlock()
	systemdRunVersionCached = false
	systemdRunVersionValue = 0
}

// systemdScopeDeckHomeArgs returns the systemd-run flags a --scope launch
// needs to keep the home literal: --expand-environment=no on systemd 254+
// with an active override, nil otherwise.
func systemdScopeDeckHomeArgs() []string {
	if _, ok := agentpaths.HomeOverride(); !ok {
		return nil
	}
	if systemdRunVersion() < systemdRunExpandEnvMinVersion {
		return nil
	}
	return []string{"--expand-environment=no"}
}

// systemdServiceDeckHomeArgs returns the --setenv flag for a transient
// service on this home's own socket with an active override, nil otherwise:
// on a shared socket the server the unit starts would keep the home in its
// global environment (see deckHomeSpawnEnv), and the pane gets it with -e.
func systemdServiceDeckHomeArgs(socketName string) []string {
	home, ok := agentpaths.HomeOverride()
	if !ok || !isDeckHomeSocket(socketName) {
		return nil
	}
	return []string{"--setenv=" + agentpaths.HomeEnv + "=" + home}
}

// mapDeckHomeEnvToken returns args with f applied to every
// `-e AGENT_DECK_HOME=...` value, or args itself without an override.
func mapDeckHomeEnvToken(args []string, f func(string) string) []string {
	if _, ok := agentpaths.HomeOverride(); !ok {
		return args
	}
	prefix := agentpaths.HomeEnv + "="
	var out []string
	for i, a := range args {
		if i > 0 && args[i-1] == "-e" && strings.HasPrefix(a, prefix) {
			if out == nil {
				out = append([]string(nil), args...)
			}
			out[i] = prefix + f(a[len(prefix):])
		}
	}
	if out == nil {
		return args
	}
	return out
}

// systemdServiceTmuxArgs escapes the home token of a tmux argv for a
// transient service's command line ("$" -> "$$").
func systemdServiceTmuxArgs(tmuxArgs []string) []string {
	return mapDeckHomeEnvToken(tmuxArgs, func(v string) string {
		return strings.ReplaceAll(v, "$", "$$")
	})
}

// systemdRunLiteralTmuxArgs undoes systemdServiceTmuxArgs, for the tmux
// argv the service -> scope -> direct fallback takes back out of a service
// argv. It is the exact inverse: every "$" became "$$".
func systemdRunLiteralTmuxArgs(tmuxArgs []string) []string {
	return mapDeckHomeEnvToken(tmuxArgs, func(v string) string {
		return strings.ReplaceAll(v, "$$", "$")
	})
}
