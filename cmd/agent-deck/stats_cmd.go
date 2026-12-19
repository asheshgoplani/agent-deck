package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/costs"
	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/trace"
)

// statsUsage is the whole `agent-deck stats --help` text. It is pinned by
// testdata/goldens/help_stats*.golden and docs/reference/cli.md.
const statsUsage = `Usage: agent-deck stats [sessions|costs|status|security|harnesses|errors] [flags]
       agent-deck stats collect [--print]
       agent-deck stats --fleet [--from DIR] [--json|--markdown]

One read-only view of every session in this profile: its status and how
long it has been in it, what it is working on (title, task description,
substate, branch; never prompt text), tokens and estimated cost today and
over 7 days, plan limit % per account, time in each status today when
status history exists, PR links and error kinds. Local data only: state.db
and trace.db (both opened read-only) and the quota cache. The status is
live, as "agent-deck status" resolves it (tmux is only queried). No
network. Unknown usage prints n/a, never 0 or $0; so does a signal the
session's harness cannot report. An UNSAFE block heads the default view
when a new high security signal is active.

Views:
  sessions   one line per session, sorted by status then last activity (default)
  costs      tokens and estimated cost per project path, account and tool
  status     sessions per status, and time in each status today
  security   probe the host now (SSH logins and keys, listening ports, secret file modes) and show what is new
  harnesses  what each harness can report (capture coverage), with session counts
  errors     per-session error kinds and PR/issue/review links

Only "stats security" and "stats collect" probe and write (trace.db, and
for collect the snapshot); every view reads what the last run stored.

  collect    probe, scan transcripts for links and errors, prune, and write
             the scrubbed <profile>/obs/snapshot.json (see stats collect --help)
  --fleet    every box at once: this profile merged with the snapshots in
             <profile>/obs/fleet (or --from DIR), each box's age, stale boxes
             (older than 30m) flagged, tokens and cost summed, unsafe first.
             Local files only, never SSH or network.

Flags:
  --json             the full agent-deck.stats/v1 record as JSON (same for every view)
  --markdown         Markdown tables instead of the text table
  --tool <list>      only these tools (comma-separated)
  --group <list>     only these groups and their subgroups (comma-separated)
  --account <list>   only these accounts (comma-separated)
  --status <list>    only these statuses (comma-separated)
  --all              include archived sessions
  --since <dur>      only sessions active within this duration (30m, 24h, 7d)
  --fleet            the fleet view instead of this profile's sessions
  --from <dir>       with --fleet: read box snapshots from this directory

Reference: docs/reference/stats.md, docs/reference/obs-fleet.md.
Guide: docs/guide/observability.md.
`

// handleStats prints the stats record of one profile. It only reads: the
// state.db is opened read-only (query_only) and the quota cache is read
// from disk. No network; the status of each session is resolved live
// (statsLiveStatuses: tmux is only queried).
func handleStats(profile string, args []string) {
	if len(args) > 0 && args[0] == "help" {
		fmt.Print(statsUsage)
		return
	}
	if len(args) > 0 && args[0] == "collect" {
		handleStatsCollect(profile, args[1:])
		return
	}
	fs := flag.NewFlagSet("stats", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprint(fs.Output(), statsUsage) }
	jsonOut := fs.Bool("json", false, "full record as JSON")
	markdown := fs.Bool("markdown", false, "Markdown tables")
	tools := fs.String("tool", "", "only these tools (comma-separated)")
	groups := fs.String("group", "", "only these groups and their subgroups (comma-separated)")
	accounts := fs.String("account", "", "only these accounts (comma-separated)")
	statuses := fs.String("status", "", "only these statuses (comma-separated)")
	all := fs.Bool("all", false, "include archived sessions")
	since := fs.String("since", "", "only sessions active within this duration")
	fleetView := fs.Bool("fleet", false, "the fleet view of every box")
	from := fs.String("from", "", "with --fleet: directory of box snapshots")
	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(2)
	}

	if *from != "" && !*fleetView {
		fmt.Fprintln(os.Stderr, "Error: --from needs --fleet")
		exitCLI(2)
	}
	if *fleetView {
		if fs.NArg() > 0 || *tools != "" || *groups != "" || *accounts != "" || *statuses != "" || *all || *since != "" {
			fmt.Fprintln(os.Stderr, "Error: --fleet takes no view and no filters (only --from, --json, --markdown)")
			exitCLI(2)
		}
		if *jsonOut && *markdown {
			fmt.Fprintln(os.Stderr, "Error: --json and --markdown cannot be combined")
			exitCLI(2)
		}
		format := stats.FormatText
		switch {
		case *jsonOut:
			format = stats.FormatJSON
		case *markdown:
			format = stats.FormatMarkdown
		}
		if err := runStatsFleet(os.Stdout, profile, *from, format, time.Now()); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			exitCLI(1)
		}
		return
	}

	view := "sessions"
	switch rest := fs.Args(); len(rest) {
	case 0:
	case 1:
		view = rest[0]
	default:
		fmt.Fprintf(os.Stderr, "Error: stats takes at most one view, got %q\n", strings.Join(rest, " "))
		exitCLI(2)
	}
	if !validStatsView(view) {
		fmt.Fprintf(os.Stderr, "Error: unknown stats view %q (want one of %s)\n", view, strings.Join(stats.ViewNames(), ", "))
		exitCLI(2)
	}
	sinceDur, err := parseStatsSince(*since)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: --since: %v\n", err)
		exitCLI(2)
	}
	if *jsonOut && *markdown {
		fmt.Fprintln(os.Stderr, "Error: --json and --markdown cannot be combined")
		exitCLI(2)
	}
	format := stats.FormatText
	switch {
	case *jsonOut:
		format = stats.FormatJSON
	case *markdown:
		format = stats.FormatMarkdown
	}
	filter := stats.Filter{
		Tools:           splitList(*tools),
		Groups:          splitList(*groups),
		Accounts:        splitList(*accounts),
		Statuses:        splitList(*statuses),
		IncludeArchived: *all,
		Since:           sinceDur,
	}
	if err := runStats(os.Stdout, profile, view, format, filter, time.Now()); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}
}

