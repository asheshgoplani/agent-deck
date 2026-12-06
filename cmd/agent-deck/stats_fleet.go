package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/obs/fleet"
	"github.com/asheshgoplani/agent-deck/internal/obs/links"
	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/trace"
)

// statsCollectUsage is the whole `agent-deck stats collect --help` text,
// pinned by testdata/goldens/help_stats_collect.golden.
const statsCollectUsage = `Usage: agent-deck stats collect [--print]

One idempotent collector run for this profile, for the fleet view:

  1. probes the host security signals (as "stats security") and stores them
  2. scans the transcripts of live Claude and Codex sessions for PR/issue/
     review links and error kinds (read-only, inside the tool's transcript
     roots)
     (steps 1 and 2 are skipped when there is no trace.db yet and no live
     session has such a transcript, so nothing creates trace.db)
  3. prunes old observability rows ([observability] retention keys)
  4. writes <profile>/obs/snapshot.json (0600, written atomically): the
     agent-deck.snapshot/v1 record, numbers and metadata only

The snapshot never carries prompt text, transcript lines or paths, file
contents, env values or key material, and never a title, "working on",
description, group, branch or substate. Project paths are reduced to
"~/<last two segments>" under your home and "(outside-home)" elsewhere.
Every field is checked against a strict allow-list before the file is
written. No network: an ops collector copies the file off the box.

Flags:
  --print   also write the snapshot JSON to stdout (nothing else on stdout)

Run it from a timer every 10 minutes: docs/reference/obs-fleet.md.
`

var statsLog = logging.ForComponent(logging.CompStatus)

// snapshotFileName is the snapshot under <profile>/obs/.
const snapshotFileName = "snapshot.json"

// fleetDirName is the directory under <profile>/obs/ the ops collector
// fills with one <box>.json per box.
const fleetDirName = "fleet"

func handleStatsCollect(profile string, args []string) {
	if len(args) > 0 && args[0] == "help" {
		fmt.Print(statsCollectUsage)
		return
	}
	fs := flag.NewFlagSet("stats collect", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprint(fs.Output(), statsCollectUsage) }
	printSnap := fs.Bool("print", false, "also write the snapshot JSON to stdout")
	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(2)
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "Error: stats collect takes no arguments, got %q\n", fs.Arg(0))
		exitCLI(2)
	}
	snap, path, err := runStatsCollect(context.Background(), profile, time.Now())
	if err != nil {
		// A fixed reason only: an error string can carry local paths, and
		// stderr of a forced-command pull leaves the box.
		reason := collectFailReason(err)
		statsLog.Warn("stats_collect_failed", slog.String("reason", reason))
		fmt.Fprintf(os.Stderr, "Error: stats collect failed (%s)\n", reason)
		exitCLI(1)
	}
	if *printSnap {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(snap); err != nil {
			fmt.Fprintf(os.Stderr, "Error: stats collect failed (%s)\n", fleet.ReasonWriteFailed)
			exitCLI(1)
		}
	} else {
		c := snap.Collect
		fmt.Printf("wrote %s: %d sessions, %d transcripts scanned, %d rows pruned, %d ms\n",
			path, snap.Totals.Sessions, c.TranscriptsScanned, c.Pruned, c.DurationMS)
	}
	for _, p := range snap.Collect.Problems {
		fmt.Fprintf(os.Stderr, "Warning: the %s step of stats collect failed; the snapshot was still written\n", p)
	}
}

// resolveStatsProfileDir resolves the profile (never a raw -p string) and
// returns its name and data dir.
func resolveStatsProfileDir(profile string) (string, string, error) {
	resolved, err := session.ResolveProfileForStorage(profile)
	if err != nil {
		return "", "", fmt.Errorf("resolving profile: %w", err)
	}
	if resolved == "" {
		resolved = session.DefaultProfile
	}
	dir, err := session.GetProfileDir(resolved)
	if err != nil {
		return "", "", fmt.Errorf("resolving the data dir of profile %q: %w", resolved, err)
	}
	return resolved, dir, nil
}

