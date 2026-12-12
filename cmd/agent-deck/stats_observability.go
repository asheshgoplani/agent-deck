package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/retention"
	"github.com/asheshgoplani/agent-deck/internal/obs/security"
	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/trace"
)

// securityDigestKeyName is the option-value digest key of the security
// probes, under <profile>/obs/ (0700 dir, 0600 file). It must stay out of
// trace.db and any snapshot (see security.LoadOrCreateDigestKey).
const securityDigestKeyName = "security-digest.key"

// probeSecurity runs the host security probes once and stores their result
// in the profile's trace.db (created or migrated to schema v2 as needed).
// It is `agent-deck stats security`'s only write; every other stats path
// reads what it stored.
func probeSecurity(ctx context.Context, profile string, now time.Time) (*stats.LiveSecurity, error) {
	resolved, err := session.ResolveProfileForStorage(profile)
	if err != nil {
		return nil, fmt.Errorf("resolving profile: %w", err)
	}
	if resolved == "" {
		resolved = session.DefaultProfile
	}
	profileDir, err := session.GetProfileDir(resolved)
	if err != nil {
		return nil, fmt.Errorf("resolving the data dir of profile %q: %w", resolved, err)
	}
	st, err := trace.Open(trace.DBPath(profileDir))
	if err != nil {
		return nil, fmt.Errorf("opening trace.db of profile %q: %w", resolved, err)
	}
	defer st.Close()

	env := security.Env{Now: func() time.Time { return now }}
	if home, err := os.UserHomeDir(); err == nil {
		env.Home = home
	}
	if dir, err := session.GetAgentDeckDir(); err == nil {
		env.ConfigDirs = append(env.ConfigDirs, dir)
	}
	if cfgPath, err := session.GetUserConfigPath(); err == nil {
		env.ConfigDirs = append(env.ConfigDirs, filepath.Dir(cfgPath))
	}
	obsDir := filepath.Join(profileDir, "obs")
	if err := ensureObsDir(obsDir); err != nil {
		return nil, err
	}
	// Without the key option values are not compared; the probe says so in
	// its status and still lists every key.
	if key, err := security.LoadOrCreateDigestKey(filepath.Join(obsDir, securityDigestKeyName)); err == nil {
		env.DigestKey = key
	}
	if since, err := security.LastRunAt(ctx, st.DB()); err == nil {
		env.Since = since
	}
	rep := security.Collect(ctx, env)
	fresh, err := security.StoreRun(ctx, st.DB(), now, rep)
	if err != nil {
		return nil, fmt.Errorf("storing security signals: %w", err)
	}
	return &stats.LiveSecurity{Fresh: fresh, Probes: rep.Probes, FailedLogins: rep.FailedLogins}, nil
}

// ensureObsDir creates dir 0700, and tightens it to 0700 when it
// already exists wider. A symlink or a non-directory there is refused.
func ensureObsDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", dir, err)
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("checking %s: %w", dir, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if fi.Mode().Perm() != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("tightening %s: %w", dir, err)
		}
	}
	return nil
}

// observabilityRetentionPolicy maps [observability] onto the retention
// windows (0 days: that prune is off). A day count above 100 years is
// clamped to it: a larger one would overflow time.Duration.
func observabilityRetentionPolicy(o session.ObservabilitySettings) retention.Policy {
	days := func(n int) time.Duration {
		if n > stats.MaxSinceDays {
			n = stats.MaxSinceDays
		}
		return time.Duration(n) * 24 * time.Hour
	}
	return retention.Policy{
		StatusHistory: days(o.GetStatusHistoryDays()),
		Security:      days(o.GetSecurityDays()),
		Links:         days(o.GetLinksDays()),
		Trace:         days(o.GetTraceDays()),
	}
}

// pruneObservability is the startup retention run, next to the cost purge:
// status history in state, and security signals, links, errors and trace
// spans/events in profileDir's trace.db when that exists (it is never
// created here).
func pruneObservability(state *statedb.StateDB, profileDir string, o session.ObservabilitySettings, now time.Time) (retention.Result, error) {
	targets := retention.Targets{}
	if state != nil {
		targets.State = state
	}
	if profileDir != "" {
		path := trace.DBPath(profileDir)
		if _, err := os.Stat(path); err == nil {
			st, err := trace.Open(path)
			if err != nil {
				return retention.Result{}, fmt.Errorf("opening %s: %w", path, err)
			}
			defer st.Close()
			targets.Trace = st
		} else if !errors.Is(err, os.ErrNotExist) {
			return retention.Result{}, fmt.Errorf("checking %s: %w", path, err)
		}
	}
	return retention.Run(context.Background(), targets, observabilityRetentionPolicy(o), now)
}
