package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/telemetry"
	"github.com/asheshgoplani/agent-deck/internal/update"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// useTempInstallLog points appendInstallLogLine at a file under t.TempDir.
func useTempInstallLog(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "logs", "auto-update.log")
	prev := installLogPath
	installLogPath = func() (string, error) { return path, nil }
	t.Cleanup(func() { installLogPath = prev })
	return path
}

func readInstallLog(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n")
}

// Every install path writes one line naming the path that replaced the
// binary. A Mac CLI swapped at 00:27:35 on 2026-10-19 left no line in
// auto-update.log because only the launchd timer's output went there.
func TestRecordUpdateAttempt_WritesOneInstallLogLine(t *testing.T) {
	path := useTempInstallLog(t)

	require.NoError(t, recordUpdateAttempt("1.16.29", "1.16.30", telemetry.UpdateManual, "manual", func() error { return nil }))
	boom := errors.New("download\nfailed")
	require.ErrorIs(t, recordUpdateAttempt("1.16.29", "1.16.30", telemetry.UpdateManual, "manual-version", func() error { return boom }), boom)

	lines := readInstallLog(t, path)
	require.Len(t, lines, 2)
	assert.Contains(t, lines[0], " install 1.16.29 -> 1.16.30 ok source=manual pid=")
	assert.Contains(t, lines[1], " install 1.16.29 -> 1.16.30 failed: download failed source=manual-version pid=")

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

// The unattended path (timer, web daemon, TUI auto install, nudge) names
// its trigger.
func TestRunUnattendedUpdate_InstallLogNamesTrigger(t *testing.T) {
	for _, trigger := range []string{"timer", "web", "tui", "nudge"} {
		t.Run(trigger, func(t *testing.T) {
			path := useTempInstallLog(t)
			h := newUnattendedHarness(t, availableInfo())
			h.deps.trigger = trigger
			require.Equal(t, exitUpdateOK, runUnattendedUpdate(h.deps))

			lines := readInstallLog(t, path)
			require.Len(t, lines, 1)
			assert.Contains(t, lines[0], " install 1.16.5 -> 1.17.0 ok source="+trigger+" ")
		})
	}
}

func TestAppendInstallLogLine_Format(t *testing.T) {
	path := useTempInstallLog(t)
	t.Setenv("XPC_SERVICE_NAME", "com.example.agent")
	at := time.Date(2026, 10, 19, 0, 27, 35, 0, time.FixedZone("CEST", 2*3600))
	appendInstallLogLine(at, "1.16.29", "1.16.30", "web", nil)

	lines := readInstallLog(t, path)
	require.Len(t, lines, 1)
	assert.True(t, strings.HasPrefix(lines[0], "2026-10-19T00:27:35+02:00 install 1.16.29 -> 1.16.30 ok source=web pid="), lines[0])
	assert.True(t, strings.HasSuffix(lines[0], " service=com.example.agent"), lines[0])
}

// A failed append is reported, not dropped: writeInstallLogLine returns the
// write or close error (the caller logs it and never fails the install).
func TestWriteInstallLogLineReportsWriteFailure(t *testing.T) {
	if _, err := os.Stat("/dev/full"); err != nil {
		t.Skip("/dev/full not available")
	}
	err := writeInstallLogLine("/dev/full", "install 1.0.0 -> 1.0.1 ok source=test")
	assert.Error(t, err, "a write to a full device must be reported")
}

// A good append succeeds and writes exactly the line.
func TestWriteInstallLogLineAppends(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auto-update.log")
	assert.NoError(t, writeInstallLogLine(path, "first"))
	assert.NoError(t, writeInstallLogLine(path, "second"))
	data, err := os.ReadFile(path)
	assert.NoError(t, err)
	assert.Equal(t, "first\nsecond\n", string(data))
}

// useInstallFlip replaces captureInstallFlip with a fake the test feeds:
// the returned flipped records a flip as installSelfUpdateBinary would, and
// the capture around the install reports only a flip made during it.
func useInstallFlip(t *testing.T) (flipped func(update.InstallFlip)) {
	t.Helper()
	var active *update.InstallFlip
	prev := captureInstallFlip
	captureInstallFlip = func(install func() error) (update.InstallFlip, bool, error) {
		var f update.InstallFlip
		active = &f
		defer func() { active = nil }()
		err := install()
		return f, f.Path != "", err
	}
	t.Cleanup(func() { captureInstallFlip = prev })
	return func(f update.InstallFlip) {
		if active != nil {
			*active = f
		}
	}
}

// The install line names the path the new binary was renamed onto and is
// stamped with the flip time, so the update log says when and where a Mac
// CLI was replaced instead of leaving it to the binary's mtime.
func TestRecordUpdateAttempt_InstallLogNamesFlipPathAndTime(t *testing.T) {
	path := useTempInstallLog(t)
	t.Setenv("XPC_SERVICE_NAME", "")
	flipped := useInstallFlip(t)
	flipAt := time.Date(2026, 11, 29, 3, 14, 15, 0, time.FixedZone("CET", 3600))

	require.NoError(t, recordUpdateAttempt("1.16.29", "1.16.30", telemetry.UpdateTimer, "timer", func() error {
		flipped(update.InstallFlip{Path: "/Users/me/.local/bin/agent-deck", At: flipAt})
		return nil
	}))

	lines := readInstallLog(t, path)
	require.Len(t, lines, 1)
	assert.True(t, strings.HasPrefix(lines[0], "2026-11-29T03:14:15+01:00 install 1.16.29 -> 1.16.30 ok source=timer pid="), lines[0])
	assert.True(t, strings.HasSuffix(lines[0], " path=/Users/me/.local/bin/agent-deck"), lines[0])
}

// A path with spaces (~/Library/Application Support/...) stays one field.
func TestRecordUpdateAttempt_QuotesPathWithSpaces(t *testing.T) {
	path := useTempInstallLog(t)
	t.Setenv("XPC_SERVICE_NAME", "")
	flipped := useInstallFlip(t)

	require.NoError(t, recordUpdateAttempt("1.0.0", "1.0.1", telemetry.UpdateManual, "manual", func() error {
		flipped(update.InstallFlip{Path: "/Users/me/Application Support/agent-deck", At: time.Now()})
		return nil
	}))

	lines := readInstallLog(t, path)
	require.Len(t, lines, 1)
	assert.True(t, strings.HasSuffix(lines[0], ` path="/Users/me/Application Support/agent-deck"`), lines[0])
}

// An install that never flipped (failed, or a Homebrew upgrade) writes no
// path, and a flip made outside the attempt is not reused.
func TestRecordUpdateAttempt_NoFlipNoPath(t *testing.T) {
	path := useTempInstallLog(t)
	t.Setenv("XPC_SERVICE_NAME", "")
	flipped := useInstallFlip(t)
	flipped(update.InstallFlip{Path: "/stale/agent-deck", At: time.Now()})

	boom := errors.New("boom")
	require.ErrorIs(t, recordUpdateAttempt("1.0.0", "1.0.1", telemetry.UpdateManual, "manual", func() error { return boom }), boom)

	lines := readInstallLog(t, path)
	require.Len(t, lines, 1)
	assert.NotContains(t, lines[0], "path=", lines[0])
}

// The real capture is wired in: with no fake, recordUpdateAttempt runs the
// install through update.CaptureInstallFlip (a capture holds the attempt
// lock, so a second capture from inside install cannot start).
func TestRecordUpdateAttempt_UsesRealCapture(t *testing.T) {
	path := useTempInstallLog(t)
	t.Setenv("XPC_SERVICE_NAME", "")

	nested := make(chan error, 1)
	require.NoError(t, recordUpdateAttempt("1.0.0", "1.0.1", telemetry.UpdateManual, "manual", func() error {
		go func() {
			_, _, err := update.CaptureInstallFlip(func() error { return nil })
			nested <- err
		}()
		select {
		case <-nested:
			return errors.New("a second capture ran while this attempt was running")
		case <-time.After(100 * time.Millisecond):
			return nil
		}
	}))
	select {
	case err := <-nested:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the waiting capture never ran after the attempt returned")
	}

	lines := readInstallLog(t, path)
	require.Len(t, lines, 1)
	assert.NotContains(t, lines[0], "path=", lines[0])
}
