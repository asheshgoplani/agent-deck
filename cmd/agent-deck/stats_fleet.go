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
  3. prunes old observability rows ([observability] retention keys)
  4. writes <profile>/obs/snapshot.json (0600, written atomically): the
     agent-deck.snapshot/v1 record, numbers and metadata only

The snapshot never carries prompt text, transcript lines or paths, file
contents, env values or key material. Project paths are reduced to
"~/<last two segments>". Descriptions and "working on" are never in it;
titles, groups and branches are left out unless [observability]
snapshot_titles = true, and are scrubbed even then. No network: an ops
collector copies the file off the box.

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
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}
	if *printSnap {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(snap); err != nil {
			fmt.Fprintf(os.Stderr, "Error: writing snapshot: %v\n", err)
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

	if _, err := probeSecurity(ctx, profile, now); err != nil {
		statsLog.Warn("stats_collect_security_failed", slog.String("error", err.Error()))
		run.Problems = append(run.Problems, "security")
	} else {
		run.SecurityProbed = true
	}

	storage, err := session.NewStorageWithProfile(resolved)
	if err != nil {
		return nil, "", fmt.Errorf("opening sessions of profile %q: %w", resolved, err)
	}
	defer storage.Close()

	scanned, scanErrs, err := scanSessionLinks(ctx, storage, profileDir)
	run.TranscriptsScanned, run.ScanErrors = scanned, scanErrs
	if err != nil {
		statsLog.Warn("stats_collect_links_failed", slog.String("error", err.Error()))
		run.Problems = append(run.Problems, "links")
	}

	res, err := pruneObservability(storage.GetDB(), profileDir, obs, now)
	run.Pruned = res.StatusHistory + res.Security + res.Links + res.TraceSpans + res.TraceEvents + res.Traces
	if err != nil {
		statsLog.Warn("stats_collect_prune_failed", slog.String("error", err.Error()))
		run.Problems = append(run.Problems, "retention")
	}

	snap, err := localSnapshot(ctx, profile, obs, now)
	if err != nil {
		return nil, "", err
	}
	run.DurationMS = time.Since(start).Milliseconds()
	snap.Collect = run
	path := filepath.Join(profileDir, "obs", snapshotFileName)
	if err := fleet.WriteSnapshot(path, snap); err != nil {
		return nil, "", err
	}
	return snap, path, nil
}

// localSnapshot builds this profile's stats record read-only and reduces it
// to the allow-listed snapshot.
func localSnapshot(ctx context.Context, profile string, obs session.ObservabilitySettings, now time.Time) (*fleet.Snapshot, error) {
	report, err := buildStatsReport(ctx, profile, stats.Filter{}, now, nil)
	if err != nil {
		return nil, err
	}
	// A host name ParseSnapshot would refuse (too long, odd characters)
	// must not make the written snapshot unreadable.
	report.Box = fleet.BoxName(report.Box)
	home, _ := os.UserHomeDir()
	return fleet.FromReport(report, fleet.Options{Home: home, Titles: obs.SnapshotTitles}), nil
}

// scanSessionLinks scans the transcript of every live (not archived) local
// Claude or Codex session for links and error kinds into trace.db. It
// returns how many transcripts were scanned and how many scans failed.
func scanSessionLinks(ctx context.Context, storage *session.Storage, profileDir string) (int, int, error) {
	instances, _, err := storage.LoadWithGroups()
	if err != nil {
		return 0, 0, fmt.Errorf("loading sessions: %w", err)
	}
	live := instances[:0]
	for _, inst := range instances {
		if inst != nil && inst.ArchivedAt.IsZero() {
			live = append(live, inst)
		}
	}
	paths := session.ListedTranscriptPaths(live)
	if len(paths) == 0 {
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
		if !links.Supported(tool) {
			continue
		}
		if _, _, err := links.Scan(ctx, st.DB(), roots, links.Session{ID: inst.ID, Tool: tool, TranscriptPath: path}); err != nil {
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
	_, profileDir, err := resolveStatsProfileDir(profile)
	if err != nil {
		return err
	}
	if from == "" {
		from = filepath.Join(profileDir, "obs", fleetDirName)
	}
	var obs session.ObservabilitySettings
	if cfg, _ := session.LoadUserConfig(); cfg != nil {
		obs = cfg.Observability
	}
	local, err := localSnapshot(ctx, profile, obs, now)
	if err != nil {
		// Fall back to the last snapshot collect wrote.
		if snap, rerr := fleet.ReadSnapshot(filepath.Join(profileDir, "obs", snapshotFileName)); rerr == nil {
			local = snap
		} else {
			return err
		}
	}
	others, problems, err := fleet.LoadDir(from)
	if err != nil {
		return err
	}
	return fleet.Render(w, fleet.Merge(local, others, problems, now, fleet.DefaultStaleAfter), format)
}
