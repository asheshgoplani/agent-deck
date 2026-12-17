package tmux

import (
	"slices"
	"strings"
	"time"
)

// tmux's global -N ("do not start the server") keeps a client from starting a
// server of its own (#3634).
//
// attach-session is a command tmux lets start a server (CMD_STARTSERVER), and
// for such a command tmux reads a refused connection as "no server". It tries
// once more, then unlinks the socket file and starts a fresh server there
// (client.c, client_connect). On macOS a connect to a Unix socket is refused
// when the server's accept queue is full (128 waiting connections), so one
// attach to a BUSY server deletes the live server's socket. The new server has
// no sessions and exits; the old one keeps running with every session, but no
// client can reach it any more. agent-deck then reads those sessions as
// stopped and refuses `session send`.
//
// With -N the client never starts a server and never unlinks the socket: a
// refused attach fails ("no server running on <path>") and the caller retries
// later, which every attach call site already does (the control pipe's connect
// budget and reconnect loop, the key sender's send-keys fallback, a terminal
// that reports the failed attach). An attach to a healthy server is unchanged.
//
// tmux added -N in 3.2. An older tmux rejects it as an unknown flag, so the
// flag is only added when the socket's tmux is known to be 3.2 or newer; an
// unknown version keeps today's argv.
const noStartServerFlag = "-N"

// The command names this file matches on. Package-level constants, so the
// repo-wide argv lints (the #1789 attach -u lint, the #1694 new-session size
// lint) do not read the matching code as a spawn.
const (
	attachSessionCommand = "attach-session"
	newSessionCommand    = "new-session"
)

// noStartServerMinMajor / noStartServerMinMinor: the first tmux with -N.
const (
	noStartServerMinMajor = 3
	noStartServerMinMinor = 2
)

// tmuxSupportsNoStartServer reports whether a tmux of version ver (as
// parseTmuxVersion returns it, e.g. "3.6a") accepts the global -N flag.
// "master"/"next" builds are newer than any release. An empty or unparseable
// version is unknown and reads as unsupported: a wrong "yes" would make every
// attach fail on an old tmux, a wrong "no" only keeps today's argv.
func tmuxSupportsNoStartServer(ver string) bool {
	ver = strings.TrimSpace(ver)
	if ver == "master" || ver == "next" || strings.HasPrefix(ver, "next-") {
		return true
	}
	major, minor, _, ok := splitTmuxVersion(ver)
	if !ok {
		return false
	}
	if major != noStartServerMinMajor {
		return major > noStartServerMinMajor
	}
	return minor >= noStartServerMinMinor
}

// noStartServerSupported reports whether the tmux that serves socketName
// accepts -N: the socket's [tmux.binaries] binary, else the host's tmux. Both
// versions are probed once and cached.
func noStartServerSupported(socketName string) bool {
	return tmuxSupportsNoStartServer(socketTmuxVersionString(socketName))
}

// tmuxGlobalFlagsWithValue are tmux's global options that take an argument
// (tmux(1): -c shell-command, -f file, -L socket-name, -S socket-path,
// -T features).
const tmuxGlobalFlagsWithValue = "cfLST"

// tmuxCommandIndex returns the index in args of the tmux command (the first
// argument after tmux's global options), or -1 when there is none.
func tmuxCommandIndex(args []string) int {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			if i+1 < len(args) {
				return i + 1
			}
			return -1
		}
		if len(a) < 2 || a[0] != '-' {
			return i
		}
		// A cluster of single-letter flags ("-u", "-CC", "-uL"): a flag that
		// takes a value consumes the rest of the cluster, or the next
		// argument when it is the cluster's last letter.
		for j := 1; j < len(a); j++ {
			if strings.IndexByte(tmuxGlobalFlagsWithValue, a[j]) >= 0 {
				if j == len(a)-1 {
					i++
				}
				break
			}
		}
	}
	return -1
}

// isAttachCommand reports whether cmd names tmux's attach-session. tmux
// resolves a command by unambiguous prefix and attach-session is the only
// command starting with "a", so "attach", "att" and "a" are attach-session
// too; "attach" is also its alias.
func isAttachCommand(cmd string) bool {
	return cmd != "" && strings.HasPrefix(attachSessionCommand, cmd)
}

// hasNoStartServerFlag reports whether the global options before the command
// already carry -N (alone or in a cluster such as "-uN").
func hasNoStartServerFlag(args []string, cmdIdx int) bool {
	for i := 0; i < cmdIdx; i++ {
		a := args[i]
		if len(a) < 2 || a[0] != '-' || a == "--" {
			continue
		}
		for j := 1; j < len(a); j++ {
			if a[j] == 'N' {
				return true
			}
			if strings.IndexByte(tmuxGlobalFlagsWithValue, a[j]) >= 0 {
				if j == len(a)-1 {
					i++ // the next argument is this flag's value
				}
				break
			}
		}
	}
	return false
}

