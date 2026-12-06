package childenv

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Issue #3412: on macOS a child that inherits MallocStackLogging* makes
// libmalloc print "MallocStackLogging: can't turn off malloc stack logging
// because it was not enabled." in the fork child, on the parent's tty, before
// Go's forkExec redirects stdio. The TUI forks tmux many times a second, so
// the message floods the screen. No child env may carry these variables.
func TestFilterEnv_StripsMallocStackLogging(t *testing.T) {
	in := []string{
		"PATH=/usr/bin",
		"MallocStackLogging=1",
		"MallocStackLoggingNoCompact=1",
		"MallocStackLoggingDirectory=/tmp/msl",
		"MallocStackLoggingLite=1",
		"HOME=/home/u",
		// Not a MallocStackLogging* variable: user setting, kept.
		"MallocNanoZone=0",
	}

	out := FilterEnv(in, "")

	for _, kv := range out {
		assert.False(t, strings.HasPrefix(kv, "MallocStackLogging"), "MallocStackLogging* leaked into child env: %s", kv)
	}
	assert.Contains(t, out, "PATH=/usr/bin")
	assert.Contains(t, out, "HOME=/home/u")
	assert.Contains(t, out, "MallocNanoZone=0")
}

// The self re-exec child is a fork of agent-deck too, so it gets the same
// treatment.
func TestSelfReexecFilter_StripsMallocStackLogging(t *testing.T) {
	out := SelfReexecFilter([]string{"MallocStackLogging=lite", "PATH=/bin"})
	assert.Equal(t, []string{"PATH=/bin"}, out)
}

// Most of agent-deck's children (every tmux poll, the tmux server and so every
// pane) inherit the process environment as is (exec.Cmd.Env == nil), so the
// variables must be removed from the process environment at startup.
func TestScrubMallocDebugEnv_UnsetsProcessEnv(t *testing.T) {
	vars := []string{
		"MallocStackLogging",
		"MallocStackLoggingNoCompact",
		"MallocStackLoggingDirectory",
		"MallocStackLoggingLite",
	}
	for _, v := range vars {
		t.Setenv(v, "1")
	}
	t.Setenv("MallocNanoZone", "0")
	t.Setenv("PATH_KEEP_3412", "yes")

	ScrubMallocDebugEnv()

	for _, v := range vars {
		_, ok := os.LookupEnv(v)
		assert.False(t, ok, "%s still set after ScrubMallocDebugEnv", v)
	}
	assert.Equal(t, "0", os.Getenv("MallocNanoZone"))
	assert.Equal(t, "yes", os.Getenv("PATH_KEEP_3412"))
}
