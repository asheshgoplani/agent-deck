package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/comms"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

type errorTrackingWriter struct {
	io.Writer
	err error
}

func (w *errorTrackingWriter) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	n, err := w.Writer.Write(p)
	if err != nil {
		w.err = err
	}
	return n, err
}

// handleInbox is the dispatch entry for `agent-deck inbox <session-id>`. It
// drains the per-conductor inbox file that the transition notifier commits
// completions to (issue #1225). The bare form is the legacy raw read+truncate
// (at-most-once); the `drain` subcommand is the durable consumer path. See
// internal/session/inbox.go.
func handleInbox(profile string, args []string) {
	if helpRequested(args) {
		switch args[0] {
		case "export":
			printInboxExportUsage(os.Stdout)
		case "writer-status":
			printInboxWriterStatusUsage(os.Stdout)
		default:
			printInboxUsage(os.Stdout)
		}
		return
	}
	if err := runInboxWithProfile(os.Stdout, args, profile); err != nil {
		fmt.Fprintln(os.Stderr, err)
		exitCLI(inboxExitCode(err))
	}
}

func printInboxUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: agent-deck inbox <session-id> (a title or self also works; reads and clears)")
	fmt.Fprintln(w, "       agent-deck inbox drain [--json] [--strict] [--ack FINGERPRINT] [<session-id>|self]")
	fmt.Fprintln(w, "       agent-deck inbox export [--json] [--profile <name>] [--after '<cursor-json>' [--with-writer]]")
	fmt.Fprintln(w, "       agent-deck inbox cursor [--json] [<remote>]")
	fmt.Fprintln(w, "       agent-deck inbox writer-status [--json]")
	fmt.Fprintln(w, "       agent-deck inbox peek [--json] [--pending] [<session-id>|self]")
	fmt.Fprintln(w, "       agent-deck inbox stats [--json] [--all] [<session-id>|self]")
	fmt.Fprintln(w, "       agent-deck inbox dead-letter <list|show|retry|purge>")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Drain pending completion events from the parent's durable outbox.")
	fmt.Fprintln(w, "The `drain` form (issue #1225) preserves distinct turns per child and")
	fmt.Fprintln(w, "dedups re-delivery via turn_fingerprint; run it first on every")
	fmt.Fprintln(w, "heartbeat. With --ack, consume only the specified turn_fingerprint from inbox peek --pending --json.")
	fmt.Fprintln(w, "The `export` form (issue #1948) READS this host's completion and")
	fmt.Fprintln(w, "transition records without consuming anything; it is what a")
	fmt.Fprintln(w, "conductor on another machine runs over ssh via `remote drain`.")
	fmt.Fprintln(w, "The `writer-status` form reports whether a notify-daemon is")
	fmt.Fprintln(w, "actually recording transitions here — without it, an empty export")
	fmt.Fprintln(w, "cannot be told apart from a host where nothing has been watching.")
	fmt.Fprintln(w, "The `dead-letter` family safely inspects, retries, or purges terminal")
	fmt.Fprintln(w, "delivery failures; run `agent-deck inbox dead-letter help` for details.")
}

func printInboxExportUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: agent-deck inbox export [--json] [--profile <name>] [--after '<cursor-json>' [--with-writer]]")
	fmt.Fprintln(w, "Print this host's completion/transition records without consuming them.")
	fmt.Fprintln(w, "Only records of one profile are exported: --profile, else the invoking profile")
	fmt.Fprintln(w, "(-p). A --profile that differs from -p is an error.")
	fmt.Fprintln(w, "--after (requires --json) returns only what the cursor does not hold yet:")
	fmt.Fprintln(w, "turn-journal lines past each child's seq, changed completion-ledger entries")
	fmt.Fprintln(w, "and _unowned records past its read position, as")
	fmt.Fprintln(w, "{\"records\":[...],\"cursor_next\":{...}}; --with-writer adds \"writer\".")
	fmt.Fprintln(w, "The cursor is the cursor_next of the previous call; \"-\" reads it from stdin.")
}

func printInboxWriterStatusUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: agent-deck inbox writer-status [--json]")
	fmt.Fprintln(w, "Report whether a notify-daemon is recording transitions on this host.")
}

type inboxTargetNotFoundError struct{ identifier string }

func (e *inboxTargetNotFoundError) Error() string {
	return fmt.Sprintf("Error: inbox drain target %q could not be resolved. Nothing was drained; this is NOT an empty inbox.", e.identifier)
}

type inboxTargetAmbiguousError struct{ message string }

func (e *inboxTargetAmbiguousError) Error() string {
	return "Error: inbox drain target is ambiguous. Nothing was drained.\n" + e.message
}

type inboxProfileCorruptError struct {
	profiles []profileLoadError
}

func (e *inboxProfileCorruptError) Error() string {
	var failures []string
	for _, failure := range e.profiles {
		failures = append(failures, fmt.Sprintf("profile %q: %v", failure.profile, failure.err))
	}
	return fmt.Sprintf("Error: inbox drain resolution aborted because these profiles could not be read: %s. Nothing was drained.", strings.Join(failures, "; "))
}

func (e *inboxProfileCorruptError) Unwrap() []error {
	errs := make([]error, 0, len(e.profiles))
	for _, failure := range e.profiles {
		errs = append(errs, failure.err)
	}
	return errs
}

type profileLoadError struct {
	profile string
	err     error
}

func newInboxProfileCorruptError(profile string, err error) *inboxProfileCorruptError {
	return &inboxProfileCorruptError{profiles: []profileLoadError{{profile: profile, err: err}}}
}

func unreadableProfilesNote(failures []profileLoadError) string {
	if len(failures) == 0 {
		return ""
	}
	var profiles []string
	for _, failure := range failures {
		profiles = append(profiles, fmt.Sprintf("%q", failure.profile))
	}
	return fmt.Sprintf("\nUnreadable profiles encountered during resolution: %s.", strings.Join(profiles, ", "))
}

type deadLettersPendingError struct{ count int }

func (e *deadLettersPendingError) Error() string {
	return fmt.Sprintf("inbox drain incomplete: %d dead-lettered event(s) require attention", e.count)
}

// inboxExitCode is the drain-resolution contract (#1991, extended): 2 means the
// target does not exist, 3 means the supplied title/prefix is ambiguous, 4 means
// the drain ran but dead-lettered events remain and require attention, and 1 is
// a storage, usage, or drain failure. Resolution failures never drain events.
func inboxExitCode(err error) int {
	var notFound *inboxTargetNotFoundError
	if errors.As(err, &notFound) {
		return 2
	}
	var ambiguous *inboxTargetAmbiguousError
	if errors.As(err, &ambiguous) {
		return 3
	}
	var pending *deadLettersPendingError
	if errors.As(err, &pending) {
		return 4
	}
	return 1
}

