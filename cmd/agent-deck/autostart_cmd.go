package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/mattn/go-runewidth"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/autostart"
	"github.com/asheshgoplani/agent-deck/internal/childenv"
	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

// Seams so tests can inject fake boot IDs, subprocess commands, and probes
// without touching /proc or the host tmux server.
var (
	autostartBootIDFunc     = autostart.CurrentBootID
	autostartCommandContext = exec.CommandContext
	autostartProbeSessionFn = func(inst *session.Instance) (bool, error) {
		if ts := inst.GetTmuxSession(); ts != nil {
			return ts.ProbeExists()
		}
		return false, nil
	}
	autostartExistsFn        = (*session.Instance).Exists
	autostartForeignServerFn = func(inst *session.Instance) bool {
		ts := inst.GetTmuxSession()
		return ts != nil && ts.AbsenceIsForeignServer()
	}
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
	fmt.Print(`Usage: agent-deck autostart [command] [options]

Manage opt-in, once-per-boot session autostart.
Only local, non-archived sessions you explicitly enable are started
after a reboot, at most once per boot per enable toggle. Sessions
stopped on purpose stay stopped across reboots until started again.

Commands:
  list                List sessions and their autostart policy (default)
  enable <id|title>   Opt a local session into once-per-boot autostart
  disable <id|title>  Remove a session from autostart (never stops a running session)
  run                 Run the once-per-boot reconciler (or --once / --watch)

Examples:
  agent-deck autostart
  agent-deck autostart enable my-project
  agent-deck autostart disable my-project
  agent-deck autostart run --all-profiles
  agent-deck autostart run --once
`)
}

func setAutostartUsage(fs *flag.FlagSet, header string) {
	fs.Usage = func() {
		fmt.Print(header)
		fs.PrintDefaults()
	}
}

func failAutostart(out *CLIOutput, err error) {
	out.Error(err.Error(), ErrCodeInvalidOperation)
	exitCLI(1)
}

func addAutostartOutputFlags(fs *flag.FlagSet) (jsonOutput, quiet, quietShort *bool) {
	return fs.Bool("json", false, "Output as JSON"),
		fs.Bool("quiet", false, "Minimal output"),
		fs.Bool("q", false, "Minimal output (short)")
}

func readAutostartState(out *CLIOutput, store *autostart.Store) (map[string]autostart.Entry, autostart.Ledger) {
	var enabled map[string]autostart.Entry
	if err := store.WithRegistryLock(func() error {
		var readErr error
		enabled, readErr = store.ReadRegistry()
		return readErr
	}); err != nil {
		failAutostart(out, err)
	}
	ledger, err := store.ReadLedger()
	if err != nil {
		failAutostart(out, err)
	}
	return enabled, ledger
}

func mustAutostartProfileStore(out *CLIOutput, profile string) (string, *autostart.Store) {
	resolved, err := resolveAutostartProfile(profile)
	if err != nil {
		failAutostart(out, err)
	}
	store, err := autostartStoreForProfile(resolved)
	if err != nil {
		failAutostart(out, err)
	}
	return resolved, store
}

