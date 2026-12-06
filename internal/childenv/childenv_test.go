package childenv

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Issue #1163: the filter must strip every TELEGRAM_* var and any inherited
// CLAUDE_CONFIG_DIR, pin the child's own config dir, and pass everything else
// through untouched.
func TestFilterEnv_StripsTelegramAndCCD(t *testing.T) {
	in := []string{
		"PATH=/usr/bin",
		"CLAUDE_CONFIG_DIR=/parent/scratch",
		"TELEGRAM_STATE_DIR=/parent/tg",
		"TELEGRAM_BOT_TOKEN=secret",
		"HOME=/home/u",
	}

	out := FilterEnv(in, "/child/scratch")

	joined := strings.Join(out, "\n")
	assert.NotContains(t, joined, "TELEGRAM_")
	assert.NotContains(t, out, "CLAUDE_CONFIG_DIR=/parent/scratch")
	assert.Contains(t, out, "CLAUDE_CONFIG_DIR=/child/scratch")
	assert.Contains(t, out, "PATH=/usr/bin")
	assert.Contains(t, out, "HOME=/home/u")
}

// Empty childConfigDir drops the inherited CCD without re-adding one.
func TestFilterEnv_EmptyChildDir(t *testing.T) {
	out := FilterEnv([]string{"CLAUDE_CONFIG_DIR=/parent", "PATH=/bin"}, "")
	for _, kv := range out {
		assert.False(t, strings.HasPrefix(kv, "CLAUDE_CONFIG_DIR="))
	}
	assert.Contains(t, out, "PATH=/bin")
}

// The input slice must not be mutated (callers reuse os.Environ()).
func TestFilterEnv_DoesNotMutateInput(t *testing.T) {
	in := []string{"TELEGRAM_X=1", "PATH=/bin"}
	_ = FilterEnv(in, "/child")
	assert.Equal(t, []string{"TELEGRAM_X=1", "PATH=/bin"}, in)
}

// Issue #2683: a tmux server or worker started from inside a Claude Code
// background job must not hand that job's CLAUDE_JOB_DIR to its children, or
// every pane's hooks would look like they came from a background worker.
func TestFilterEnv_StripsClaudeJobDir(t *testing.T) {
	out := FilterEnv([]string{"CLAUDE_JOB_DIR=/home/u/.claude/jobs/abc", "PATH=/bin"}, "")
	for _, kv := range out {
		assert.False(t, strings.HasPrefix(kv, "CLAUDE_JOB_DIR="), "CLAUDE_JOB_DIR leaked: %s", kv)
	}
	assert.Contains(t, out, "PATH=/bin")
}

func TestWithoutClaudeJobDir(t *testing.T) {
	t.Setenv("CLAUDE_JOB_DIR", "")
	require.NoError(t, os.Unsetenv("CLAUDE_JOB_DIR"))
	assert.Nil(t, WithoutClaudeJobDir(), "absent var: inherit unchanged")

	t.Setenv("CLAUDE_JOB_DIR", "/home/u/.claude/jobs/abc")
	t.Setenv("TELEGRAM_KEEP", "1")
	out := WithoutClaudeJobDir()
	require.NotNil(t, out)
	for _, kv := range out {
		assert.False(t, strings.HasPrefix(kv, "CLAUDE_JOB_DIR="), "CLAUDE_JOB_DIR leaked: %s", kv)
	}
	assert.Contains(t, out, "TELEGRAM_KEEP=1", "tmux env keeps every other var")
}

// #2897: the detached self re-exec keeps the caller's env (it finishes the
// caller's own command) minus the bg job marker and the named variables.
func TestSelfReexecFilter(t *testing.T) {
	in := []string{"PATH=/bin", "CLAUDE_CONFIG_DIR=/c", "TELEGRAM_X=1", "CLAUDE_JOB_DIR=/j", "AGENTDECK_INSTANCE_ID=abc", "AGENTDECK_INSTANCE_IDX=keep"}
	got := SelfReexecFilter(in, "AGENTDECK_INSTANCE_ID")
	want := []string{"PATH=/bin", "CLAUDE_CONFIG_DIR=/c", "TELEGRAM_X=1", "AGENTDECK_INSTANCE_IDX=keep"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("SelfReexecFilter = %q, want %q", got, want)
	}
	if len(in) != 6 || in[3] != "CLAUDE_JOB_DIR=/j" {
		t.Fatalf("input mutated: %q", in)
	}
}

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

// libmalloc reads MallocStackLogging* by exact name and macOS env names are
// case-sensitive, so only the exact-case names turn stack logging on. Other
// spellings belong to other programs and pass through (#3412 review).
func TestFilterEnv_MallocStackLoggingMatchIsCaseSensitive(t *testing.T) {
	in := []string{"mallocstacklogging=1", "MALLOCSTACKLOGGING=1", "MallocStackLogging=1"}
	out := FilterEnv(in, "")
	assert.Equal(t, []string{"mallocstacklogging=1", "MALLOCSTACKLOGGING=1"}, out)
}
