package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/mattn/go-runewidth"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/autostart"
	"github.com/asheshgoplani/agent-deck/internal/childenv"
	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

// Seams so tests can inject fake runners and boot IDs without touching the
// host init system or /proc.
var (
	autostartServiceRunner autostart.Runner = autostart.ExecRunner{}
	autostartBootIDFunc                     = autostart.CurrentBootID
	autostartServiceCfgFn                   = autostart.DefaultServiceConfig
)

// handleAutostart dispatches `agent-deck autostart <command> [options]`.
func handleAutostart(profile string, args []string) {
	if len(args) == 0 {
		handleAutostartList(profile, nil)
		return
	}
	if strings.HasPrefix(args[0], "-") {
		if helpRequested(args) {
			printAutostartHelp()
			return
		}
		handleAutostartList(profile, args)
		return
	}

	switch args[0] {
	case "list", "ls":
		handleAutostartList(profile, args[1:])
	case "enable":
		handleAutostartEnable(profile, args[1:])
	case "disable":
		handleAutostartDisable(profile, args[1:])
	case "status":
		handleAutostartStatus(profile, args[1:])
	case "install":
		handleAutostartInstall(profile, args[1:])
	case "uninstall":
		handleAutostartUninstall(profile, args[1:])
	case "run":
		handleAutostartRun(profile, args[1:])
	case "help", "--help", "-h":
		printAutostartHelp()
	default:
		fmt.Fprintf(os.Stderr, "Error: unknown autostart command: %s\n", termtext.Clean(args[0]))
		printAutostartHelp()
		exitCLI(1)
	}
}

func printAutostartHelp() {
	fmt.Println("Usage: agent-deck autostart [command] [options]")
	fmt.Println()
	fmt.Println("Manage opt-in, once-per-boot session autostart.")
	fmt.Println("Only local, non-archived sessions you explicitly enable are started")
	fmt.Println("after a reboot, at most once per boot per enable toggle.")
	fmt.Println()
	fmt.Println("Commands:")
	fmt.Println("  list                List sessions and their autostart policy (default)")
	fmt.Println("  enable <id|title>   Opt a local session into once-per-boot autostart")
	fmt.Println("  disable <id|title>  Remove a session from autostart (never stops a running session)")
	fmt.Println("  status              Show boot service state and current-boot summary")
	fmt.Println("  install             Install and enable the per-user boot service (systemd / launchd)")
	fmt.Println("  uninstall           Disable and remove the per-user boot service")
	fmt.Println("  run                 Run the autostart reconciliation daemon (or --once)")
	fmt.Println()
	fmt.Println("Examples:")
	fmt.Println("  agent-deck autostart")
	fmt.Println("  agent-deck autostart enable my-project")
	fmt.Println("  agent-deck autostart disable my-project")
	fmt.Println("  agent-deck autostart install --dry-run")
	fmt.Println("  agent-deck autostart install")
	fmt.Println("  agent-deck autostart status --json")
	fmt.Println("  agent-deck autostart run --once")
}

func resolveAutostartProfile(profile string) (string, error) {
	resolved, err := session.ResolveProfileForStorage(profile)
	if err != nil {
		return "", fmt.Errorf("resolve profile: %w", err)
	}
	return resolved, nil
}

func autostartStoreForProfile(resolvedProfile string) (*autostart.Store, error) {
	profileDir, err := session.GetProfileDir(resolvedProfile)
	if err != nil {
		return nil, fmt.Errorf("resolve profile dir for %q: %w", resolvedProfile, err)
	}
	return autostart.NewStore(filepath.Join(profileDir, "autostart")), nil
}

func loadAutostartLocalSessions(resolvedProfile string) (map[string]autostart.SessionInfo, error) {
	_, instances, _, err := loadSessionData(resolvedProfile)
	if err != nil {
		return nil, err
	}
	return instancesToAutostartInfo(instances), nil
}

