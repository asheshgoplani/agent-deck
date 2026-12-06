package childenv

import (
	"os"
	"strings"
)

// mallocStackLoggingPrefix matches macOS libmalloc's stack-logging switches:
// MallocStackLogging, MallocStackLoggingNoCompact, MallocStackLoggingDirectory
// and any later MallocStackLogging* variant.
//
// Issue #3412: with stack logging state set, libmalloc's fork-child handler
// prints "MallocStackLogging: can't turn off malloc stack logging because it
// was not enabled." on fd 2 of every fork child, before Go's forkExec has
// redirected the child's stdio. That fd is the TUI's tty, and the TUI forks
// tmux several times a second, so the message floods the screen. agent-deck
// never wants its children to run with stack logging, so the variables are
// stripped from every child env and from the process env at startup.
//
// Scope decision: only MallocStackLogging* is stripped. Other libmalloc
// debug switches (MallocNanoZone, MallocScribble, MallocGuardEdges, ...) and
// Linux/Go debug variables (MALLOC_CHECK_, MALLOC_PERTURB_, GODEBUG, ...) are
// deliberate user settings that change behaviour, not just output, and none
// of them prints per fork into the parent's tty. They are passed through.
const mallocStackLoggingPrefix = "MallocStackLogging"

// isMallocStackLoggingEntry reports whether the KEY=VALUE entry kv sets a
// MallocStackLogging* variable.
//
// The match is case-sensitive on purpose: environment names are
// case-sensitive on macOS and libmalloc looks the variables up by their
// exact names, so "mallocstacklogging=1" does not turn stack logging on and
// is some other program's setting, which is passed through
// (TestFilterEnv_MallocStackLoggingMatchIsCaseSensitive).
func isMallocStackLoggingEntry(kv string) bool {
	if !strings.HasPrefix(kv, mallocStackLoggingPrefix) {
		return false
	}
	return strings.IndexByte(kv, '=') > 0
}

// ScrubMallocStackLoggingEnv unsets every MallocStackLogging* variable in the
// current process environment (#3412). Most children (tmux polls, the tmux server and
// therefore every pane it starts) inherit the process environment as is, so
// agent-deck calls this at startup, before anything can fork. A no-op when no
// such variable is set, which is every Linux host and almost every Mac.
//
// This covers MSL inherited through the environment only. MSL that macOS
// switches on at runtime inside the TUI is handled by internal/forkstderr.
func ScrubMallocStackLoggingEnv() {
	for _, kv := range os.Environ() {
		if !isMallocStackLoggingEntry(kv) {
			continue
		}
		_ = os.Unsetenv(kv[:strings.IndexByte(kv, '=')])
	}
}