func exitAutostartRefErr(out *CLIOutput, err error) {
	code := ErrCodeInvalidOperation
	exitCode := 1
	if errors.Is(err, autostart.ErrNotFound) {
		code = ErrCodeNotFound
		exitCode = 2
	}
	out.Error(err.Error(), code)
	exitCLI(exitCode)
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

// autostartEnabledIDsForProfile returns the set of session IDs opted into
// autostart for resolvedProfile without mutating disk or creating lock files.
func autostartEnabledIDsForProfile(resolvedProfile string) map[string]bool {
	profileDir, err := session.GetProfileDir(resolvedProfile)
	if err != nil {
		return nil
	}
	return autostart.EnabledIDsInProfileDir(profileDir)
}

type autostartSelection struct {
	store   *autostart.Store
	entries map[string]autostart.Entry
}

func loadAutostartLocalSessions(resolvedProfile string, selection *autostartSelection) (map[string]autostart.SessionInfo, error) {
	storage, instances, _, err := loadSessionData(resolvedProfile)
	if err != nil {
		return nil, err
	}
	info, stale := instancesToAutostartInfo(instances)
	if selection != nil && len(selection.entries) > 0 && len(stale) > 0 {
		var enabledStale []*session.Instance
		for _, inst := range stale {
			if _, ok := selection.entries[inst.ID]; ok {
				enabledStale = append(enabledStale, inst)
			}
		}
		if len(enabledStale) > 0 {
			concurrent, err := persistStaleRunningIfCurrent(storage, enabledStale, selection)
			_ = storage.Close()
			if err != nil {
				return nil, err
			}
			if concurrent {
				return loadAutostartLocalSessions(resolvedProfile, nil)
			}
			return info, nil
		}
	}
	_ = storage.Close()
	return info, nil
}

func loadAutostartSession(resolvedProfile, id string, selection *autostartSelection) (autostart.SessionInfo, bool, error) {
	for attempt := 0; attempt < 3; attempt++ {
		info, exists, err := loadAutostartSessionOnce(resolvedProfile, id, selection)
		if !errors.Is(err, autostart.ErrSessionUnstable) {
			return info, exists, err
		}
	}
	return autostart.SessionInfo{}, false, autostart.ErrSessionUnstable
}

func loadAutostartSessionOnce(resolvedProfile, id string, selection *autostartSelection) (autostart.SessionInfo, bool, error) {
	storage, instances, _, err := loadSessionData(resolvedProfile)
	if err != nil {
		return autostart.SessionInfo{}, false, err
	}
	var target *session.Instance
	for _, inst := range instances {
		if inst != nil && inst.ID == id {
			target = inst
			break
		}
	}
	if target == nil {
		_ = storage.Close()
		return autostart.SessionInfo{}, false, nil
	}
	session.RefreshInstancesForCLIStatus([]*session.Instance{target})
	info, stale := instanceToAutostartInfo(target)
	if selection != nil && stale {
		concurrent, err := persistStaleRunningIfCurrent(storage, []*session.Instance{target}, selection)
		_ = storage.Close()
		if err != nil {
			return autostart.SessionInfo{}, false, err
		}
		if concurrent {
			return autostart.SessionInfo{}, false, autostart.ErrSessionUnstable
		}
		return info, true, nil
	}
	_ = storage.Close()
	return info, true, nil
}

// persistStaleRunningIfCurrent probes before taking registry.lock. A failed
// probe leaves every row untouched. Recheck policy and the available status
// snapshot before attempting the database's conditional write.
func persistStaleRunningIfCurrent(storage *session.Storage, stale []*session.Instance, selection *autostartSelection) (bool, error) {
	db := storage.GetDB()
	if db == nil {
		return false, fmt.Errorf("storage database not initialized")
	}
	type pendingStatus struct {
		row    statedb.StatusSnapshot
		status string
	}
	concurrent := false
	toWrite := make([]pendingStatus, 0, len(stale))
	for _, inst := range stale {
		row, err := db.ReadStatusSnapshot(inst.ID)
		if err != nil {
			return false, fmt.Errorf("read session %s before tmux probe: %w", inst.ID, err)
		}
		var tmuxName string
		tmuxSocket := inst.TmuxSocketName
		if ts := inst.GetTmuxSession(); ts != nil {
			tmuxName = ts.Name
			if ts.SocketName != "" || tmuxSocket == "" {
				tmuxSocket = ts.SocketName
			}
		}
		if row.Status != string(session.StatusRunning) || row.Tool != inst.Tool ||
			row.TmuxSession != tmuxName || row.TmuxSocketName != tmuxSocket {
			concurrent = true
			continue
		}
		live, err := autostartProbeSessionFn(inst)
		if err != nil {
			return false, fmt.Errorf("probe tmux session %s: %w", inst.ID, err)
		}
		if live || autostartForeignServerFn(inst) {
			concurrent = true
			continue
		}
		toWrite = append(toWrite, pendingStatus{row: row, status: string(inst.Status)})
	}
	if len(toWrite) == 0 {
		return concurrent, nil
	}
	err := selection.store.WithRegistryLock(func() error {
		enabled, err := selection.store.ReadRegistry()
		if err != nil {
			return err
		}
		for _, pending := range toWrite {
			id := pending.row.ID
			entry, ok := enabled[id]
			if !ok || entry.Token != selection.entries[id].Token {
				concurrent = true
				continue
			}
			applied, err := db.WriteStatusIfUnchanged(pending.row, pending.status)
			if err != nil {
				return fmt.Errorf("persist stale session status: %w", err)
			}
			if !applied {
				concurrent = true
			}
		}
		return nil
	})
	return concurrent, err
}

func instancesToAutostartInfo(instances []*session.Instance) (map[string]autostart.SessionInfo, []*session.Instance) {
	session.RefreshInstancesForCLIStatus(instances)
	out := make(map[string]autostart.SessionInfo, len(instances))
	var stale []*session.Instance
	for _, inst := range instances {
		if inst == nil || inst.ID == "" {
			continue
		}
		info, isStale := instanceToAutostartInfo(inst)
		out[inst.ID] = info
		if isStale {
			stale = append(stale, inst)
		}
	}
	return out, stale
}

func instanceToAutostartInfo(inst *session.Instance) (autostart.SessionInfo, bool) {
	if strings.TrimSpace(inst.SSHHost) != "" {
		return autostart.SessionInfo{ID: inst.ID, Title: inst.Title, Remote: true}, false
	}
	// Decide deliberate-stop from the persisted status BEFORE UpdateStatus()
	// runs so autostart's own probe cannot turn a rebooted session into a
	// deliberate stop, while any persisted StatusStopped without a matching
	// current-generation observed-stop marker fails closed and stays off.
	storedStatus := inst.Status
	observedStop, allowCleanExit := inst.ObservedStopState()
	cleanExit := inst.HookRecordsCleanExit() && !allowCleanExit
	deliberatelyStopped := (storedStatus == session.StatusStopped && !observedStop) || cleanExit

	_ = inst.UpdateStatus()
	exists := autostartExistsFn(inst)
	foreignServer := autostartForeignServerFn(inst)
	staleRunning := storedStatus == session.StatusRunning && !exists && !foreignServer
	if staleRunning {
		if deliberatelyStopped {
			inst.Status = session.StatusStopped
		} else {
			inst.Status = session.StatusError
		}
	}
	authHeld, authRemedy := inst.IsAuthHeld()
	return autostart.SessionInfo{
		ID:                  inst.ID,
		Title:               inst.Title,
		Status:              StatusString(inst.Status),
		Exists:              exists,
		ForeignServer:       foreignServer,
		Archived:            inst.IsArchived(),
		Queued:              inst.Status == session.StatusQueued,
		Remote:              false,
		DeliberatelyStopped: deliberatelyStopped,
		AuthHeld:            authHeld,
		AuthRemedy:          authRemedy,
	}, staleRunning
}

func handleAutostartList(profile string, args []string) {
	fs := flag.NewFlagSet("autostart list", flag.ContinueOnError)
	jsonOutput, quiet, quietShort := addAutostartOutputFlags(fs)
	setAutostartUsage(fs, "Usage: agent-deck autostart list [id|title] [options]\n\nList local sessions and their boot autostart policy.\n\nOptions:\n")
	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}

	out := NewCLIOutput(*jsonOutput, *quiet || *quietShort)
	resolvedProfile, store := mustAutostartProfileStore(out, profile)
	sessions, err := loadAutostartLocalSessions(resolvedProfile, nil)
	if err != nil {
		out.Error(err.Error(), ErrCodeNotFound)
		exitCLI(1)
	}

	enabled, ledger := readAutostartState(out, store)
	bootID, _ := autostartBootIDFunc()

	rows := autostart.BuildRows(sessions, enabled, ledger, bootID, autostart.DefaultMaxAttempts)
	if fs.NArg() > 0 {
		id, err := autostart.ResolveRef(fs.Arg(0), sessions, enabled)
		if err != nil {
			exitAutostartRefErr(out, err)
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
		out.Success("", map[string]interface{}{"profile": resolvedProfile, "boot_id": bootID, "rows": rows})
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
	if err := writeAutostartTable(os.Stdout, rows); err != nil {
		failAutostart(out, fmt.Errorf("write autostart table: %w", err))
	}
}

func writeAutostartTable(w io.Writer, rows []autostart.Row) error {
	if len(rows) == 0 {
		_, err := fmt.Fprintln(w, "No local sessions found.")
		return err
	}
	const maxNameWidth = 40
	nameWidth := runewidth.StringWidth("NAME")
	for _, r := range rows {
		display := truncateWidth(termtext.Clean(r.Title), maxNameWidth)
		if dw := runewidth.StringWidth(display); dw > nameWidth {
			nameWidth = dw
		}
	}
	if _, err := fmt.Fprintf(w, "%s  %-9s  %-10s  %s\n", padRightWidth("NAME", nameWidth), "AUTOSTART", "SESSION", "BOOT"); err != nil {
		return err
	}
	for _, r := range rows {
		display := truncateWidth(termtext.Clean(r.Title), maxNameWidth)
		flagStr := "off"
		if r.Enabled {
			flagStr = "on"
		}
		if _, err := fmt.Fprintf(w, "%s  %-9s  %-10s  %s\n", padRightWidth(display, nameWidth), flagStr, r.Session, r.BootState); err != nil {
			return err
		}
	}
	return nil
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
	jsonOutput, quiet, quietShort := addAutostartOutputFlags(fs)
	setAutostartUsage(fs, "Usage: agent-deck autostart enable <id|title> [options]\n\nOpt a local, non-archived session into once-per-boot autostart.\nMatches only an exact session ID or unique exact title.\n\nOptions:\n")
	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}
	if fs.NArg() != 1 {
		fs.Usage()
		exitCLI(1)
	}

	out := NewCLIOutput(*jsonOutput, *quiet || *quietShort)
	resolvedProfile, store := mustAutostartProfileStore(out, profile)
	sessions, err := loadAutostartLocalSessions(resolvedProfile, nil)
	if err != nil {
		out.Error(err.Error(), ErrCodeNotFound)
		exitCLI(1)
	}

	res, err := store.Enable(fs.Arg(0), sessions)
	if err != nil {
		exitAutostartRefErr(out, err)
	}

	msg := fmt.Sprintf("Autostart enabled for %q (%s)", termtext.Clean(res.Title), res.ID)
	if res.AlreadyEnabled {
		msg = fmt.Sprintf("Autostart already enabled for %q (%s)", termtext.Clean(res.Title), res.ID)
	}
	var note string
	startOnNextBoot := false
	if info, ok := sessions[res.ID]; ok && !info.Exists {
		if info.AuthHeld {
			note = fmt.Sprintf("session is currently on auth hold and will be skipped until credentials are repaired (%s)", info.AuthRemedy)
			msg += "\nNote: " + note
		} else if info.DeliberatelyStopped || info.Status == string(session.StatusStopped) {
			if err := session.AllowAutostartOnStopped(res.ID); err != nil {
				failAutostart(out, fmt.Errorf("mark stopped session for next-boot autostart: %w", err))
			}
			startOnNextBoot = true
			note = "session is currently stopped and will start at the next boot"
			msg += "\nNote: " + note
		}
	}
	data := map[string]interface{}{
		"success": true, "profile": resolvedProfile, "id": res.ID,
		"title": res.Title, "autostart": true, "already_enabled": res.AlreadyEnabled,
	}
	if startOnNextBoot {
		data["start_on_next_boot"] = true
	}
	if note != "" {
		data["note"] = note
	}
	out.Success(msg, data)
}

func handleAutostartDisable(profile string, args []string) {
	fs := flag.NewFlagSet("autostart disable", flag.ContinueOnError)
	jsonOutput, quiet, quietShort := addAutostartOutputFlags(fs)
	setAutostartUsage(fs, "Usage: agent-deck autostart disable <id|title> [options]\n\nRemove a session from once-per-boot autostart.\nDoes not stop a running session; also clears stale deleted entries.\n\nOptions:\n")
	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}
	if fs.NArg() != 1 {
		fs.Usage()
		exitCLI(1)
	}

	out := NewCLIOutput(*jsonOutput, *quiet || *quietShort)
	resolvedProfile, store := mustAutostartProfileStore(out, profile)
	sessions, err := loadAutostartLocalSessions(resolvedProfile, nil)
	if err != nil {
		out.Error(err.Error(), ErrCodeNotFound)
		exitCLI(1)
	}

	res, err := store.Disable(fs.Arg(0), sessions)
	if err != nil {
		exitAutostartRefErr(out, err)
	}

	msg := fmt.Sprintf("Autostart disabled for %q (%s)", termtext.Clean(res.Title), res.ID)
	if res.MissingCleared {
		msg = fmt.Sprintf("Autostart disabled for %q (missing registration cleared)", termtext.Clean(res.Title))
	} else if !res.WasEnabled {
		msg = fmt.Sprintf("Autostart already disabled for %q (%s)", termtext.Clean(res.Title), res.ID)
	}
	out.Success(msg, map[string]interface{}{
		"success": true, "profile": resolvedProfile, "id": res.ID, "title": res.Title,
		"autostart": false, "was_enabled": res.WasEnabled, "missing_cleared": res.MissingCleared,
	})
}