func instancesToAutostartInfo(instances []*session.Instance) map[string]autostart.SessionInfo {
	session.RefreshInstancesForCLIStatus(instances)
	out := make(map[string]autostart.SessionInfo, len(instances))
	for _, inst := range instances {
		if inst == nil || inst.ID == "" {
			continue
		}
		isRemote := strings.TrimSpace(inst.SSHHost) != ""
		if isRemote {
			out[inst.ID] = autostart.SessionInfo{
				ID:     inst.ID,
				Title:  inst.Title,
				Remote: true,
			}
			continue
		}
		_ = inst.UpdateStatus()
		status := StatusString(inst.Status)
		out[inst.ID] = autostart.SessionInfo{
			ID:       inst.ID,
			Title:    inst.Title,
			Status:   status,
			Exists:   inst.Exists(),
			Archived: inst.IsArchived(),
			Queued:   inst.Status == session.StatusQueued,
			Remote:   false,
		}
	}
	return out
}

func handleAutostartList(profile string, args []string) {
	fs := flag.NewFlagSet("autostart list", flag.ContinueOnError)
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	quiet := fs.Bool("quiet", false, "Minimal output")
	quietShort := fs.Bool("q", false, "Minimal output (short)")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck autostart list [id|title] [options]")
		fmt.Println()
		fmt.Println("List local sessions and their boot autostart policy.")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
	}
	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}

	out := NewCLIOutput(*jsonOutput, *quiet || *quietShort)
	resolvedProfile, err := resolveAutostartProfile(profile)
	if err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	store, err := autostartStoreForProfile(resolvedProfile)
	if err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	sessions, err := loadAutostartLocalSessions(resolvedProfile)
	if err != nil {
		out.Error(err.Error(), ErrCodeNotFound)
		exitCLI(1)
	}

	var enabled map[string]autostart.Entry
	if err := store.WithRegistryLock(func() error {
		var readErr error
		enabled, readErr = store.ReadRegistry()
		return readErr
	}); err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	ledger, err := store.ReadLedger()
	if err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	bootID, _ := autostartBootIDFunc()

	rows := autostart.BuildRows(sessions, enabled, ledger, bootID, autostart.DefaultMaxAttempts)
	if fs.NArg() > 0 {
		ref := fs.Arg(0)
		id, err := autostart.ResolveRef(ref, sessions, enabled)
		if err != nil {
			code := ErrCodeInvalidOperation
			if errors.Is(err, autostart.ErrNotFound) {
				code = ErrCodeNotFound
			}
			out.Error(err.Error(), code)
			if errors.Is(err, autostart.ErrNotFound) {
				exitCLI(2)
			}
			exitCLI(1)
		}
		var filtered []autostart.Row
		for _, r := range rows {
			if r.ID == id {
				filtered = append(filtered, r)
			}
		}
		rows = filtered
	}

	if *jsonOutput {
		out.Success("", map[string]interface{}{
			"profile": resolvedProfile,
			"boot_id": bootID,
			"rows":    rows,
		})
		return
	}
	if *quiet || *quietShort {
		for _, r := range rows {
			if r.Enabled {
				fmt.Println(r.ID)
			}
		}
		return
	}
	writeAutostartTable(os.Stdout, rows)
}

func writeAutostartTable(w io.Writer, rows []autostart.Row) {
	if len(rows) == 0 {
		fmt.Fprintln(w, "No local sessions found.")
		return
	}
	const maxNameWidth = 40
	nameWidth := runewidth.StringWidth("NAME")
	for _, r := range rows {
		display := truncateWidth(termtext.Clean(r.Title), maxNameWidth)
		if dw := runewidth.StringWidth(display); dw > nameWidth {
			nameWidth = dw
		}
	}
	fmt.Fprintf(w, "%s  %-9s  %-10s  %s\n", padRightWidth("NAME", nameWidth), "AUTOSTART", "SESSION", "BOOT")
	for _, r := range rows {
		display := truncateWidth(termtext.Clean(r.Title), maxNameWidth)
		flagStr := "off"
		if r.Enabled {
			flagStr = "on"
		}
		fmt.Fprintf(w, "%s  %-9s  %-10s  %s\n", padRightWidth(display, nameWidth), flagStr, r.Session, r.BootState)
	}
}

func padRightWidth(s string, width int) string {
	w := runewidth.StringWidth(s)
	if w >= width {
		return s
	}
	return s + strings.Repeat(" ", width-w)
}