// runStatsCollect is one collector run: security probes, link and error
// scan of live sessions, retention prune, then the snapshot. A failed probe,
// scan or prune is recorded as a problem step and the snapshot is still
// written; only resolving the profile, building the record or writing the
// file fails the run.
func runStatsCollect(ctx context.Context, profile string, now time.Time) (*fleet.Snapshot, string, error) {
	start := time.Now()
	resolved, profileDir, err := resolveStatsProfileDir(profile)
	if err != nil {
		return nil, "", err
	}
	var obs session.ObservabilitySettings
	if cfg, _ := session.LoadUserConfig(); cfg != nil {
		obs = cfg.Observability
	}
	run := &fleet.CollectRun{}

	storage, err := session.NewStorageWithProfile(resolved)
	if err != nil {
		return nil, "", fmt.Errorf("opening sessions of profile %q: %w", resolved, err)
	}
	defer storage.Close()

	// The sessions the link scanner supports, picked before trace.db is
	// touched. With no trace.db yet and none of them, nothing here may
	// create it: the security probe (which stores into it) and the scan
	// are skipped. If the sessions cannot be loaded, which sessions qualify
	// is unknown: the probe still runs (as stats security would) and the
	// links step is reported as failed.
	targets, loadErr := sessionLinkTargets(storage)
	_, statErr := os.Lstat(trace.DBPath(profileDir))
	haveTraceDB := statErr == nil
	if !haveTraceDB && len(targets) == 0 && loadErr == nil {
		statsLog.Info("stats_collect_no_trace_db", slog.String("reason", "no supported transcript"))
	} else {
		if _, err := probeSecurity(ctx, profile, now); err != nil {
			statsLog.Warn("stats_collect_step_failed", slog.String("step", "security"))
			run.Problems = append(run.Problems, "security")
		} else {
			run.SecurityProbed = true
		}
	}

	if loadErr != nil {
		statsLog.Warn("stats_collect_step_failed", slog.String("step", "links"))
		run.Problems = append(run.Problems, "links")
	} else {
		scanned, scanErrs, err := scanLinkTargets(ctx, targets, profileDir)
		run.TranscriptsScanned, run.ScanErrors = scanned, scanErrs
		if err != nil {
			statsLog.Warn("stats_collect_step_failed", slog.String("step", "links"))
			run.Problems = append(run.Problems, "links")
		}
	}

	res, err := pruneObservability(storage.GetDB(), profileDir, obs, now)
	run.Pruned = res.StatusHistory + res.Security + res.Links + res.TraceSpans + res.TraceEvents + res.Traces
	if err != nil {
		statsLog.Warn("stats_collect_step_failed", slog.String("step", "retention"))
		run.Problems = append(run.Problems, "retention")
	}

	snap, err := localSnapshot(ctx, profile, now)
	if err != nil {
		return nil, "", err
	}
	run.DurationMS = time.Since(start).Milliseconds()
	snap.Collect = run
	path := filepath.Join(profileDir, "obs", snapshotFileName)
	if err := fleet.WriteSnapshot(path, snap); err != nil {
		return nil, "", fmt.Errorf("%w: %w", errCollectWrite, err)
	}
	return snap, path, nil
}

// localSnapshot builds this profile's stats record read-only and reduces it
// to the allow-listed snapshot.
func localSnapshot(ctx context.Context, profile string, now time.Time) (*fleet.Snapshot, error) {
	report, err := buildStatsReport(ctx, profile, stats.Filter{}, now, nil)
	if err != nil {
		return nil, err
	}
	// A host name ParseSnapshot would refuse (too long, odd characters)
	// must not make the written snapshot unreadable.
	report.Box = fleet.BoxName(report.Box)
	home, _ := os.UserHomeDir()
	snap := fleet.FromReport(report, fleet.Options{Home: home})
	if err := fleet.Validate(snap); err != nil {
		return nil, err
	}
	return snap, nil
}

// listedTranscriptPaths finds the local transcript of each session (a
// variable for tests).
var listedTranscriptPaths = session.ListedTranscriptPaths

// scanSessionLinks scans the transcript of every live (not archived) local
// Claude or Codex session for links and error kinds into trace.db. It
// returns how many transcripts were scanned and how many scans failed.
func scanSessionLinks(ctx context.Context, storage *session.Storage, profileDir string) (int, int, error) {
	targets, err := sessionLinkTargets(storage)
	if err != nil {
		return 0, 0, err
	}
	return scanLinkTargets(ctx, targets, profileDir)
}

// sessionLinkTargets loads the profile's sessions and picks the live ones
// the link scanner supports.
func sessionLinkTargets(storage *session.Storage) ([]linkScanTarget, error) {
	instances, _, err := storage.LoadWithGroups()
	if err != nil {
		return nil, fmt.Errorf("loading sessions: %w", err)
	}
	return liveLinkTargets(instances), nil
}

// linkScanTarget is one live session the link scanner supports, with its
// transcript.
type linkScanTarget struct {
	id, tool, path string
}

