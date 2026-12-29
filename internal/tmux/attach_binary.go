package tmux

import (
	"context"
	"errors"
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
// (until then its attaches carry no -N). Success is cached while the executable identity matches.
const executableVersionFailureTTL = 2 * time.Second

type executableVersionEntry struct {
	done chan struct{} // closed once ver/ok/at are set
	ver  string
	ok   bool
	at   time.Time
	// timedOut: `-V` gave no answer in time, as on a busy host.
	timedOut bool
	unstable bool   // executable replaced repeatedly during the probe
	build    string // tmuxVersionCacheKey of the executable that was probed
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
	return executableVersion(ResolveExecutable(exe)).ver
}

func executableVersion(exe string) *executableVersionEntry {
	for changes := 0; ; {
		executableVersionMu.Lock()
		e, found := executableVersionCache[exe]
		if !found {
			e = &executableVersionEntry{done: make(chan struct{})}
			executableVersionCache[exe] = e
			executableVersionMu.Unlock()
			e.build, _ = tmuxVersionCacheKey(exe)
			e.ver, e.ok, e.timedOut = probeExecutableVersion(exe)
			e.at = time.Now()
			close(e.done)
		} else {
			executableVersionMu.Unlock()
			<-e.done
		}
		// The first caller and waiters must both recheck after the probe.
		build, ok := tmuxVersionCacheKey(exe)
		if !ok || e.build == "" || build != e.build {
			forgetExecutableVersion(exe, e)
			if !found && !ok && e.build == "" {
				return e
			} // uncached probe
			changes++
			if changes >= 3 {
				return &executableVersionEntry{unstable: true}
			}
			continue
		}
		if e.ok || time.Since(e.at) < executableVersionFailureTTL {
			return e
		}
		// A stale failure: drop it (unless another caller already did) and
		// probe again.
		forgetExecutableVersion(exe, e)
	}
}

func forgetExecutableVersion(exe string, e *executableVersionEntry) {
	executableVersionMu.Lock()
	defer executableVersionMu.Unlock()
	if executableVersionCache[exe] == e {
		delete(executableVersionCache, exe)
	}
}

// attachNoStartServer reports whether an attach run with exe carries -N. A
// `-V` that timed out counts as yes: the host is busy, which is when a tmux
// server refuses connects and an unguarded attach would delete its socket. If
// that tmux is older than 3.2 the attach fails and the next one, after a
// probe that answered, works. A tmux replaced in place is probed again.
func attachNoStartServer(exe string) bool {
	exe = ResolveExecutable(exe)
	e := executableVersion(exe)
	return e.unstable || e.timedOut || tmuxSupportsNoStartServer(e.ver)
}

func probeExecutableVersion(exe string) (ver string, ok, timedOut bool) {
	raw, err := cachedTmuxVersionRaw(exe)
	if err != nil {
		return "", false, errors.Is(err, context.DeadlineExceeded)
	}
	ver = parseTmuxVersion(raw)
	return ver, ver != "", false
}

// AttachArgsForBinary is AttachArgs for a caller that launches exe itself:
// -N is added to an attach only when exe (resolve it with ResolveExecutable
// and exec that same path) is tmux 3.2 or newer, or too busy to say.
func AttachArgsForBinary(exe string, args ...string) []string {
	out := withNoStartServerForAttach(args, func() bool { return attachNoStartServer(exe) })
	if len(out) == len(args) {
		return slices.Clone(args)
	}
	return out
}