func handleAutostartEnable(profile string, args []string) {
	fs := flag.NewFlagSet("autostart enable", flag.ContinueOnError)
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	quiet := fs.Bool("quiet", false, "Minimal output")
	quietShort := fs.Bool("q", false, "Minimal output (short)")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck autostart enable <id|title> [options]")
		fmt.Println()
		fmt.Println("Opt a local, non-archived session into once-per-boot autostart.")
		fmt.Println("Matches only an exact session ID or unique exact title.")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
	}
	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}
	if fs.NArg() != 1 {
		fs.Usage()
		exitCLI(1)
	}

	out := NewCLIOutput(*jsonOutput, *quiet || *quietShort)
	resolvedProfile, err := resolveAutostartProfile(profile)
	if err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	store, err := autostartStoreForProfile(resolvedProfile)
	if err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	sessions, err := loadAutostartLocalSessions(resolvedProfile)
	if err != nil {
		out.Error(err.Error(), ErrCodeNotFound)
		exitCLI(1)
	}

	res, err := store.Enable(fs.Arg(0), sessions)
	if err != nil {
		code := ErrCodeInvalidOperation
		if errors.Is(err, autostart.ErrNotFound) {
			code = ErrCodeNotFound
		}
		out.Error(err.Error(), code)
		if errors.Is(err, autostart.ErrNotFound) {
			exitCLI(2)
		}
		exitCLI(1)
	}

	msg := fmt.Sprintf("Autostart enabled for %q (%s)", termtext.Clean(res.Title), res.ID)
	if res.AlreadyEnabled {
		msg = fmt.Sprintf("Autostart already enabled for %q (%s)", termtext.Clean(res.Title), res.ID)
	}
	out.Success(msg, map[string]interface{}{
		"success":         true,
		"profile":         resolvedProfile,
		"id":              res.ID,
		"title":           res.Title,
		"autostart":       true,
		"already_enabled": res.AlreadyEnabled,
	})
}

func handleAutostartDisable(profile string, args []string) {
	fs := flag.NewFlagSet("autostart disable", flag.ContinueOnError)
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	quiet := fs.Bool("quiet", false, "Minimal output")
	quietShort := fs.Bool("q", false, "Minimal output (short)")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck autostart disable <id|title> [options]")
		fmt.Println()
		fmt.Println("Remove a session from once-per-boot autostart.")
		fmt.Println("Does not stop a running session; also clears stale deleted entries.")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
	}
	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}
	if fs.NArg() != 1 {
		fs.Usage()
		exitCLI(1)
	}

	out := NewCLIOutput(*jsonOutput, *quiet || *quietShort)
	resolvedProfile, err := resolveAutostartProfile(profile)
	if err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	store, err := autostartStoreForProfile(resolvedProfile)
	if err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	sessions, err := loadAutostartLocalSessions(resolvedProfile)
	if err != nil {
		out.Error(err.Error(), ErrCodeNotFound)
		exitCLI(1)
	}

	res, err := store.Disable(fs.Arg(0), sessions)
	if err != nil {
		code := ErrCodeInvalidOperation
		if errors.Is(err, autostart.ErrNotFound) {
			code = ErrCodeNotFound
		}
		out.Error(err.Error(), code)
		if errors.Is(err, autostart.ErrNotFound) {
			exitCLI(2)
		}
		exitCLI(1)
	}

	msg := fmt.Sprintf("Autostart disabled for %q (%s)", termtext.Clean(res.Title), res.ID)
	if res.MissingCleared {
		msg = fmt.Sprintf("Autostart disabled for %q (missing registration cleared)", termtext.Clean(res.Title))
	} else if !res.WasEnabled {
		msg = fmt.Sprintf("Autostart already disabled for %q (%s)", termtext.Clean(res.Title), res.ID)
	}
	out.Success(msg, map[string]interface{}{
		"success":         true,
		"profile":         resolvedProfile,
		"id":              res.ID,
		"title":           res.Title,
		"autostart":       false,
		"was_enabled":     res.WasEnabled,
		"missing_cleared": res.MissingCleared,
	})
}