// startsServerElsewhere reports whether a command list, starting at its
// first command, chains a command that must be allowed to start a server
// (new-session, start-server, or their aliases). -N applies to the whole
// client, so such an argv is left alone. Only a word that begins a command
// counts (the first, or one after a ";" separator), so a target or argument
// that happens to read "new" does not.
func startsServerElsewhere(cmdList []string) bool {
	for i := 1; i < len(cmdList); i++ {
		if !strings.HasSuffix(cmdList[i-1], ";") {
			continue
		}
		if _, ok := serverStartingCommands[cmdList[i]]; ok {
			return true
		}
	}
	return false
}

// withNoStartServerForAttach returns args with -N inserted just before the
// command when the command is attach-session: an attach is always to a server
// that already holds the session, so it must never start one (#3634). Any
// other argv, one that already has -N, or one that also starts a server is
// returned as is (the same slice). supported is whether the target tmux
// accepts -N; it is only consulted for an attach, so other commands never
// probe the tmux version. A changed argv is a fresh slice.
func withNoStartServerForAttach(args []string, supported func() bool) []string {
	idx := tmuxCommandIndex(args)
	if idx < 0 || !isAttachCommand(args[idx]) || hasNoStartServerFlag(args, idx) ||
		startsServerElsewhere(args[idx:]) || !supported() {
		return args
	}
	return slices.Insert(slices.Clone(args), idx, noStartServerFlag)
}

// AttachArgs returns a copy of args with tmux's -N added when they attach to
// a session on socketName and that socket's tmux supports it. For tmux argv
// that do not go through this package's command builders (the web terminal
// bridge, the dashboard host). socketName is the -L name, or "" for the
// default server.
func AttachArgs(socketName string, args ...string) []string {
	out := withNoStartServerForAttach(args, func() bool { return noStartServerSupported(socketName) })
	if len(out) == len(args) {
		return slices.Clone(args)
	}
	return out
}

// withNoStartServerForNewSession returns a copy of a new-session spawn argv
// (direct tmux or wrapped in systemd-run) with -N inserted just before its
// first "new-session". Start uses it only when the server is known to be
// running: -N on the very first new-session would refuse to start the server
// the session needs. The second result is false when args has no
// new-session.
func withNoStartServerForNewSession(args []string) ([]string, bool) {
	idx := slices.Index(args, newSessionCommand)
	if idx < 0 {
		return slices.Clone(args), false
	}
	return slices.Insert(slices.Clone(args), idx, noStartServerFlag), true
}

// serverKnownRunning reports whether agent-deck has positive, current
// evidence that a tmux server is running on socketName: a live control pipe
// attached to a session there (its client is connected to that server right
// now), or a fresh successful listing of that socket that named at least one
// session (a server with sessions does not exit by itself). Nothing here
// forks. Without such evidence Start keeps today's new-session, which may
// start the first server.
func serverKnownRunning(socketName string) bool {
	socket := strings.TrimSpace(socketName)
	if pm := GetPipeManager(); pm != nil && pm.hasAlivePipeOnSocket(socket) {
		return true
	}
	socketSessionCacheMu.Lock()
	defer socketSessionCacheMu.Unlock()
	entry, ok := socketSessionCache[socket]
	return ok && entry.warm && entry.listed && len(entry.names) > 0 &&
		time.Since(entry.refreshedAt) <= socketSessionCacheTTL
}

// hasAlivePipeOnSocket reports whether any live control pipe is attached to a
// session on socketName.
func (pm *PipeManager) hasAlivePipeOnSocket(socketName string) bool {
	pm.mu.RLock()
	defer pm.mu.RUnlock()
	for _, p := range pm.pipes {
		if p != nil && strings.TrimSpace(p.socketName) == socketName && p.IsAlive() {
			return true
		}
	}
	return false
}

// newSessionRefusedByLiveSocket reports whether a failed `-N new-session`
// found the socket file present but refused ("no server running on <path>"):
// the server there is busy (or died leaving its socket behind). Start must
// not fall back to a plain new-session then, which would unlink that socket
// and orphan a live server. A missing socket file ("error connecting to
// <path> (No such file or directory)") is not this case: there is nothing to
// unlink, so the plain new-session that starts a server is safe.
func newSessionRefusedByLiveSocket(output string) (refused, socketMissing bool) {
	for _, line := range strings.Split(output, "\n") {
		if _, missing, ok := parseNoServerStderr(line); ok {
			return !missing, missing
		}
	}
	return false, false
}
