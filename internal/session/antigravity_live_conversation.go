package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/shellwords"
)

// antigravityPaneOpenPaths lists the filesystem paths held open by the pane's
// live Antigravity (`agy`) processes. A non-nil error means the list may be
// incomplete. Test seam (mirrors codexPaneOpenPaths).
var antigravityPaneOpenPaths = (*Instance).openAntigravityProcessPaths

// isAntigravityArgs reports whether a process command line (from `ps -o args=`)
// belongs to the Antigravity CLI (`agy`). Matching the executable basename
// avoids scanning arbitrary child commands (such as `git` or `bash`) spawned
// inside the pane while still handling script-wrapped `agy` invocations.
func isAntigravityArgs(args string) bool {
	tokens := splitAntigravityTokens(strings.TrimSpace(args))
	if len(tokens) == 0 {
		return false
	}
	words := shellwords.CommandWords(tokens)
	if len(words) == 0 {
		return false
	}
	base := strings.ToLower(shellwords.ExecutableBase(words))
	if isAntigravityExecutableName(base) {
		return true
	}
	if len(words) >= 2 && isScriptInterpreterName(base) {
		return isAntigravityExecutableName(strings.ToLower(filepath.Base(words[1])))
	}
	return false
}

func isAntigravityExecutableName(base string) bool {
	switch base {
	case "agy", "agy.exe", "antigravity", "antigravity-cli":
		return true
	default:
		return false
	}
}

func isScriptInterpreterName(base string) bool {
	switch base {
	case "sh", "bash", "zsh", "dash", "node", "python", "python3":
		return true
	default:
		return false
	}
}

func isLikelyAntigravityProcessPID(pid int) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), psSnapshotTimeout)
	defer cancel()
	// #nosec G204 -- "ps" is a fixed binary; only dynamic arg is strconv.Itoa(int).
	argsOut, err := boundedProcessOutput(ctx, "ps", "-p", strconv.Itoa(pid), "-o", "args=")
	if err != nil {
		return false, fmt.Errorf("antigravity process probe: inspect pid %d: %w", pid, err)
	}
	return isAntigravityArgs(string(argsOut)), nil
}

// isLikelyAntigravityProcess reads pid's argv from the pass's shared process
// snapshot when present, falling back to `ps -p <pid> -o args=` otherwise.
func (p *StatusUpdatePass) isLikelyAntigravityProcess(pid int) (bool, error) {
	if p != nil {
		if args, ok := p.processes().args[pid]; ok {
			return isAntigravityArgs(args), nil
		}
	}
	return isLikelyAntigravityProcessPID(pid)
}

func (i *Instance) collectAntigravityProcessCandidates(pass *StatusUpdatePass) ([]int, error) {
	pids, probeErr := i.collectTmuxPaneProcessTreePIDs(pass)
	candidates := make([]int, 0, len(pids))
	for _, pid := range pids {
		likely, err := pass.isLikelyAntigravityProcess(pid)
		if err != nil {
			probeErr = errors.Join(probeErr, err)
			continue
		}
		if likely {
			candidates = append(candidates, pid)
		}
	}
	return candidates, probeErr
}

func (i *Instance) openAntigravityProcessPaths(pass *StatusUpdatePass) ([]string, error) {
	// Ensure a single ps snapshot is shared between tree discovery and argv
	// filtering even for ad-hoc callers (pass == nil): this avoids spawning
	// `ps -p` per child PID and eliminates races with short-lived tool
	// subprocesses exiting mid-probe.
	if pass == nil {
		pass = &StatusUpdatePass{}
	}
	pids, probeErr := i.collectAntigravityProcessCandidates(pass)
	var paths []string
	var owners []int
	for _, pid := range pids {
		var open []string
		var err error
		if runtime.GOOS == "linux" {
			open, err = procFDLinkTargets(pid)
		} else {
			open, err = procfdOpenVnodePaths(pid)
		}
		for _, path := range open {
			if strings.HasSuffix(path, ".lock") {
				owners = append(owners, pid)
				paths = append(paths, path)
			}
		}
		probeErr = errors.Join(probeErr, err)
	}
	// A PID can be recycled between the shared process snapshot and the
	// descriptor read. Recheck both pane ancestry and argv on a fresh pass.
	if len(owners) > 0 && probeErr == nil {
		fresh, err := i.collectAntigravityProcessCandidates(&StatusUpdatePass{})
		for _, pid := range owners {
			if err != nil || !slices.Contains(fresh, pid) {
				return nil, errors.New("antigravity lock owner changed during probe")
			}
		}
	}
	return paths, probeErr
}