func handleAutostartStatus(profile string, args []string) {
	fs := flag.NewFlagSet("autostart status", flag.ContinueOnError)
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	quiet := fs.Bool("quiet", false, "Minimal output")
	quietShort := fs.Bool("q", false, "Minimal output (short)")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck autostart status [options]")
		fmt.Println()
		fmt.Println("Report boot service installation state and current-boot summary.")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
	}
	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}

	out := NewCLIOutput(*jsonOutput, *quiet || *quietShort)
	resolvedProfile, err := resolveAutostartProfile(profile)
	if err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}

	cfg, err := autostartServiceCfgFn("")
	if err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	svcStatus := autostart.QueryServiceStatus(cfg, autostartServiceRunner)

	bootID, _ := autostartBootIDFunc()
	enabledCount, handledCount, pendingCount, retryExhaustedCount := 0, 0, 0, 0
	if store, err := autostartStoreForProfile(resolvedProfile); err == nil && store.HasRegistry() {
		if enabled, err := store.ReadRegistry(); err == nil {
			enabledCount = len(enabled)
			if ledger, err := store.ReadLedger(); err == nil {
				sameBoot := bootID != "" && ledger.BootID == bootID
				for _, entry := range enabled {
					switch {
					case sameBoot && ledger.Handled[entry.Token]:
						handledCount++
					case sameBoot && ledger.Attempts[entry.Token].Count >= autostart.DefaultMaxAttempts:
						retryExhaustedCount++
					default:
						pendingCount++
					}
				}
			}
		}
	}

	if *jsonOutput {
		out.Success("", map[string]interface{}{
			"profile":         resolvedProfile,
			"boot_id":         bootID,
			"service":         svcStatus,
			"enabled":         enabledCount,
			"handled":         handledCount,
			"pending":         pendingCount,
			"retry_exhausted": retryExhaustedCount,
		})
		return
	}
	if *quiet || *quietShort {
		if svcStatus.Installed && svcStatus.Active {
			fmt.Println("active")
		} else if svcStatus.Installed {
			fmt.Println("installed")
		} else {
			fmt.Println("not-installed")
		}
		return
	}

	state := "not installed"
	if svcStatus.Installed {
		if svcStatus.Active {
			state = fmt.Sprintf("installed and active (%s)", svcStatus.Kind)
		} else {
			state = fmt.Sprintf("installed, inactive (%s)", svcStatus.Kind)
		}
	}
	fmt.Printf("Service:  %s\n", state)
	if svcStatus.Path != "" {
		fmt.Printf("Unit:     %s\n", svcStatus.Path)
	}
	if svcStatus.Linger != "" {
		fmt.Printf("Linger:   %s\n", svcStatus.Linger)
	}
	if svcStatus.Note != "" {
		fmt.Printf("Note:     %s\n", svcStatus.Note)
	}
	if bootID != "" {
		fmt.Printf("Boot ID:  %s\n", bootID)
	}
	fmt.Printf("Profile:  %s (%d enabled: %d handled, %d pending, %d retry-limit)\n",
		resolvedProfile, enabledCount, handledCount, pendingCount, retryExhaustedCount)
}

func handleAutostartInstall(profile string, args []string) {
	fs := flag.NewFlagSet("autostart install", flag.ContinueOnError)
	dryRun := fs.Bool("dry-run", false, "Print the service file and commands without executing them")
	profileOnly := fs.Bool("profile-only", false, "Pin the service to only the selected profile instead of all profiles")
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	quiet := fs.Bool("quiet", false, "Minimal output")
	quietShort := fs.Bool("q", false, "Minimal output (short)")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck autostart install [options]")
		fmt.Println()
		fmt.Println("Install and enable the per-user autostart boot service")
		fmt.Println("(systemd user service on Linux, launchd LaunchAgent on macOS).")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
	}
	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}

	out := NewCLIOutput(*jsonOutput, *quiet || *quietShort)
	pinnedProfile := ""
	if *profileOnly {
		resolved, err := resolveAutostartProfile(profile)
		if err != nil {
			out.Error(err.Error(), ErrCodeInvalidOperation)
			exitCLI(1)
		}
		pinnedProfile = resolved
	}

	cfg, err := autostartServiceCfgFn(pinnedProfile)
	if err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	plan, err := autostart.InstallPlan(cfg)
	if err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}

	if *dryRun {
		desc := plan.Describe()
		if *jsonOutput {
			out.Success("", map[string]interface{}{
				"success": true,
				"dry_run": true,
				"plan":    desc,
			})
			return
		}
		fmt.Print(desc)
		return
	}

	var lingerNote string
	lingerEnabled := false
	if cfg.GOOS == "linux" {
		lingerEnabled, lingerNote = autostart.EnsureLinuxLinger(autostartServiceRunner, cfg.Username)
	}

	if err := plan.Execute(autostartServiceRunner, logging.ForComponent(logging.CompSession)); err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}

	unitPath := cfg.UnitPath()
	if cfg.GOOS == "darwin" {
		unitPath = cfg.PlistPath()
	}
	msg := fmt.Sprintf("Installed autostart service at %s", unitPath)
	if lingerNote != "" {
		msg += "\nNote: " + lingerNote
	}
	out.Success(msg, map[string]interface{}{
		"success":        true,
		"path":           unitPath,
		"profile":        pinnedProfile,
		"all_profiles":   pinnedProfile == "",
		"linger_enabled": lingerEnabled,
		"linger_note":    lingerNote,
	})
}

