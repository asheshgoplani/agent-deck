package main

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/asheshgoplani/agent-deck/internal/childenv"
)

// Issue #3412: most of agent-deck's children (every tmux poll, the tmux
// server and so every pane) inherit the process environment as is
// (exec.Cmd.Env == nil), so the MallocStackLogging* variables must be removed
// from the process environment at startup. main calls
// childenv.ScrubMallocDebugEnv first thing for that.
func TestStartupScrubMallocDebugEnv_UnsetsProcessEnv(t *testing.T) {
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

	childenv.ScrubMallocDebugEnv()

	for _, v := range vars {
		_, ok := os.LookupEnv(v)
		assert.False(t, ok, "%s still set after ScrubMallocDebugEnv", v)
	}
	assert.Equal(t, "0", os.Getenv("MallocNanoZone"))
	assert.Equal(t, "yes", os.Getenv("PATH_KEEP_3412"))
}