func handleAutostartRun(profile string, args []string) {
	fs := flag.NewFlagSet("autostart run", flag.ContinueOnError)
	once := fs.Bool("once", false, "Run a single reconciliation pass without waiting for retries and exit")
	watch := fs.Bool("watch", false, "Keep polling continuously on --poll instead of exiting after the boot pass")
	allProfiles := fs.Bool("all-profiles", false, "Reconcile every existing profile with autostart entries")
	poll := fs.Duration("poll", autostart.DefaultPollInterval, "Interval between scan passes when --watch is set")
	retry := fs.Duration("retry", autostart.DefaultRetryInterval, "Minimum delay between failed start attempts for a session")
	maxAttempts := fs.Int("max-attempts", autostart.DefaultMaxAttempts, "Maximum start attempts per session per boot")
	jsonOutput := fs.Bool("json", false, "Output pass result as JSON (with --once)")

	setAutostartUsage(fs, "Usage: agent-deck autostart run [options]\n\nRun the opt-in, once-per-boot session autostart reconciler.\nConfirmed failures are retried up to --max-attempts with --retry backoff.\nStart intent is recorded before launching. An interrupted or uncertain\nstart is not repeated automatically during the same boot.\n\nOptions:\n")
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
				Provider:      cliAutostartProvider{profile: p, store: store},
				Starter:       cliAutostartStarter{profile: p},
				BootID:        autostartBootIDFunc,
				RetryInterval: *retry,
				MaxAttempts:   *maxAttempts,
				Log:           log,
			}
			res, err := rec.ReconcileOnce(ctx)
			results[p] = res
			if err != nil {
				log.Warn("autostart_profile_scan_failed", slog.String("profile", p), slog.String("error", err.Error()))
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
			failAutostart(out, err)
		}
		if *jsonOutput {
			out.Success("", map[string]interface{}{"success": true, "profiles": results})
			return
		}
		var started, already, queued, authHeld, failed int
		var authNotes []string
		for _, r := range results {
			started += r.Started
			already += r.AlreadyRunning
			queued += r.Queued
			authHeld += r.AuthHeld
			failed += r.Failed
			authNotes = append(authNotes, r.AuthHoldNotes...)
		}
		sort.Strings(authNotes)
		for _, note := range authNotes {
			fmt.Fprintf(os.Stderr, "Autostart skipped (auth hold): %s\n", termtext.Clean(note))
		}
		var extras []string
		if queued > 0 {
			extras = append(extras, fmt.Sprintf("queued=%d", queued))
		}
		if authHeld > 0 {
			extras = append(extras, fmt.Sprintf("auth_held=%d", authHeld))
		}
		if len(extras) > 0 {
			fmt.Printf("Autostart pass complete: started=%d already_running=%d %s failed=%d\n", started, already, strings.Join(extras, " "), failed)
		} else {
			fmt.Printf("Autostart pass complete: started=%d already_running=%d failed=%d\n", started, already, failed)
		}
		return
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	if *watch {
		lockPath, err := autostartDaemonLockPath(profile, *allProfiles)
		if err != nil {
			fmt.Fprintf(os.Stderr, "autostart run error: %v\n", err)
			exitCLI(1)
		}
		err = autostart.RunLoop(ctx, lockPath, *poll, log, func(loopCtx context.Context) error {
			_, stepErr := reconcile(loopCtx)
			return stepErr
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "autostart run error: %v\n", err)
			exitCLI(1)
		}
		return
	}

	// Default once-per-boot pass: runs immediately and retries only retryable
	// failures up to --max-attempts, then exits cleanly.
	printedAuthNotes := make(map[string]bool)
	err := autostart.RunBootPass(ctx, *retry, *maxAttempts, log, func(passCtx context.Context) (bool, error) {
		results, stepErr := reconcile(passCtx)
		retryable := false
		var newNotes []string
		for _, r := range results {
			if r.Retryable > 0 {
				retryable = true
			}
			for _, note := range r.AuthHoldNotes {
				if !printedAuthNotes[note] {
					printedAuthNotes[note] = true
					newNotes = append(newNotes, note)
				}
			}
		}
		sort.Strings(newNotes)
		for _, note := range newNotes {
			fmt.Fprintf(os.Stderr, "Autostart skipped (auth hold): %s\n", termtext.Clean(note))
		}
		return retryable, stepErr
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
	store   *autostart.Store
}

func (p cliAutostartProvider) selection() (*autostartSelection, error) {
	store := p.store
	if store == nil {
		var err error
		store, err = autostartStoreForProfile(p.profile)
		if err != nil {
			return nil, err
		}
	}
	// Registry writes use atomic replacement. Mutations revalidate this
	// snapshot under registry.lock after the potentially slow tmux probes.
	entries, err := store.ReadRegistry()
	if err != nil {
		return nil, err
	}
	return &autostartSelection{store: store, entries: entries}, nil
}

func (p cliAutostartProvider) ListLocalSessions(_ context.Context) (map[string]autostart.SessionInfo, error) {
	selection, err := p.selection()
	if err != nil {
		return nil, err
	}
	return loadAutostartLocalSessions(p.profile, selection)
}

// RefreshSession re-reads one session's persisted and live state right before
// spawning it so a concurrent manual stop, archive, or start is observed.
func (p cliAutostartProvider) RefreshSession(_ context.Context, id string) (autostart.SessionInfo, bool, error) {
	selection, err := p.selection()
	if err != nil {
		return autostart.SessionInfo{}, false, err
	}
	if _, ok := selection.entries[id]; !ok {
		return autostart.SessionInfo{}, false, nil
	}
	return loadAutostartSession(p.profile, id, selection)
}

type cliAutostartStarter struct {
	profile string
}

// shouldDropClaudeConfigDir reports whether autostart should strip an ambient
// CLAUDE_CONFIG_DIR before invoking `session start` for profile so config.toml
// (profile or global) always wins, cross-profile invocations do not inherit a
// different profile's account dir, and a worker-scratch path never leaks in.
func shouldDropClaudeConfigDir(profile string) bool {
	envDir := os.Getenv("CLAUDE_CONFIG_DIR")
	if envDir == "" {
		return false
	}
	if autostart.IsWorkerScratchPath(envDir) {
		return true
	}
	if callerProfile := strings.TrimSpace(os.Getenv("AGENTDECK_PROFILE")); callerProfile != "" && callerProfile != strings.TrimSpace(profile) {
		return true
	}
	cfg, err := session.ReloadUserConfig()
	if err != nil || cfg == nil {
		return false
	}
	return cfg.GetProfileClaudeConfigDir(profile) != "" || strings.TrimSpace(cfg.Claude.ConfigDir) != ""
}

// StartSession delegates to `agent-deck -p <profile> session start <id> --exact-id --no-queue --json`
// in a clean child environment (without inherited pane identity vars) so
// autostart inherits spawn verification, post-start sync, hooks, and group caps
// while parsing structured JSON outcomes.
func (s cliAutostartStarter) StartSession(ctx context.Context, id string) (autostart.StartOutcome, error) {
	rawExe, err := os.Executable()
	if err != nil {
		return autostart.StartOutcomeFailed, fmt.Errorf("resolve agent-deck binary: %w", err)
	}
	exe := installedExePath(rawExe)
	// #nosec G204 -- exe is this binary's own executable path; args are fixed CLI subcommands.
	cmd := autostartCommandContext(ctx, exe, "-p", s.profile, "session", "start", id, "--exact-id", "--no-queue", "--json")
	cmd.WaitDelay = 2 * time.Second
	cmd.Stdin = nil
	drop := []string{"AGENTDECK_INSTANCE_ID", "AGENT_DECK_SESSION_ID", "AGENTDECK_PROFILE"}
	if callerProfile := strings.TrimSpace(os.Getenv("AGENTDECK_PROFILE")); callerProfile != "" && callerProfile != strings.TrimSpace(s.profile) {
		drop = append(drop, "AGENTDECK_ACCOUNT", "CLAUDE_SECURESTORAGE_CONFIG_DIR")
	}
	if shouldDropClaudeConfigDir(s.profile) {
		drop = append(drop, "CLAUDE_CONFIG_DIR")
	}
	cmd.Env = childenv.ForSelfReexec(drop...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return autostart.StartOutcomeFailed, fmt.Errorf("launch session start: %w", err)
	}
	runErr := cmd.Wait()
	if ctx.Err() == context.DeadlineExceeded && runErr != nil && !errors.Is(runErr, exec.ErrWaitDelay) {
		runErr = ctx.Err()
	}
	return parseSessionStartOutcome(stdout.Bytes(), stderr.Bytes(), runErr)
}

// parseSessionStartOutcome maps the JSON output and exit status of
// `agent-deck session start <id> --json` to a structured StartOutcome.
func parseSessionStartOutcome(stdout, stderr []byte, runErr error) (autostart.StartOutcome, error) {
	var payload struct {
		Success *bool  `json:"success"`
		Status  string `json:"status"`
		Reason  string `json:"reason"`
		Error   string `json:"error"`
	}
	var exitErr *exec.ExitError
	if errors.Is(runErr, context.DeadlineExceeded) || (errors.As(runErr, &exitErr) && exitErr.ExitCode() < 0) {
		return autostart.StartOutcomeUncertain, fmt.Errorf("session start interrupted: %w", runErr)
	}

	parsed := json.Unmarshal(bytes.TrimSpace(stdout), &payload) == nil
	if parsed && payload.Success != nil && *payload.Success && strings.TrimSpace(payload.Error) == "" {
		if strings.EqualFold(payload.Status, "queued") {
			return autostart.StartOutcomeQueued, nil
		}
		return autostart.StartOutcomeStarted, nil
	}

	var errDetail string
	if parsed {
		errDetail = strings.TrimSpace(payload.Error)
	}
	if errDetail == "" {
		errDetail = strings.TrimSpace(string(stderr))
	}
	if errDetail == "" {
		errDetail = strings.TrimSpace(string(stdout))
	}
	low := strings.TrimPrefix(strings.ToLower(errDetail), "error: ")
	if strings.HasPrefix(low, "session '") && strings.HasSuffix(low, " is already running") {
		return autostart.StartOutcomeAlreadyRunning, nil
	}
	if low == "failed to save session state" || strings.HasPrefix(low, "failed to save session state:") {
		return autostart.StartOutcomeSpawnedUnsaved, fmt.Errorf("session started but state save failed: %s", truncateWidth(termtext.Clean(errDetail), 200))
	}
	if parsed && strings.EqualFold(strings.TrimSpace(payload.Reason), "spawn_unverified") {
		if runErr == nil {
			runErr = errors.New("spawn verification inconclusive")
		}
		if errDetail != "" {
			return autostart.StartOutcomeUncertain, fmt.Errorf("session start unverified: %w (%s)", runErr, truncateWidth(termtext.Clean(errDetail), 200))
		}
		return autostart.StartOutcomeUncertain, fmt.Errorf("session start unverified: %w", runErr)
	}
	if runErr == nil {
		runErr = errors.New("missing valid success response")
	}
	if errDetail != "" {
		return autostart.StartOutcomeFailed, fmt.Errorf("session start failed: %w (%s)", runErr, truncateWidth(termtext.Clean(errDetail), 200))
	}
	return autostart.StartOutcomeFailed, fmt.Errorf("session start failed: %w", runErr)
}