func handleAutostartUninstall(profile string, args []string) {
	fs := flag.NewFlagSet("autostart uninstall", flag.ContinueOnError)
	dryRun := fs.Bool("dry-run", false, "Print removal steps without executing them")
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	quiet := fs.Bool("quiet", false, "Minimal output")
	quietShort := fs.Bool("q", false, "Minimal output (short)")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck autostart uninstall [options]")
		fmt.Println()
		fmt.Println("Disable and remove the per-user autostart boot service.")
		fmt.Println("Per-session autostart selections are preserved.")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
	}
	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}
	_ = profile

	out := NewCLIOutput(*jsonOutput, *quiet || *quietShort)
	cfg, err := autostartServiceCfgFn("")
	if err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	plan, err := autostart.UninstallPlan(cfg)
	if err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	if len(plan.Steps) == 0 {
		out.Success("Autostart service is not installed", map[string]interface{}{
			"success":   true,
			"installed": false,
		})
		return
	}

	if *dryRun {
		desc := plan.Describe()
		if *jsonOutput {
			out.Success("", map[string]interface{}{
				"success": true,
				"dry_run": true,
				"plan":    desc,
			})
			return
		}
		fmt.Print(desc)
		return
	}

	if err := plan.Execute(autostartServiceRunner, logging.ForComponent(logging.CompSession)); err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	out.Success("Uninstalled autostart service", map[string]interface{}{
		"success":   true,
		"installed": false,
	})
}

