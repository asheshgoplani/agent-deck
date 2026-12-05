package security

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"time"
)

// probeTimeout bounds one probe command.
const probeTimeout = 5 * time.Second

// ExecRunner runs probe commands on the host with a minimal environment
// (PATH, TZ and LC_ALL=C only): the probes are read-only system tools, and
// nothing from the caller's environment needs to reach them.
type ExecRunner struct{}

// Run runs name with args and returns stdout. Stderr is discarded so it can
// never reach a signal or log line.
func (ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // G204: fixed probe names (last, journalctl, lsof) chosen by this package
	env := []string{"LC_ALL=C", "PATH=" + os.Getenv("PATH")}
	if tz, ok := os.LookupEnv("TZ"); ok {
		env = append(env, "TZ="+tz)
	}
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("running %s: %w", name, err)
	}
	return out, nil
}
