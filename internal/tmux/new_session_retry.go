package tmux

import (
	"os"
	"path/filepath"
	"strings"
)

// guardedNewSessionFailure classifies a failed `-N new-session` (#3634).
type guardedNewSessionFailure int

const (
	// guardedNewSessionOtherFailure: no no-server diagnostic (a duplicate
	// name, a bad option, ...). Start's usual error handling applies.
	guardedNewSessionOtherFailure guardedNewSessionFailure = iota
	// guardedNewSessionRetryPlain: the spawn's own socket file does not
	// exist, so a plain new-session has nothing to unlink and may start the
	// server.
	guardedNewSessionRetryPlain
	// guardedNewSessionTryAgain: a no-server diagnostic that does not prove
	// the spawn's own socket is missing (a refused connect to a busy server,
	// a diagnostic for another path, or a socket file present again). A
	// plain new-session could unlink a live server's socket, so Start fails
	// with a retryable error.
	guardedNewSessionTryAgain
)

// spawnSocketPath returns the socket path a tmux client run with the tmux
// argv args (the launcher excluded) and the environment env connects to: the
// argv's -S path, else its -L name (an explicit "-L default" included), else
// $TMUX's socket, else the default socket under $TMUX_TMPDIR. env is the
// command's Env; nil means it inherits this process's environment. The argv
// is authoritative: it is what the client runs with, and it may pin a socket
// the session's socket name alone does not (a socket-less session inside a
// pane on a [tmux.binaries] socket is pinned to "-L default").
func spawnSocketPath(env []string, uid int, args []string) string {
	lookup := os.Getenv
	if env != nil {
		lookup = envListLookup(env)
	}
	return resolveTmuxSocketPath(lookup, uid, "", args)
}

// verifiedSpawnSocketPath derives the retry target independently of the
// session command and its payload. The actual argv must corroborate it.
// A different selector or changed environment cannot justify a plain retry.
func verifiedSpawnSocketPath(name string, env []string, uid int, args []string) string {
	if !validProofSelector(name) || !validProofSelector(socketNameFlag(args)) {
		return ""
	}
	name = strings.TrimSpace(name)
	if name == "" && tmuxEnvNamesConfiguredSocket(os.Getenv) {
		name = defaultTmuxSocketName
	}
	lookup := os.Getenv
	if env != nil {
		lookup = envListLookup(env)
	}
	expected := resolveTmuxSocketPath(lookup, uid, name, nil)
	if !validSocketFilePath(expected) || spawnSocketPath(env, uid, args) != expected {
		return ""
	}
	return expected
}

// envListLookup looks a variable up in a KEY=VALUE list the way exec does:
// the last entry for a key wins, and an absent key reads as "".
func envListLookup(env []string) func(string) string {
	return func(key string) string {
		for i := len(env) - 1; i >= 0; i-- {
			if v, ok := strings.CutPrefix(env[i], key+"="); ok {
				return v
			}
		}
		return ""
	}
}

// classifyGuardedNewSessionFailure decides what Start does after its
// `-N new-session` failed with output, given socketPath, the socket that
// spawn used (spawnSocketPath). A plain retry, which may unlink whatever is
// at the socket path and start a server there, is allowed only when tmux
// reported that very path missing ("error connecting to <path> (No such file
// or directory)") and an Lstat of it still finds nothing.
func classifyGuardedNewSessionFailure(output, socketPath string) guardedNewSessionFailure {
	for _, line := range strings.Split(output, "\n") {
		path, missing, ok := parseNoServerStderr(line)
		if !ok {
			continue
		}
		if missing && validSocketFilePath(path) && sameSocketPath(path, socketPath) && socketFileMissing(socketPath) {
			return guardedNewSessionRetryPlain
		}
		return guardedNewSessionTryAgain
	}
	return guardedNewSessionOtherFailure
}

// sameSocketPath reports whether the socket path tmux printed (it resolves
// symlinks in the socket directory, so darwin's /tmp reads /private/tmp) and
// the one agent-deck resolved name the same socket.
func sameSocketPath(printed, resolved string) bool {
	if printed == "" || resolved == "" {
		return false
	}
	a, b := filepath.Clean(printed), filepath.Clean(resolved)
	if a == b || normalizeTmpPath(a) == normalizeTmpPath(b) {
		return true
	}
	if filepath.Base(a) != filepath.Base(b) {
		return false
	}
	da, errA := filepath.EvalSymlinks(filepath.Dir(a))
	db, errB := filepath.EvalSymlinks(filepath.Dir(b))
	return errA == nil && errB == nil && da == db
}