func runStats(w io.Writer, profile, view string, format stats.Format, filter stats.Filter, now time.Time) error {
	// A read of one profile's data (the security view also writes its
	// trace.db): an unknown profile is refused, never created (#3579).
	requireExistingProfile(profile)
	ctx := context.Background()
	var live *stats.LiveSecurity
	if view == "security" {
		// The one view that probes: run the collectors now and store the
		// result in trace.db before the read-only build below shows it.
		var err error
		if live, err = probeSecurity(ctx, profile, now); err != nil {
			return err
		}
	}
	report, err := buildStatsReport(ctx, profile, filter, now, live, statsLiveStatuses(profile))
	if err != nil {
		return err
	}
	return stats.Render(w, report, view, format)
}

// buildStatsReport builds the stats record of a profile, read-only: the
// state.db and trace.db are opened read-only (query_only) when they exist
// and never created, and the quota cache is read from disk. No tmux, no
// network, no probes (live is the result of a probe run made before, or
// nil). liveStatus is each session's status resolved now (statsLiveStatuses
// for the CLI, the menu snapshot for GET /api/stats); nil shows the stored
// statuses. GET /api/stats serves the same record.
func buildStatsReport(ctx context.Context, profile string, filter stats.Filter, now time.Time, live *stats.LiveSecurity, liveStatus map[string]stats.LiveStatus) (*stats.Report, error) {
	resolved, err := session.ResolveProfileForStorage(profile)
	if err != nil {
		return nil, fmt.Errorf("resolving profile: %w", err)
	}
	if resolved == "" {
		resolved = session.DefaultProfile
	}
	path, err := session.GetDBPathForProfile(resolved)
	if err != nil {
		return nil, fmt.Errorf("resolving state.db of profile %q: %w", resolved, err)
	}
	var db *sql.DB
	handle, err := statedb.OpenReadOnlyLive(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		// No state yet: an empty profile, still a valid record.
	case err != nil:
		return nil, fmt.Errorf("opening state.db of profile %q: %w", resolved, err)
	default:
		defer handle.Close()
		db = handle.DB()
	}
	var traceDB *sql.DB
	tracePath := trace.DBPath(filepath.Dir(path))
	traceStore, err := trace.OpenReadOnly(tracePath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		// No trace.db yet: no security, link or error data.
	case err != nil:
		return nil, fmt.Errorf("opening trace.db of profile %q: %w", resolved, err)
	default:
		defer traceStore.Close()
		traceDB = traceStore.DB()
	}
	var obs session.ObservabilitySettings
	if cfg, _ := session.LoadUserConfig(); cfg != nil {
		obs = cfg.Observability
	}
	return stats.Build(ctx, stats.Options{
		DB:                  db,
		TraceDB:             traceDB,
		Box:                 statsBoxName(),
		Profile:             resolved,
		Now:                 now,
		Filter:              filter,
		Quota:               statsQuotaLookup(now),
		Price:               statsPrice(newPricerFromConfig()),
		SecurityAlertWindow: time.Duration(obs.GetSecurityAlertHours()) * time.Hour,
		LiveSecurity:        live,
		LiveStatus:          liveStatus,
	})
}

