package security

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// probeTimeout bounds one probe command.
const probeTimeout = 5 * time.Second

// maxProbeOutput bounds the stdout kept from one probe command.
const maxProbeOutput = 32 << 20

// errProbeOutputTooLarge reports a probe command whose stdout passed the
// limit: its output is not used, so the probe fails rather than returning
// a cut list as complete.
var errProbeOutputTooLarge = errors.New("probe output too large")

// probeSearchPath is the only place probe commands are looked up, and the
// PATH they run with. The caller's PATH is never used, so a shadow last,
// journalctl or lsof earlier in it cannot run with the collector's
// privileges.
const probeSearchPath = "/usr/bin:/bin:/usr/sbin:/sbin"

// errProbeNotFound reports a probe name not found in probeSearchPath.
var errProbeNotFound = errors.New("probe command not found in the system directories")

// lookProbe resolves a bare command name in probeSearchPath only. A name
// with a slash is refused: probes are names, never paths.
func lookProbe(name string) (string, error) {
	if name == "" || strings.ContainsRune(name, '/') {
		return "", errProbeNotFound
	}
	for _, dir := range filepath.SplitList(probeSearchPath) {
		p := filepath.Join(dir, name)
		fi, err := os.Stat(p)
		if err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0 {
			return p, nil
		}
	}
	return "", errProbeNotFound
}

// ExecRunner runs probe commands on the host with a minimal environment
// (a fixed PATH, TZ=UTC and LC_ALL=C only): the probes are read-only system
// tools looked up only in probeSearchPath, and nothing from the caller's
// environment needs to reach them.
type ExecRunner struct {
	// MaxOutput bounds the stdout kept, in bytes; 0 means maxProbeOutput.
	MaxOutput int
}

// cappedBuffer keeps at most max bytes and fails the write past that, so
// the command gets a broken pipe and stops.
type cappedBuffer struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.buf.Len()+len(p) > c.max {
		c.over = true
		return 0, errProbeOutputTooLarge
	}
	return c.buf.Write(p)
}

// Run runs name with args and returns stdout, at most MaxOutput bytes
// (more is an error). Stderr is discarded so it can never reach a signal
// or log line.
func (r ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	path, err := lookProbe(name)
	if err != nil {
		return nil, fmt.Errorf("running %s: %w", name, err)
	}
	cmd := exec.CommandContext(ctx, path, args...) //nolint:gosec // G204: fixed probe names (last, journalctl, lsof) chosen by this package, resolved in probeSearchPath only
	cmd.Env = probeEnv()
	// After the timeout kills the probe, stop waiting for a child that
	// still holds stdout open: the timeout bounds Run, not only the probe.
	cmd.WaitDelay = probeWaitDelay
	limit := r.MaxOutput
	if limit <= 0 {
		limit = maxProbeOutput
	}
	out := &cappedBuffer{max: limit}
	cmd.Stdout = out
	err = cmd.Run()
	if out.over {
		return nil, fmt.Errorf("running %s: %w", name, errProbeOutputTooLarge)
	}
	if err != nil {
		return nil, fmt.Errorf("running %s: %w", name, err)
	}
	return out.buf.Bytes(), nil
}

// probeEnv is the whole environment of a probe command. TZ is always UTC,
// never the caller's: `last` prints local wall-clock times with no zone,
// which read back in another zone (a DST fall-back hour, or a POSIX TZ
// string Go cannot load and silently treats as UTC) shift by hours and drop
// logins as older than the previous run. Parsed in UTC (Env.location) they
// are exact; journalctl's short-iso times carry their offset either way.
func probeEnv() []string {
	return []string{"LC_ALL=C", "PATH=" + probeSearchPath, "TZ=UTC"}
}

// probeWaitDelay bounds the wait for a killed probe's leftover children.
const probeWaitDelay = time.Second