func runInboxWithProfile(stdout io.Writer, args []string, explicitProfile string) (retErr error) {
	tracked := &errorTrackingWriter{Writer: stdout}
	stdout = tracked
	defer func() {
		if retErr == nil && tracked.err != nil {
			retErr = fmt.Errorf("write inbox output: %w", tracked.err)
		}
	}()
	if len(args) > 0 && args[0] == "dead-letter" {
		return runInboxDeadLetter(stdout, args[1:])
	}
	if len(args) > 0 && args[0] == "drain" {
		return runInboxDrain(stdout, args[1:], explicitProfile)
	}
	if len(args) > 0 && args[0] == "export" {
		return runInboxExport(stdout, args[1:], explicitProfile)
	}
	if len(args) > 0 && args[0] == "writer-status" {
		return runInboxWriterStatus(stdout, args[1:])
	}
	if len(args) > 0 && args[0] == "cursor" {
		return runInboxCursor(stdout, args[1:])
	}
	if len(args) > 0 && args[0] == "stats" {
		return runInboxStats(stdout, args[1:], explicitProfile)
	}
	if len(args) > 0 && args[0] == "peek" {
		return runInboxPeek(stdout, args[1:], explicitProfile)
	}

	fs := flag.NewFlagSet("inbox", flag.ContinueOnError)
	fs.Usage = func() { printInboxUsage(stdout) }
	if err := fs.Parse(normalizeArgs(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return fmt.Errorf("expected exactly one session id argument")
	}
	// Resolve the target exactly as `inbox drain` does: a title, short id or
	// `self` reaches the real inbox, and an unknown name is an error (exit 2),
	// never "No pending events."
	sessionID, err := resolveDrainTarget(fs.Args())
	if err != nil {
		return err
	}
	sessionID, err = resolveInboxDrainSessionInProfile(sessionID, explicitProfile)
	if err != nil {
		return err
	}

	events, err := session.ReadAndTruncateInbox(sessionID)
	if err != nil {
		return fmt.Errorf("read inbox: %w", err)
	}
	printInboxEvents(stdout, events)
	return nil
}

// runInboxDeadLetterRetry and runInboxDeadLetterPurge are the #2062 management
// subcommands; runInboxDeadLetter in inbox_deadletter_cmd.go dispatches to them.
func runInboxDeadLetterRetry(stdout io.Writer, args []string) error {
	fs := flag.NewFlagSet("inbox dead-letter retry", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "output JSON")
	fs.SetOutput(stdout)
	if err := fs.Parse(normalizeArgs(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: agent-deck inbox dead-letter retry [--json] <record-id>")
	}
	id := fs.Arg(0)
	target, err := session.RetryDeadLetter(id)
	if err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(stdout).Encode([]session.DeadLetterActionOutcome{
			{ID: id, Action: "retry", Outcome: "delivered", Reason: "delivered to inbox " + target},
		})
	}
	fmt.Fprintf(stdout, "Delivered dead-letter record %s to inbox %s.\n", id, target)
	return nil
}

func runInboxDeadLetterPurge(stdout io.Writer, args []string) error {
	fs := flag.NewFlagSet("inbox dead-letter purge", flag.ContinueOnError)
	olderThan := fs.Duration("older-than", 0, "purge records older than this duration")
	yes := fs.Bool("yes", false, "confirm an unbounded purge")
	asJSON := fs.Bool("json", false, "output JSON")
	fs.SetOutput(stdout)
	if err := fs.Parse(normalizeArgs(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("inbox dead-letter purge accepts no arguments")
	}
	if *olderThan < 0 {
		return fmt.Errorf("--older-than must be a positive duration")
	}
	var results []session.DeadLetterActionOutcome
	var err error
	if *olderThan > 0 {
		results, err = session.PurgeDeadLettersOlderThan(time.Now().Add(-*olderThan))
	} else if *yes {
		results, err = session.PurgeAllDeadLetters()
	} else {
		return fmt.Errorf("refusing unbounded purge: pass --yes or a positive --older-than duration")
	}
	if err != nil {
		return fmt.Errorf("purge dead letters: %w", err)
	}
	if *asJSON {
		if results == nil {
			results = []session.DeadLetterActionOutcome{}
		}
		return json.NewEncoder(stdout).Encode(results)
	}
	removed, skipped := 0, 0
	for _, r := range results {
		switch r.Outcome {
		case "removed":
			removed++
		case "skipped":
			skipped++
		}
	}
	fmt.Fprintf(stdout, "Purged %d dead-letter record(s); skipped %d _unowned record(s) (%s).\n", removed, skipped, session.UnownedPurgeSkipReason)
	return nil
}

// runInboxDrain consumes all pending turns or one explicitly acknowledged turn.
func runInboxDrain(stdout io.Writer, args []string, explicitProfile string) error {
	fs := flag.NewFlagSet("inbox drain", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "emit the drained events as a JSON array")
	strict := fs.Bool("strict", false, "exit 4 when any dead-lettered or _unowned record exists")
	var ack string
	fs.Func("ack", "consume only this turn fingerprint from inbox peek --pending --json", func(value string) error {
		if ack != "" || strings.TrimSpace(value) == "" {
			return fmt.Errorf("expected a single nonempty fingerprint")
		}
		ack = value
		return nil
	})
	fs.Usage = func() {
		fmt.Fprintln(stdout, "Usage: agent-deck inbox drain [--json] [--strict] [--ack FINGERPRINT] [<session-id>|self]")
		fmt.Fprintln(stdout, "--ack consumes only the matching turn from inbox peek --pending --json. A missing turn returns no events.")
		fmt.Fprintln(stdout, "With no id (or 'self'), drains the caller's own session.")
		fmt.Fprintln(stdout, "Full session IDs resolve across all profiles; titles and shortened IDs")
		fmt.Fprintln(stdout, "resolve only within the effective profile.")
		fmt.Fprintln(stdout, "If a full ID exists in multiple profiles, qualify it with global -p/--profile.")
	}
	if err := fs.Parse(normalizeArgs(fs, args)); err != nil {
		return err
	}
	sessionID, err := resolveDrainTarget(fs.Args())
	if err != nil {
		fs.Usage()
		return err
	}
	sessionID, err = resolveInboxDrainSessionInProfile(sessionID, explicitProfile)
	if err != nil {
		return err
	}
	if caller := callerSessionID(); caller != "" {
		session.SpoolCommsCall(caller, comms.CallInboxDrain, sessionID)
	}

	var events, withdrawn []session.TransitionNotificationEvent
	if ack == "" {
		events, withdrawn, err = session.DrainInboxForParentReport(sessionID)
	} else {
		events, err = session.DrainInboxForParentWhere(sessionID, func(pending []session.TransitionNotificationEvent) []session.TransitionNotificationEvent {
			for _, event := range pending {
				fp := event.TurnFingerprint
				if fp == "" {
					fp = session.TurnFingerprint(event)
				}
				if fp == ack {
					return []session.TransitionNotificationEvent{event}
				}
			}
			return nil
		})
	}
	if err != nil {
		return fmt.Errorf("drain inbox: %w", err)
	}

	if *asJSON {
		if events == nil {
			events = []session.TransitionNotificationEvent{}
		}
		enc := json.NewEncoder(stdout)
		if err := enc.Encode(events); err != nil {
			return err
		}
	} else {
		printInboxEvents(stdout, events)
	}
	reportWithdrawnRecords(os.Stderr, withdrawn, *asJSON)
	// Issue #2834: only the notify-daemon writes these records. With none
	// running, an empty drain is not "nothing finished", so say so. Text mode
	// prints it with the drain; --json keeps stdout the bare array.
	if note := noNotifyDaemonNote(session.ReadWriterStatus()); note != "" {
		if *asJSON {
			fmt.Fprintln(os.Stderr, "WARNING: "+note)
		} else {
			fmt.Fprintln(stdout, "WARNING: "+note)
		}
	}

	// Messaging audit P1-4 (#2101): a dead letter is parked, not pending
	// delivery, and nothing can ack it yet, so it must not turn every
	// heartbeat drain into a failure. Print the per-store counts; exit 4 only
	// when the caller asked for it with --strict.
	counts, err := session.CountDeadLetterStores()
	if err != nil {
		return fmt.Errorf("count dead letters: %w", err)
	}
	if total := counts.Total(); total > 0 {
		if !*asJSON {
			fmt.Fprintf(stdout, "WARNING: %d dead-lettered event(s) require attention (dead-letter: %d, _unowned: %d); see 'agent-deck inbox dead-letter list'.\n",
				total, counts.DeadLetter, counts.Unowned)
		}
		if *strict {
			return &deadLettersPendingError{count: total}
		}
	}
	return nil
}

// noNotifyDaemonNote is the one sentence the parent-facing surfaces (inbox
// drain, the fleet line) print when no notify-daemon is writing completion
// records on this host (#2834), or "" when one is.
func noNotifyDaemonNote(ws session.WriterStatus) string {
	if ws.Running {
		return ""
	}
	return "no notify-daemon running; completions are not being recorded, so an empty drain or 0 done does not mean nothing finished. Start one with `agent-deck notify-daemon` (`agent-deck conductor setup` installs it as a service)."
}

// reportWithdrawnRecords logs the records a drain retired unshown because
// the parent already read the result they announce. It goes to stderr so
// stdout stays the delivered records (a JSON array with --json, unchanged
// for every consumer): one line "withdrawn N ..." in text mode, one JSON
// object {"withdrawn": N, "withdrawn_records": [...]} with --json. Nothing
// is printed when nothing was withdrawn.
func reportWithdrawnRecords(w io.Writer, withdrawn []session.TransitionNotificationEvent, asJSON bool) {
	if len(withdrawn) == 0 {
		return
	}
	type withdrawnRecord struct {
		Child    string `json:"child_session_id"`
		Title    string `json:"child_title,omitempty"`
		TurnUUID string `json:"turn_uuid"`
	}
	records := make([]withdrawnRecord, 0, len(withdrawn))
	names := make([]string, 0, len(withdrawn))
	for _, ev := range withdrawn {
		records = append(records, withdrawnRecord{Child: ev.ChildSessionID, Title: ev.ChildTitle, TurnUUID: ev.TurnUUID})
		names = append(names, ev.ChildSessionID+"@"+ev.TurnUUID)
	}
	if asJSON {
		_ = json.NewEncoder(w).Encode(map[string]any{"withdrawn": len(records), "withdrawn_records": records})
		return
	}
	fmt.Fprintf(w, "withdrawn %d record(s) already read with session output: %s\n", len(records), strings.Join(names, ", "))
}

func resolveInboxDrainSession(identifier string) (string, error) {
	return resolveInboxDrainSessionInProfile(identifier, "")
}

func resolveInboxDrainSessionInProfile(identifier, explicitProfile string) (string, error) {
	// Check exact IDs in every profile before applying the profile-local
	// flexible resolver. Do not assume registry uniqueness: draining is
	// destructive, so duplicate full IDs must fail closed and name every
	// profile that must be disambiguated.
	profiles, err := session.ListProfiles()
	if err != nil {
		return "", fmt.Errorf("list profiles: %w", err)
	}
	effectiveProfile := explicitProfile
	if effectiveProfile == "" {
		effectiveProfile, err = session.ResolveProfileForStorage("")
		if err != nil {
			return "", fmt.Errorf("resolve effective profile: %w", err)
		}
	}
	return resolveInboxDrainSessionInProfiles(identifier, effectiveProfile, explicitProfile != "", profiles)
}

// resolveInboxDrainSessionInProfiles performs the destructive resolver's
// global exact-ID pass while retaining title matches from the effective
// profile. ResolveSession sees one profile and gives a full ID precedence
// over a title there; that is unsafe here when a title in this profile is
// literally the full ID of a session in another one.
func resolveInboxDrainSessionInProfiles(identifier, effectiveProfile string, explicitlyQualified bool, profiles []string) (string, error) {
	type candidate struct {
		profile string
		inst    *session.Instance
	}
	var exactIDs, titleMatches []candidate
	var loadFailures []profileLoadError
	for _, profile := range profiles {
		profileInstances, loadErr := loadSessionInstances(profile)
		if loadErr != nil {
			// Keep scanning readable stores: a provable ambiguity takes precedence
			// over an unreadable store, independent of profile directory order.
			loadFailures = append(loadFailures, profileLoadError{profile: profile, err: loadErr})
			continue
		}
		for _, inst := range profileInstances {
			if inst.ID == identifier {
				exactIDs = append(exactIDs, candidate{profile: profile, inst: inst})
			}
			if profile == effectiveProfile && inst.Title == identifier {
				titleMatches = append(titleMatches, candidate{profile: profile, inst: inst})
			}
		}
	}

	var conflictingTitles []candidate
	for _, title := range titleMatches {
		if title.inst.ID != identifier {
			conflictingTitles = append(conflictingTitles, title)
		}
	}
	if len(exactIDs) > 0 && len(conflictingTitles) > 0 {
		var named []string
		for _, match := range append(exactIDs, conflictingTitles...) {
			named = append(named, fmt.Sprintf("%s (%s, profile %q)", match.inst.Title, match.inst.ID, match.profile))
		}
		return "", &inboxTargetAmbiguousError{message: fmt.Sprintf(
			"%q is both a full session ID and another session's exact title:\n  - %s\nRename the title or use -p/--profile only if it uniquely identifies the intended session.%s",
			identifier, strings.Join(named, "\n  - "), unreadableProfilesNote(loadFailures))}
	}
	if len(exactIDs) > 1 {
		if explicitlyQualified {
			var qualified []candidate
			for _, match := range exactIDs {
				if match.profile == effectiveProfile {
					qualified = append(qualified, match)
				}
			}
			if len(qualified) == 1 {
				if len(loadFailures) > 0 {
					return "", &inboxProfileCorruptError{profiles: loadFailures}
				}
				return identifier, nil
			}
		}
		var exactProfiles []string
		for _, match := range exactIDs {
			exactProfiles = append(exactProfiles, match.profile)
		}
		return "", &inboxTargetAmbiguousError{message: fmt.Sprintf(
			"Full session ID %q exists in profiles %s. Use -p/--profile to choose one.%s",
			identifier, strings.Join(exactProfiles, ", "), unreadableProfilesNote(loadFailures))}
	}
	if len(loadFailures) > 0 {
		return "", &inboxProfileCorruptError{profiles: loadFailures}
	}
	if len(exactIDs) == 1 {
		if explicitlyQualified && exactIDs[0].profile != effectiveProfile {
			return "", &inboxTargetNotFoundError{identifier: identifier}
		}
		return identifier, nil
	}

	return resolveInboxDrainSessionLocally(identifier, effectiveProfile)
}

func resolveInboxDrainSessionLocally(identifier, profile string) (string, error) {
	instances, releaseStore, err := openSessionInstances(profile)
	defer releaseStore()
	if err != nil {
		return "", newInboxProfileCorruptError(profile, err)
	}
	inst, errMsg, errCode := ResolveSession(identifier, instances)
	if inst == nil {
		if errCode == ErrCodeAmbiguous {
			return "", &inboxTargetAmbiguousError{message: errMsg}
		}
		return "", &inboxTargetNotFoundError{identifier: identifier}
	}
	return inst.ID, nil
}

// resolveDrainTarget returns the session id to drain. With no positional arg,
// or the literal "self", it resolves the caller's OWN session (audit B7) — the
// conductor template runs `agent-deck inbox drain self` as heartbeat step 1.
func resolveDrainTarget(args []string) (string, error) {
	switch len(args) {
	case 0:
		return resolveSelfSessionID()
	case 1:
		if strings.EqualFold(strings.TrimSpace(args[0]), "self") {
			return resolveSelfSessionID()
		}
		return args[0], nil
	default:
		return "", fmt.Errorf("expected at most one session id argument")
	}
}

// resolveSelfSessionID resolves the caller's own session id robustly across
// worktree / sandbox / cron contexts (audit B7). It prefers AGENTDECK_INSTANCE_ID
// (always injected into agent-deck-managed sessions, and the only signal that
// survives when there is no tmux — worktrees, sandboxes, cron heartbeats), then
// AGENT_DECK_SESSION_ID, and only falls back to the tmux session name last.
func resolveSelfSessionID() (string, error) {
	for _, v := range []string{
		os.Getenv("AGENTDECK_INSTANCE_ID"),
		os.Getenv("AGENT_DECK_SESSION_ID"),
	} {
		if s := strings.TrimSpace(v); s != "" {
			return s, nil
		}
	}
	if inst := selfInstanceByTmuxName(currentAgentDeckTmuxName()); inst != nil {
		return inst.ID, nil
	}
	return "", fmt.Errorf("no session id given and could not resolve the current session " +
		"(set AGENTDECK_INSTANCE_ID, run inside an agent-deck tmux session, or pass an explicit id)")
}

// selfInstanceByTmuxName finds the session that owns the tmux session name,
// looking in the effective profile first and then the others. The name ends in
// a random suffix, not the session ID, so it is matched whole.
func selfInstanceByTmuxName(name string) *session.Instance {
	if name == "" {
		return nil
	}
	effective := session.GetEffectiveProfile("")
	profiles := []string{effective}
	if all, err := session.ListProfiles(); err == nil {
		for _, p := range all {
			if p != effective {
				profiles = append(profiles, p)
			}
		}
	}
	for _, profile := range profiles {
		storage, instances, _, err := loadSessionData(profile)
		if err != nil {
			continue
		}
		_ = storage.Close()
		if inst := instanceOwningTmuxName(name, instances); inst != nil {
			return inst
		}
	}
	return nil
}

// runInboxExport is the issue #1948 remote-side READ: it prints this host's
// completion and transition records WITHOUT consuming them, so a conductor on
// another machine can pull them over ssh (`agent-deck remote drain <remote>`)
// and write them into its own inbox.
//
// Non-destructive is the contract, not a side effect: two conductors draining
// this host must both get the records, and this host's own conductor must still
// find its inbox exactly as it left it.
// inboxExportStdin is where `inbox export --after -` reads its cursor; a test
// seam.
var inboxExportStdin = func() io.Reader { return os.Stdin }

// maxInboxExportCursorBytes bounds the cursor read from stdin (one entry per
// remote child active within the talkback horizon, about 80 bytes each).
const maxInboxExportCursorBytes = 64 << 20

func runInboxExport(stdout io.Writer, args []string, explicitProfile string) error {
	fs := flag.NewFlagSet("inbox export", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "emit the records as a JSON array")
	scope := fs.String("profile", "", "export only this profile's records (default: the invoking profile)")
	after := fs.String("after", "", "incremental export: only records past this cursor JSON, or - to read it from stdin (wrapped with cursor_next)")
	withWriter := fs.Bool("with-writer", false, "with --after: include the writer status in the reply")
	fs.Usage = func() { printInboxExportUsage(stdout) }
	if err := fs.Parse(normalizeArgs(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return fmt.Errorf("inbox export takes no positional arguments")
	}
	profile, err := inboxExportProfile(*scope, explicitProfile)
	if err != nil {
		return err
	}
	// A read: an unknown profile is refused, not exported as empty (#3579).
	requireExistingProfile(profile)
	afterSet := false
	fs.Visit(func(f *flag.Flag) { afterSet = afterSet || f.Name == "after" })
	if afterSet {
		if !*asJSON {
			return fmt.Errorf("inbox export --after requires --json")
		}
		raw := *after
		if raw == "-" {
			// The cursor grows with the remote's fleet; stdin has no argv cap.
			b, err := io.ReadAll(io.LimitReader(inboxExportStdin(), maxInboxExportCursorBytes+1))
			if err != nil {
				return fmt.Errorf("inbox export --after -: read cursor from stdin: %w", err)
			}
			if len(b) > maxInboxExportCursorBytes {
				return fmt.Errorf("inbox export --after -: cursor larger than %d bytes", maxInboxExportCursorBytes)
			}
			raw = string(b)
		}
		cursor, err := session.ParseRemoteCursor(raw)
		if err != nil {
			return err
		}
		exp, err := session.ExportRecordsAfter(profile, cursor)
		if err != nil {
			return fmt.Errorf("export inbox records: %w", err)
		}
		if *withWriter {
			ws := session.ReadWriterStatus()
			exp.Writer = &ws
		}
		return json.NewEncoder(stdout).Encode(exp)
	}
	if *withWriter {
		return fmt.Errorf("inbox export --with-writer requires --after")
	}

	records, err := session.ExportPendingRecords(profile)
	if err != nil {
		return fmt.Errorf("export inbox records: %w", err)
	}

	if *asJSON {
		if records == nil {
			records = []session.TransitionNotificationEvent{}
		}
		return json.NewEncoder(stdout).Encode(records)
	}

	if len(records) == 0 {
		fmt.Fprintln(stdout, "No records.")
		return nil
	}
	printInboxEventLines(stdout, records)
	fmt.Fprintf(stdout, "\nExported %d record(s). Nothing was consumed.\n", len(records))
	return nil
}

// inboxExportProfile is the one profile an export is scoped to (#2539): the
// --profile flag, else the invoking profile. The host-wide inbox, journal and
// ledger directories hold every profile's records, so there is no unscoped
// export, and a --profile that disagrees with -p is refused rather than
// silently preferring one of them.
func inboxExportProfile(flagProfile, explicitProfile string) (string, error) {
	flagProfile, explicitProfile = strings.TrimSpace(flagProfile), strings.TrimSpace(explicitProfile)
	if flagProfile != "" {
		if explicitProfile != "" && explicitProfile != flagProfile {
			return "", fmt.Errorf("inbox export: --profile %q disagrees with -p %q", flagProfile, explicitProfile)
		}
		return flagProfile, nil
	}
	profile, err := session.ResolveProfileForStorage(explicitProfile)
	if err != nil {
		return "", fmt.Errorf("inbox export: resolve profile: %w", err)
	}
	if strings.TrimSpace(profile) == "" {
		return "", fmt.Errorf("inbox export: no profile to scope the export to")
	}
	return profile, nil
}

// runInboxWriterStatus answers the question an empty export cannot: is anything
// on this host actually recording session transitions?
//
// FINDING A of the 2026-08-20 field test. Records are written only by the
// notify-daemon, so on a host without one every drain returns empty and reads as
// "all caught up". Three field rounds were spent before anyone suspected the
// writer rather than the reader.
func runInboxWriterStatus(stdout io.Writer, args []string) error {
	fs := flag.NewFlagSet("inbox writer-status", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "emit the status as JSON")
	fs.Usage = func() { printInboxWriterStatusUsage(stdout) }
	if err := fs.Parse(normalizeArgs(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return fmt.Errorf("inbox writer-status takes no positional arguments")
	}

	status := session.ReadWriterStatus()
	if *asJSON {
		return json.NewEncoder(stdout).Encode(status)
	}
	if status.Running {
		fmt.Fprintf(stdout, "writer: RUNNING (heartbeat %ds ago)\n", status.AgeSeconds)
	} else {
		fmt.Fprintln(stdout, "writer: NOT RUNNING")
	}
	fmt.Fprintln(stdout, status.Detail)
	return nil
}

func printInboxEvents(stdout io.Writer, events []session.TransitionNotificationEvent) {
	if len(events) == 0 {
		fmt.Fprintln(stdout, "No pending events.")
		return
	}
	printInboxEventLines(stdout, events)
	fmt.Fprintf(stdout, "\nDrained %d event(s).\n", len(events))
}

// printInboxEventLines renders one line per event. Shared by the drain and the
// #1948 export so the two never drift into two spellings of one record.
func printInboxEventLines(stdout io.Writer, events []session.TransitionNotificationEvent) {
	for _, ev := range events {
		fmt.Fprintf(stdout, "%s  child=%s title=%q profile=%s",
			ev.Timestamp.Format("2006-01-02T15:04:05Z07:00"),
			ev.ChildSessionID,
			ev.ChildTitle,
			ev.Profile,
		)
		// A completion carries no from→to flip; printing a bare arrow for it
		// (as this line always did) reads like a lost status.
		if ev.Kind != "" {
			fmt.Fprintf(stdout, " %s=%s", ev.Kind, ev.DoneStatus)
		} else {
			fmt.Fprintf(stdout, " %s→%s", ev.FromStatus, ev.ToStatus)
		}
		// #1948: a pulled record's host is the one fact a cross-machine record
		// would otherwise lose.
		if ev.SourceRemote != "" {
			fmt.Fprintf(stdout, " remote=%s", ev.SourceRemote)
		}
		if ev.Tier != "" {
			fmt.Fprintf(stdout, " tier=%s trigger=%s", ev.Tier, ev.Trigger)
		}
		// Comms redesign PR5: a reply to the drainer's own tagged send.
		if ev.TargetKind == session.InboxTargetKindReply {
			fmt.Fprintf(stdout, " reply from=%s", ev.ChildSessionID)
		}
		fmt.Fprintln(stdout)
		// Issue #2469: the record carries the child's text so the reader
		// (a conductor's heartbeat drain) does not re-read the child.
		if text := strings.TrimSpace(ev.Text); text != "" {
			for _, line := range strings.Split(text, "\n") {
				fmt.Fprintf(stdout, "    %s\n", line)
			}
		}
	}
}