// statsLiveStatuses resolves the status of every session of the profile
// the way `agent-deck status` and `list --json` do (session.RefreshLiveStatus:
// tmux pane and hook files), so stats never shows a stored status those
// commands contradict. The stored one goes stale when no TUI or notify
// daemon writes the observed status back. It only reads: state.db is opened
// read-only (never created) and tmux is only queried. Nil when there is no
// state.db, no tmux, or loading fails; stats then shows the stored statuses.
// A variable for tests.
var statsLiveStatuses = func(profile string) map[string]stats.LiveStatus {
	if err := ensureTmuxInPath(); err != nil {
		return nil
	}
	storage, err := session.NewLiveReadOnlyStorageWithProfile(profile)
	if err != nil {
		return nil
	}
	defer storage.Close()
	instances, _, err := storage.LoadWithGroups()
	if err != nil {
		statsLog.Warn("stats_live_status_load_failed", slog.String("error", err.Error()))
		return nil
	}
	active := session.FilterInstancesByArchive(instances, false)
	session.RefreshLiveStatus(active)
	live := make(map[string]stats.LiveStatus, len(active))
	for _, inst := range active {
		if inst == nil {
			continue
		}
		live[inst.ID] = stats.LiveStatus{Status: StatusString(inst.GetStatusThreadSafe()), Substate: string(inst.CachedSubstate())}
	}
	return live
}

// statsPrice prices usage with the cost store's pricer (the same table and
// [costs.pricing] overrides as `agent-deck costs`), so a model without a
// price shows as unpriced tokens, never $0.
func statsPrice(p *costs.Pricer) stats.PriceFunc {
	return func(model string, in, out, cacheRead, cacheWrite int64) (int64, bool) {
		if _, ok := p.GetPrice(model); !ok {
			return 0, false
		}
		return p.ComputeCost(model, in, out, cacheRead, cacheWrite), true
	}
}

func validStatsView(view string) bool {
	for _, v := range stats.ViewNames() {
		if v == view {
			return true
		}
	}
	return false
}

// parseStatsSince accepts a Go duration (30m, 24h) or whole days (7d); the
// same parser reads GET /api/stats?since=.
func parseStatsSince(s string) (time.Duration, error) {
	return stats.ParseSince(s)
}

func splitList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// statsBoxName is this machine's short host name.
func statsBoxName() string {
	host, err := os.Hostname()
	if err != nil {
		return ""
	}
	short, _, _ := strings.Cut(host, ".")
	return short
}

// statsQuotaLookup reads an account slot's plan usage from the quota cache
// the Claude statusLine ingester fills (the same source as `limits`). A
// slot with a readable cache is on a subscription. Account "" is the
// default Claude login. Local files only.
func statsQuotaLookup(now time.Time) stats.QuotaFunc {
	cache := session.NewAccountUsageCache()
	return func(account string) (stats.Limit, bool) {
		if account == "" {
			cfg, _ := session.LoadUserConfig()
			if account = statsDefaultClaudeFeed(cfg); account == "" {
				return stats.Limit{}, false
			}
		}
		u := cache.Get(account, now)
		if !u.Known {
			return stats.Limit{}, false
		}
		var l stats.Limit
		if u.FiveHour.Known {
			p := u.FiveHour.Percent
			l.FiveHourPct = &p
		}
		if u.SevenDay.Known {
			p := u.SevenDay.Percent
			l.SevenDayPct = &p
		}
		l.Stale = session.AccountUsageStale(u.HasUpdatedAt, u.UpdatedAt, now)
		if u.HasUpdatedAt {
			at := u.UpdatedAt
			l.UpdatedAt = &at
		}
		return l, true
	}
}

// statsDefaultClaudeFeed names the quota cache of the default Claude login:
// the usage feed slot whose config directory is the active default one (a
// named slot when one owns it, else "default"), as `limits` and `hooks
// install` name it. "" when there is no default login.
func statsDefaultClaudeFeed(cfg *session.UserConfig) string {
	canonical := func(path string) string {
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			return resolved
		}
		return filepath.Clean(path)
	}
	dir := canonical(session.GetClaudeConfigDir())
	for _, slot := range session.ClaudeUsageFeedSlots(cfg) {
		if canonical(slot.ConfigDir) == dir {
			return slot.Name
		}
	}
	return ""
}