// scanLiveSessionLinks scans the live sessions among instances. The
// supported sessions with a transcript are picked first, and trace.db is
// opened (and so created) only when there is at least one.
func scanLiveSessionLinks(ctx context.Context, instances []*session.Instance, profileDir string) (int, int, error) {
	return scanLinkTargets(ctx, liveLinkTargets(instances), profileDir)
}

// liveLinkTargets picks the live (not archived) sessions of a harness the
// link scanner supports that have a transcript path.
func liveLinkTargets(instances []*session.Instance) []linkScanTarget {
	var live []*session.Instance
	for _, inst := range instances {
		if inst != nil && inst.ArchivedAt.IsZero() {
			live = append(live, inst)
		}
	}
	paths := listedTranscriptPaths(live)
	var targets []linkScanTarget
	for _, inst := range live {
		path, ok := paths[inst]
		if !ok || path == "" {
			continue
		}
		tool := ""
		switch {
		case session.IsClaudeCompatible(inst.Tool):
			tool = "claude"
		case session.IsCodexCompatible(inst.Tool):
			tool = "codex"
		}
		if tool == "" || !links.Supported(tool) {
			continue
		}
		targets = append(targets, linkScanTarget{id: inst.ID, tool: tool, path: path})
	}
	return targets
}

// scanLinkTargets scans each target's transcript into trace.db, which it
// opens only when there is a target.
func scanLinkTargets(ctx context.Context, targets []linkScanTarget, profileDir string) (int, int, error) {
	if len(targets) == 0 {
		return 0, 0, nil
	}
	st, err := trace.Open(trace.DBPath(profileDir))
	if err != nil {
		return 0, 0, fmt.Errorf("opening trace.db: %w", err)
	}
	defer st.Close()
	roots := links.TranscriptRoots(session.RecallRoots())
	scanned, failed := 0, 0
	var errs []error
	for _, tg := range targets {
		if _, _, err := links.Scan(ctx, st.DB(), roots, links.Session{ID: tg.id, Tool: tg.tool, TranscriptPath: tg.path}); err != nil {
			failed++
			if len(errs) < 3 {
				errs = append(errs, err)
			}
			continue
		}
		scanned++
	}
	if failed > 0 {
		return scanned, failed, fmt.Errorf("%d transcript scans failed: %w", failed, errors.Join(errs...))
	}
	return scanned, 0, nil
}

// runStatsFleet prints the fleet view: this profile's record, built now and
// read-only, merged with every snapshot in from (default
// <profile>/obs/fleet). It reads local files only: no SSH, no network.
func runStatsFleet(w io.Writer, profile, from string, format stats.Format, now time.Time) error {
	ctx := context.Background()
	resolved, profileDir, err := resolveStatsProfileDir(profile)
	if err != nil {
		return err
	}
	if from == "" {
		from = filepath.Join(profileDir, "obs", fleetDirName)
	}
	// This box's record is built now. If that fails (or the record does
	// not pass the snapshot allow-list), the local box is shown as an
	// error with a fixed reason: a cached snapshot.json never stands in.
	local, localErr := localSnapshot(ctx, profile, now)
	if localErr != nil {
		statsLog.Warn("stats_fleet_local_failed", slog.String("reason", localFailReason(localErr)))
	}
	others, problems, err := fleet.LoadDir(from)
	if err != nil {
		return err
	}
	if localErr != nil {
		// A copy under this box's own name is not this box's record.
		others = fleet.ExceptBox(others, fleet.BoxName(statsBoxName()), resolved)
	}
	v := fleet.Merge(local, others, problems, now, fleet.DefaultStaleAfter)
	if localErr != nil {
		v.AddLocalError(fleet.BoxName(statsBoxName()), resolved, localFailReason(localErr))
	}
	return fleet.Render(w, v, format)
}

// errCollectWrite marks a failure to write the snapshot file.
var errCollectWrite = errors.New("writing the snapshot")

// collectFailReason is the fixed reason a stats collect run failed: the
// allow-list's own reason, write_failed, or local_build_failed for
// everything before the write (profile, sessions, record).
func collectFailReason(err error) string {
	var rej *fleet.RejectError
	switch {
	case errors.As(err, &rej):
		return rej.Reason
	case errors.Is(err, errCollectWrite):
		return fleet.ReasonWriteFailed
	}
	return fleet.ReasonLocalBuildFailed
}

// localFailReason is the fixed reason for a failed local snapshot: the
// allow-list's own reason, or local_build_failed.
func localFailReason(err error) string {
	var rej *fleet.RejectError
	if errors.As(err, &rej) {
		return rej.Reason
	}
	return fleet.ReasonLocalBuildFailed
}