func handleAutostartRun(profile string, args []string) {
	fs := flag.NewFlagSet("autostart run", flag.ContinueOnError)
	once := fs.Bool("once", false, "Run a single reconciliation pass and exit")
	allProfiles := fs.Bool("all-profiles", false, "Reconcile every existing profile with autostart entries")
	poll := fs.Duration("poll", autostart.DefaultPollInterval, "Interval between daemon scan passes")
	retry := fs.Duration("retry", autostart.DefaultRetryInterval, "Minimum delay between failed start attempts for a session")
	maxAttempts := fs.Int("max-attempts", autostart.DefaultMaxAttempts, "Maximum start attempts per session per boot")
	jsonOutput := fs.Bool("json", false, "Output pass result as JSON (with --once)")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck autostart run [options]")
		fmt.Println()
		fmt.Println("Run the opt-in, once-per-boot session autostart reconciler.")
		fmt.Println("Invoked by the installed systemd/launchd service, or manually with --once.")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
	}
	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}

	if !*once {
		defer initDaemonLogging()()
	}
	log := logging.ForComponent(logging.CompSession)

	reconcile := func(ctx context.Context) (map[string]autostart.PassResult, error) {
		var profiles []string
		if *allProfiles {
			listed, err := session.ListProfiles()
			if err != nil {
				return nil, fmt.Errorf("list profiles: %w", err)
			}
			profiles = listed
		} else {
			resolved, err := resolveAutostartProfile(profile)
			if err != nil {
				return nil, err
			}
			profiles = []string{resolved}
		}

		results := make(map[string]autostart.PassResult, len(profiles))
		var firstErr error
		for _, p := range profiles {
			if ctx.Err() != nil {
				return results, ctx.Err()
			}
			store, err := autostartStoreForProfile(p)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			// Under --all-profiles, skip profiles with no enabled.json without
			// opening state.db or touching tmux.
			if *allProfiles && !store.HasRegistry() {
				continue
			}
			rec := &autostart.Reconciler{
				Store:         store,
				Provider:      cliAutostartProvider{profile: p},
				Starter:       cliAutostartStarter{profile: p},
				BootID:        autostartBootIDFunc,
				RetryInterval: *retry,
				MaxAttempts:   *maxAttempts,
				Log:           log,
			}
			res, err := rec.ReconcileOnce(ctx)
			results[p] = res
			if err != nil {
				log.Warn("autostart_profile_scan_failed",
					slog.String("profile", p),
					slog.String("error", err.Error()),
				)
				if firstErr == nil {
					firstErr = err
				}
			}
		}
		return results, firstErr
	}

	if *once {
		out := NewCLIOutput(*jsonOutput, false)
		results, err := reconcile(context.Background())
		if err != nil {
			out.Error(err.Error(), ErrCodeInvalidOperation)
			exitCLI(1)
		}
		if *jsonOutput {
			out.Success("", map[string]interface{}{
				"success":  true,
				"profiles": results,
			})
			return
		}
		var started, already, failed int
		for _, r := range results {
			started += r.Started
			already += r.AlreadyRunning
			failed += r.Failed
		}
		fmt.Printf("Autostart pass complete: started=%d already_running=%d failed=%d\n", started, already, failed)
		return
	}

	lockPath, err := autostartDaemonLockPath(profile, *allProfiles)
	if err != nil {
		fmt.Fprintf(os.Stderr, "autostart run error: %v\n", err)
		exitCLI(1)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	err = autostart.RunLoop(ctx, lockPath, *poll, log, func(loopCtx context.Context) error {
		_, stepErr := reconcile(loopCtx)
		return stepErr
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "autostart run error: %v\n", err)
		exitCLI(1)
	}
}

func autostartDaemonLockPath(profile string, allProfiles bool) (string, error) {
	if allProfiles {
		runtimeDir, err := agentpaths.EffectiveDataPath("runtime", "runtime")
		if err != nil {
			return "", fmt.Errorf("resolve runtime dir: %w", err)
		}
		return filepath.Join(runtimeDir, "autostart-daemon.lock"), nil
	}
	resolved, err := resolveAutostartProfile(profile)
	if err != nil {
		return "", err
	}
	store, err := autostartStoreForProfile(resolved)
	if err != nil {
		return "", err
	}
	return store.DaemonLockPath(), nil
}

type cliAutostartProvider struct {
	profile string
}

func (p cliAutostartProvider) ListLocalSessions(_ context.Context) (map[string]autostart.SessionInfo, error) {
	return loadAutostartLocalSessions(p.profile)
}

type cliAutostartStarter struct {
	profile string
}

// StartSession delegates to the canonical `agent-deck -p <profile> session start <id>`
// command in a clean child environment (without inherited pane identity vars) so
// autostart inherits spawn verification, post-start sync, hooks, and group caps.
func (s cliAutostartStarter) StartSession(ctx context.Context, id string) (bool, error) {
	rawExe, err := os.Executable()
	if err != nil {
		return false, fmt.Errorf("resolve agent-deck binary: %w", err)
	}
	exe := installedExePath(rawExe)
	// #nosec G204 -- exe is this binary's own executable path; args are fixed CLI subcommands.
	cmd := exec.CommandContext(ctx, exe, "-p", s.profile, "session", "start", id)
	cmd.Stdin = nil
	cmd.Env = childenv.ForSelfReexec("AGENTDECK_INSTANCE_ID", "AGENT_DECK_SESSION_ID", "AGENTDECK_PROFILE")
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	runErr := cmd.Run()
	output := strings.TrimSpace(buf.String())
	if runErr == nil {
		return false, nil
	}
	if strings.Contains(strings.ToLower(output), "already running") {
		return true, nil
	}
	if output != "" {
		return false, fmt.Errorf("session start failed: %w (%s)", runErr, truncateWidth(termtext.Clean(output), 200))
	}
	return false, fmt.Errorf("session start failed: %w", runErr)
}