func appendUniquePath(dst []string, p string) []string {
	p = filepath.Clean(p)
	for _, existing := range dst {
		if existing == p {
			return dst
		}
	}
	return append(dst, p)
}

// antigravityPresenceLockDirs returns the `presence` directories whose
// `<conversation-id>.lock` descriptors may belong to this instance.
//
// Antigravity CLI holds `<dataDir>/presence/<conversation-id>.lock` open for
// the active foreground conversation (and releases it on `/clear`, `/resume`,
// or `/fork`; in-process subagents open `conversations/<subagent-id>.db`
// without taking a presence lock).
func (i *Instance) antigravityPresenceLockDirs() []string {
	dataDir := i.antigravityDataDir()
	if dataDir == "" {
		return nil
	}
	var dirs []string
	add := func(base string) {
		if base == "" {
			return
		}
		p := filepath.Join(base, "presence")
		dirs = appendUniquePath(dirs, p)
		if resolved, err := filepath.EvalSymlinks(p); err == nil && resolved != "" {
			dirs = appendUniquePath(dirs, resolved)
		}
	}
	add(dataDir)
	// Mount-namespaced wrappers (e.g. `bwrap --bind ~/.gemini2 ~/.gemini`) keep
	// the child's visible FD target under `~/.gemini/antigravity-cli/presence`
	// even when the host account data_dir points elsewhere. Because we only
	// scan FDs of `agy` processes inside this pane's own process tree, the
	// default path stays scoped to this pane.
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		add(filepath.Join(home, ".gemini", "antigravity-cli"))
	}
	return dirs
}

func extractAntigravityPresenceLockID(path string, allowedDirs []string) string {
	path = strings.TrimSpace(path)
	if path == "" || strings.HasSuffix(path, " (deleted)") {
		return ""
	}
	cleaned := filepath.Clean(path)
	dir := filepath.Dir(cleaned)
	matched := false
	for _, allowed := range allowedDirs {
		if dir == allowed {
			matched = true
			break
		}
	}
	if !matched {
		return ""
	}
	base := filepath.Base(cleaned)
	if !strings.HasSuffix(base, ".lock") {
		return ""
	}
	return antigravityValidConversationID(strings.TrimSuffix(base, ".lock"))
}

// LiveAntigravityConversationID returns the single Antigravity conversation
// held open via `<dataDir>/presence/<id>.lock` by this pane's live `agy`
// process. It returns "" when the session is remote/sandboxed, when the probe
// is incomplete, or when more than one presence lock is open simultaneously
// (fail closed).
func (i *Instance) LiveAntigravityConversationID() string {
	return i.liveAntigravityConversationID(nil)
}

func (i *Instance) liveAntigravityConversationID(pass *StatusUpdatePass) string {
	if i == nil || i.Tool != "antigravity" || i.SSHHost != "" || i.IsSandboxed() || i.tmuxSession == nil {
		return ""
	}
	allowedDirs := i.antigravityPresenceLockDirs()
	if len(allowedDirs) == 0 {
		return ""
	}
	paths, err := antigravityPaneOpenPaths(i, pass)
	if err != nil {
		return ""
	}
	owned := ""
	for _, path := range paths {
		id := extractAntigravityPresenceLockID(path, allowedDirs)
		if id == "" {
			continue
		}
		if owned != "" && owned != id {
			return ""
		}
		owned = id
	}
	return owned
}
