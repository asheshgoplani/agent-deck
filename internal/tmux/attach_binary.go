package tmux

import (
	"context"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// The -N gate (#3634) must read the version of the executable that is
// actually launched: a 3.1c client rejects -N, and a 3.8a attach without it
// can still replace a busy server's socket. Callers that run tmux
// themselves (the hosted dashboard, the web terminal) resolve the
// executable once, probe it with AttachArgsForBinary, and exec that same
// path.

// executableVersionProbeTimeout bounds one `<exe> -V`. A tmux that does not
// answer in time (a wedged binary, a stalled filesystem) reads as unknown.
const executableVersionProbeTimeout = 2 * time.Second

// executableVersionFailureTTL is how long a failed probe is remembered:
// long enough that a burst of attaches shares one failure, short enough
// that a tmux which supports -N regains it soon after a transient failure
// (until then its attaches carry no -N). A success is kept for the life of
// the process.
const executableVersionFailureTTL = 2 * time.Second

type executableVersionEntry struct {
	done chan struct{} // closed once ver/ok/at are set
	ver  string
	ok   bool
	at   time.Time
}

var (
	executableVersionMu    sync.Mutex
	executableVersionCache = map[string]*executableVersionEntry{}
)

// ResolveExecutable returns the absolute path of the tmux executable bin
// names: bin itself when it holds a path separator, else its PATH lookup.
// On failure bin is returned unchanged; exec then fails the same way it
// would have.
func ResolveExecutable(bin string) string {
	path := bin
	if !strings.ContainsRune(bin, filepath.Separator) {
		p, err := exec.LookPath(bin)
		if err != nil {
			return bin
		}
		path = p
	}
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}

// executableVersionString returns the parsed `<exe> -V` version, or "" when
// the probe failed or timed out. Results are cached per exe path. Concurrent
// callers for one exe share a single probe; the cache mutex is never held
// while a probe runs, so a slow binary stalls only its own callers.
func executableVersionString(exe string) string {
	for {
		executableVersionMu.Lock()
		e, found := executableVersionCache[exe]
		if !found {
			e = &executableVersionEntry{done: make(chan struct{})}
			executableVersionCache[exe] = e
			executableVersionMu.Unlock()
			e.ver, e.ok = probeExecutableVersion(exe)
			e.at = time.Now()
			close(e.done)
			return e.ver
		}
		executableVersionMu.Unlock()
		<-e.done
		if e.ok || time.Since(e.at) < executableVersionFailureTTL {
			return e.ver
		}
		// A stale failure: drop it (unless another caller already did) and
		// probe again.
		executableVersionMu.Lock()
		if executableVersionCache[exe] == e {
			delete(executableVersionCache, exe)
		}
		executableVersionMu.Unlock()
	}
}

func probeExecutableVersion(exe string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), executableVersionProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-V") //nolint:gosec // G204/G702: a tmux executable from PATH or [tmux.binaries], fixed argv, no shell
	// A killed script can leave a child holding the output pipe; stop
	// waiting for it shortly after the deadline.
	cmd.WaitDelay = 500 * time.Millisecond
	out, err := commandCombinedOutput(cmd)
	if err != nil {
		return "", false
	}
	ver := parseTmuxVersion(strings.TrimSpace(string(out)))
	return ver, ver != ""
}

// AttachArgsForBinary is AttachArgs for a caller that launches exe itself:
// -N is added to an attach only when exe (resolve it with ResolveExecutable
// and exec that same path) reports tmux 3.2 or newer.
func AttachArgsForBinary(exe string, args ...string) []string {
	out := withNoStartServerForAttach(args, func() bool {
		return tmuxSupportsNoStartServer(executableVersionString(exe))
	})
	if len(out) == len(args) {
		return slices.Clone(args)
	}
	return out
}
