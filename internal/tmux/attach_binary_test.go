//go:build !windows

package tmux

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeTmuxStub writes an executable "tmux" in a fresh directory whose body
// is script (a /bin/sh script without the #! line).
func writeTmuxStub(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tmux")
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755)) // #nosec G306 -- test stub must be executable
	return path
}

var attachArgv = []string{"-L", "s3634", "attach-session", "-t", "x"}

// TestAttachArgsForBinary_ProbesThatExecutable: the -N gate reads the version
// of the executable the caller launches (#3634), not the host's tmux or a
// socket's configured binary. Each half fails on one kind of host when the
// gate reads anything else.
func TestAttachArgsForBinary_ProbesThatExecutable(t *testing.T) {
	for version, wantN := range map[string]bool{"3.1c": false, "3.8a": true} {
		exe := fakeTmuxBinary(t, version)
		got := AttachArgsForBinary(exe, attachArgv...)
		assert.Equal(t, wantN, slices.Contains(got, "-N"), "tmux %s: attach argv %q", version, got)
	}
}

// TestAttachArgsForBinary_ConcurrentCallersShareOneProbe: callers racing on
// the same executable run `-V` once, and the result is cached by path.
func TestAttachArgsForBinary_ConcurrentCallersShareOneProbe(t *testing.T) {
	count := filepath.Join(t.TempDir(), "count")
	exe := writeTmuxStub(t, "echo probe >> '"+count+"'\nsleep 0.3\necho 'tmux 3.8a'")
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			assert.Contains(t, AttachArgsForBinary(exe, attachArgv...), "-N")
		}()
	}
	wg.Wait()
	assert.Contains(t, AttachArgsForBinary(exe, attachArgv...), "-N")
	raw, _ := os.ReadFile(count)
	assert.Equal(t, 1, strings.Count(string(raw), "probe"), "-V probes run: %q", raw)
}

// TestAttachArgsForBinary_HungProbeIsBounded: a `-V` that never answers
// (a wedged binary, a stalled filesystem) gives up within the probe budget
// and reads as unknown (no -N), instead of hanging the attach.
func TestAttachArgsForBinary_HungProbeIsBounded(t *testing.T) {
	exe := writeTmuxStub(t, "sleep 20\necho 'tmux 3.8a'")
	start := time.Now()
	got := AttachArgsForBinary(exe, attachArgv...)
	assert.Less(t, time.Since(start), 4*time.Second, "probe of a hung tmux -V was not bounded")
	assert.Contains(t, got, "-N", "a -V that timed out (busy host) must not lead to an unguarded attach")
}

// TestSocketTmuxVersionString_SlowProbeDoesNotBlockOtherSockets: one
// configured binary whose `-V` hangs must not stall the version probe of
// every other socket (the cache mutex is not held across the probe), and is
// itself bounded.
func TestSocketTmuxVersionString_SlowProbeDoesNotBlockOtherSockets(t *testing.T) {
	setSocketBinariesForTest(t, map[string]string{
		"slow3634": writeTmuxStub(t, "sleep 20\necho 'tmux 3.8a'"),
		"fast3634": fakeTmuxBinary(t, "3.6a"),
	})
	slowDone := make(chan time.Duration, 1)
	go func() {
		start := time.Now()
		_ = socketTmuxVersionString("slow3634")
		slowDone <- time.Since(start)
	}()
	time.Sleep(200 * time.Millisecond) // let the slow probe take the cache first
	start := time.Now()
	assert.Equal(t, "3.6a", socketTmuxVersionString("fast3634"))
	assert.Less(t, time.Since(start), time.Second, "fast socket waited on another socket's probe")
	select {
	case d := <-slowDone:
		assert.Less(t, d, 4*time.Second, "slow probe was not bounded")
	case <-time.After(25 * time.Second):
		t.Fatal("slow probe never returned")
	}
}

// TestAttachArgsForBinary_FailedProbeRetriedSoon: a `-V` that failed once
// (a transient error) is remembered only briefly, so a tmux that supports
// -N regains it within a few seconds instead of attaching unguarded for
// half a minute (#3634 confirm review).
func TestAttachArgsForBinary_FailedProbeRetriedSoon(t *testing.T) {
	flag := filepath.Join(t.TempDir(), "failed-once")
	exe := writeTmuxStub(t, "if [ ! -e '"+flag+"' ]; then : > '"+flag+"'; exit 1; fi\necho 'tmux 3.8a'")
	assert.NotContains(t, AttachArgsForBinary(exe, attachArgv...), "-N", "the failed first probe reads as unknown")
	time.Sleep(executableVersionFailureRetryForTest)
	assert.Contains(t, AttachArgsForBinary(exe, attachArgv...), "-N",
		"a failed -V probe still cached after %s: tmux 3.8a attaches without -N", executableVersionFailureRetryForTest)
}

// executableVersionFailureRetryForTest is how soon a failed probe must be
// retried.
const executableVersionFailureRetryForTest = 2500 * time.Millisecond

func TestHostAttachVersionProbe(t *testing.T) {
	setSocketBinariesForTest(t, nil)
	check := func(t *testing.T, want bool) {
		t.Helper()
		for _, flag := range []string{"-C", "-u"} {
			args := tmuxArgs("", flag, "attach-session", "-t", "work")
			assert.Equal(t, want, slices.Contains(args, "-N"), "host attach %q", args)
		}
	}
	t.Run("retry", func(t *testing.T) {
		flag := filepath.Join(t.TempDir(), "failed-once")
		exe := writeTmuxStub(t, "if [ ! -e '"+flag+"' ]; then : > '"+flag+"'; exit 1; fi\necho 'tmux 3.8a'")
		t.Setenv("PATH", filepath.Dir(exe)+":"+os.Getenv("PATH"))
		check(t, false)
		require.FileExists(t, flag)
		time.Sleep(executableVersionFailureRetryForTest)
		check(t, true)
	})
	t.Run("slow", func(t *testing.T) {
		flag := filepath.Join(t.TempDir(), "started")
		exe := writeTmuxStub(t, ": > '"+flag+"'\nexec sleep 6")
		t.Setenv("PATH", filepath.Dir(exe)+":"+os.Getenv("PATH"))
		start := time.Now()
		check(t, true)
		assert.Less(t, time.Since(start), 4*time.Second)
		assert.False(t, noStartServerSupported(""), "a timeout must not put -N on a new-session: an old tmux would fail the start")
		require.FileExists(t, flag)
	})
	t.Run("old", func(t *testing.T) {
		t.Setenv("PATH", filepath.Dir(fakeTmuxBinary(t, "3.1c")))
		check(t, false)
	})
}

// TestAttachArgsForBinary_UpgradeInPlace: a tmux replaced at the same path is
// probed again, so its attaches carry -N without a restart of agent-deck.
func TestAttachArgsForBinary_UpgradeInPlace(t *testing.T) {
	exe := writeTmuxStub(t, "echo 'tmux 3.1c'")
	assert.NotContains(t, AttachArgsForBinary(exe, attachArgv...), "-N")
	newer := writeTmuxStub(t, "echo 'tmux 3.8a' # replaced in place")
	require.NoError(t, os.Rename(newer, exe))
	assert.Contains(t, AttachArgsForBinary(exe, attachArgv...), "-N", "the version of the replaced tmux was kept")
}
