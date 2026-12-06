package security

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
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

// ExecRunner runs probe commands on the host with a minimal environment
// (PATH, TZ and LC_ALL=C only): the probes are read-only system tools, and
// nothing from the caller's environment needs to reach them.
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
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // G204: fixed probe names (last, journalctl, lsof) chosen by this package
	env := []string{"LC_ALL=C", "PATH=" + os.Getenv("PATH")}
	if tz, ok := os.LookupEnv("TZ"); ok {
		env = append(env, "TZ="+tz)
	}
	cmd.Env = env
	limit := r.MaxOutput
	if limit <= 0 {
		limit = maxProbeOutput
	}
	out := &cappedBuffer{max: limit}
	cmd.Stdout = out
	err := cmd.Run()
	if out.over {
		return nil, fmt.Errorf("running %s: %w", name, errProbeOutputTooLarge)
	}
	if err != nil {
		return nil, fmt.Errorf("running %s: %w", name, err)
	}
	return out.buf.Bytes(), nil
}
