package session

import (
	"encoding/json"
	"fmt"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/safeio"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// SpawnFailureRecord captures why a session's initial process died at or shortly
// after spawn. Issue #1580: when a custom command (e.g. a broken
// `codex.command` npx wrapper) exits immediately, tmux tears the whole session
// down and takes the pane output with it. Status detection later only sees
// "tmux session missing" → StatusError, so the TUI shows a bare "error" with no
// preview and nothing in the logs. This record is written to disk as a durable
// sidecar the moment the death is observed, so the failure survives the process
// boundary and can be surfaced in the preview pane, `session show`, and the
// lifecycle log.
type SpawnFailureRecord struct {
	InstanceID  string `json:"instance_id"`
	Tool        string `json:"tool"`
	Command     string `json:"command,omitempty"`
	Reason      string `json:"reason"`                 // tmux_start_failed | spawn_died_fast | prepare_failed | "tool not found on PATH: <tool> (searched: <the pane's PATH>)"
	DyingOutput string `json:"dying_output,omitempty"` // last pane snapshot captured while alive
	ElapsedMs   int64  `json:"elapsed_ms"`             // ms from spawn to observed death (0 for tmux_start_failed)
	Timestamp   int64  `json:"ts"`
}

// spawnFailureDir returns <data>/runtime/spawn-failure, falling back to a temp
// path when the data dir cannot be resolved (mirrors GetSessionIDLifecycleLogPath).
func spawnFailureDir() string {
	path, err := runtimeDataPath("spawn-failure")
	if err != nil {
		return tempAgentDeckPath("runtime", "spawn-failure")
	}
	return path
}

// spawnFailureRecordPath returns the sidecar path for one instance.
func spawnFailureRecordPath(instanceID string) string {
	return filepath.Join(spawnFailureDir(), instanceID+".json")
}

// writeSpawnFailureRecord persists a record atomically. Best-effort: a failure
// to write must never block or crash the caller.
func writeSpawnFailureRecord(rec SpawnFailureRecord) error {
	return writeSpawnFailureRecordTo(rec, spawnFailureDir())
}

// shellValuePattern is deliberately bounded to shell argument forms. It is
// not a general secret detector: it recognizes values attached to an explicitly
// sensitive environment variable or option and leaves session IDs, paths, and
// ordinary command arguments intact. The optional final quote handles malformed
// command strings safely without allowing the value to escape redaction.
const shellValuePattern = `'(?:[^']*(?:'\\''[^']*)*)'?|"(?:\\.|[^"])*"?|[^\s;&|]+`

var (
	shellAssignmentPattern     = regexp.MustCompile(`(?is)(\b(?:export[ \t]+)?([A-Za-z_][A-Za-z0-9_]*)[ \t]*=[ \t]*)((?:` + shellValuePattern + `))`)
	sensitiveOptionPattern     = regexp.MustCompile(`(?is)(--([A-Za-z][A-Za-z0-9_-]*)=?[ \t]*)((?:` + shellValuePattern + `))`)
	authorizationHeaderPattern = regexp.MustCompile(`(?is)(\b(?:proxy-)?authorization["']?[ \t]*[:=][ \t]*)(["']?)(bearer|basic)[ \t]+(?:'[^'\r\n]*'?|"[^"\r\n]*"?|[^ \t\r\n,;'"&|]+)(["']?)`)
)

// redactSpawnFailureDiagnostic removes common credential-bearing values before
// they cross a persistence, display, lifecycle, or log boundary. It is bounded
// to explicit secret-shaped names plus Authorization Bearer/Basic headers; it
// intentionally does not attempt to identify arbitrary prose as a secret.
func redactSpawnFailureDiagnostic(s string) string {
	s = authorizationHeaderPattern.ReplaceAllString(s, `${1}${2}${3} [redacted]${4}`)
	s = redactSensitiveValues(s, shellAssignmentPattern)
	return redactSensitiveValues(s, sensitiveOptionPattern)
}

func redactSensitiveValues(s string, pattern *regexp.Regexp) string {
	return pattern.ReplaceAllStringFunc(s, func(match string) string {
		parts := pattern.FindStringSubmatch(match)
		if len(parts) != 4 || !isSensitiveDiagnosticName(parts[2]) {
			return match
		}
		// The header pass has already reduced this Authorization value to a
		// scheme plus marker. Preserve that useful failure identity rather than
		// replacing the entire header value a second time.
		if strings.EqualFold(parts[2], "authorization") && strings.Contains(parts[3], "[redacted]") {
			return match
		}
		return parts[1] + redactedShellValue(parts[3])
	})
}

func isSensitiveDiagnosticName(name string) bool {
	upper := strings.ToUpper(name)
	compact := strings.NewReplacer("_", "", "-", "").Replace(upper)
	if strings.Contains(compact, "APIKEY") || strings.Contains(compact, "TOKEN") ||
		strings.Contains(compact, "SECRET") || strings.Contains(compact, "PASSWORD") ||
		strings.Contains(compact, "PASSWD") || strings.Contains(compact, "CREDENTIAL") ||
		strings.Contains(compact, "AUTHORIZATION") {
		return true
	}
	if upper == "AUTH" || upper == "KEY" || strings.HasSuffix(upper, "_KEY") || strings.HasSuffix(upper, "-KEY") {
		return true
	}
	// OTEL headers are a known source of Authorization values (#2216). Other
	// header options retain their non-secret diagnostic identity; an embedded
	// Authorization Bearer/Basic value is handled by the header pattern above.
	return strings.Contains(upper, "OTEL") && strings.Contains(upper, "HEADER")
}

func redactedShellValue(value string) string {
	if strings.HasPrefix(value, "'") {
		return "'[redacted]'"
	}
	if strings.HasPrefix(value, `"`) {
		return `"[redacted]"`
	}
	return "[redacted]"
}

// redactSpawnFailureRecord is used at every sidecar boundary. In particular,
// reads sanitize legacy records in memory only: old evidence remains untouched
// on disk while every current presentation is safe to copy into an issue.
func redactSpawnFailureRecord(rec *SpawnFailureRecord) {
	if rec == nil {
		return
	}
	rec.Command = redactSpawnFailureDiagnostic(rec.Command)
	rec.DyingOutput = redactSpawnFailureDiagnostic(rec.DyingOutput)
}

// writeSpawnFailureRecordTo is the path-explicit variant, used by
// watchForFastDeath. dir is resolved once by the caller at goroutine-spawn
// time (see the comment on watchForFastDeath) rather than re-resolved here
// from the live $HOME, which could have moved on by the time the watcher's
// goroutine — never joined — actually gets to write.
func writeSpawnFailureRecordTo(rec SpawnFailureRecord, dir string) error {
	if rec.Timestamp == 0 {
		rec.Timestamp = time.Now().Unix()
	}
	// Single choke point: every new sidecar is redacted before it reaches disk.
	// Do not sweep or rewrite older records here: legacy evidence must remain
	// intact, and readSpawnFailureRecord redacts it at presentation time.
	redactSpawnFailureRecord(&rec)
	path := filepath.Join(dir, rec.InstanceID+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create spawn-failure dir: %w", err)
	}
	if err := os.Chmod(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("secure spawn-failure dir: %w", err)
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal spawn-failure record: %w", err)
	}
	// SkipBackup: these sidecars are transient and self-clearing; a .bak would
	// just be noise. RefuseEmpty is irrelevant (data is never empty).
	return safeio.SafeOverwrite(path, data, safeio.Options{Perm: 0o600, SkipBackup: true})
}

// readSpawnFailureRecord loads the sidecar for an instance, or (nil, nil) when
// none exists.
func readSpawnFailureRecord(instanceID string) (*SpawnFailureRecord, error) {
	path := spawnFailureRecordPath(instanceID)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var rec SpawnFailureRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, err
	}
	// Legacy records can predate persistence redaction. Sanitize only the
	// returned copy so existing evidence is not deleted or rewritten.
	redactSpawnFailureRecord(&rec)
	return &rec, nil
}

// clearSpawnFailureRecord removes any stale sidecar for an instance. Called at
// the top of every start attempt so a stale record from a prior failure never
// masks a now-healthy session.
func clearSpawnFailureRecord(instanceID string) {
	_ = safeio.SafeRemove(spawnFailureRecordPath(instanceID), safeio.RemoveOptions{})
	clearSpawnToolProbeMarker(instanceID)
}

// SpawnFailure returns the recorded spawn-failure diagnostic for this instance,
// or nil when there is none. Exported for CLI surfaces (`session show`) that
// want to explain a bare "error" status (#1580).
func (i *Instance) SpawnFailure() *SpawnFailureRecord {
	rec, err := readSpawnFailureRecord(i.ID)
	if err != nil {
		return nil
	}
	return rec
}

// FormatForDisplay renders the record as a human-readable block for the preview
// pane and `session show`.
func (r *SpawnFailureRecord) FormatForDisplay() string {
	if r == nil {
		return ""
	}
	// Callers can construct a record directly, bypassing the sidecar reader.
	// Keep this presentation boundary safe without changing the caller's value.
	rec := *r
	redactSpawnFailureRecord(&rec)
	// Stored fields are not pane output: no escape sequence of theirs may
	// reach the preview emulator.
	rec.Tool = termtext.CleanField(rec.Tool)
	rec.Command = termtext.CleanField(rec.Command)
	rec.Reason = termtext.CleanField(rec.Reason)
	rec.DyingOutput = termtext.CleanKeepSGR(rec.DyingOutput)
	var b strings.Builder
	b.WriteString("⚠  session failed to start\n")
	switch {
	case rec.IsToolNotFound():
		// "<tool> (searched: <PATH>)" is the tail of the reason; say what it
		// means and where to put the binary.
		fmt.Fprintf(&b, "The tool was not found on PATH: %s.\n", strings.TrimPrefix(rec.Reason, spawnToolNotFoundPrefix))
		fmt.Fprintf(&b, "The command exited after %dms. Install the tool into one of the searched directories\n", rec.ElapsedMs)
		b.WriteString("(~/.local/bin and ~/bin are added to PATH automatically), or use its full path as the command.\n")
	case rec.Reason == "tmux_start_failed":
		b.WriteString("The terminal session could not be created.\n")
	case rec.Reason == "spawn_died_fast":
		fmt.Fprintf(&b, "The command exited almost immediately (after %dms).\n", rec.ElapsedMs)
	case rec.Reason == "prepare_failed":
		// Nothing was launched, so the default arm's "ended unexpectedly
		// during startup" would be actively misleading here.
		b.WriteString("The command could not be prepared, so nothing was launched.\n")
	default:
		b.WriteString("The session ended unexpectedly during startup.\n")
	}
	if rec.Command != "" {
		fmt.Fprintf(&b, "\ncommand: %s\n", rec.Command)
	}
	if strings.TrimSpace(rec.DyingOutput) != "" {
		b.WriteString("\nlast output before exit:\n")
		b.WriteString(strings.TrimRight(rec.DyingOutput, "\n"))
		b.WriteString("\n")
	} else {
		b.WriteString("\n(no output was captured before the process exited)\n")
	}
	b.WriteString("\nTip: run the command manually in this directory to see the full error,\n")
	b.WriteString("or check logs/session-id-lifecycle.jsonl for the spawn trace.\n")
	return b.String()
}

// lifecycleFastDeathReason words the spawn_died_fast lifecycle event: the
// elapsed time, prefixed by the not-found attribution when there is one.
func lifecycleFastDeathReason(reason string, elapsedMs int64) string {
	if strings.HasPrefix(reason, spawnToolNotFoundPrefix) {
		return fmt.Sprintf("%s; exited after %dms", reason, elapsedMs)
	}
	return fmt.Sprintf("exited after %dms", elapsedMs)
}

// spawnFastDeathWindow / spawnFastDeathTick bound the fast-death watcher: a
// session that outlives the window is assumed to have started successfully. The
// tick period trades detection latency against subprocess overhead.
const (
	spawnFastDeathWindow = 15 * time.Second
	spawnFastDeathTick   = 250 * time.Millisecond
)

// watchForFastDeath runs after a successful tmux Start() and captures the pane
// output while the initial process is alive. If the tmux session vanishes
// within spawnFastDeathWindow and the disappearance was not a deliberate stop
// (Status == StatusStopped) or a session-swap (a fresh session took over the
// same name), it persists a SpawnFailureRecord with the last captured output +
// elapsed time and emits a spawn_died_fast lifecycle event. A survivor emits a
// spawn_survived event and writes nothing.
//
// Best-effort and self-contained: all errors are swallowed so the watcher can
// never affect the spawn path. Runs in its own goroutine.
// The watcher runs in its own goroutine, so it must never read i's
// mutex-guarded mutable fields directly. Everything it needs is passed by
// value: the pane session pointer captured at launch (sess), the instance id
// and tool, and gen — a snapshot of i.spawnGen taken at launch. A deliberate
// stop or a restart/respawn bumps i.spawnGen, so a mismatch means this watcher
// has been superseded and must exit quietly (#1580 data-race fix).
//
// wake is the supersede channel, subscribed synchronously by
// startFastDeathWatcher before the goroutine starts. Closing it lets a
// supersession be noticed immediately rather than only on the next
// spawnFastDeathTick poll.
//
// The generation is re-checked immediately before each write, not just once
// per iteration: sess.Exists() shells out to tmux and can take tens of
// milliseconds, and a Stop/Kill landing inside that call would otherwise be
// observed as a vanished session — i.e. recorded as a spurious
// spawn_died_fast for what was a deliberate teardown (and written into a HOME
// the owning test may already be tearing down).
//
// Every write additionally goes through commitSpawnWatchWrite, which re-checks
// the generation while holding spawnWriteMu. That is what turns the remaining
// check-then-write gap from small into closed: a teardown that bumps and then
// takes the same mutex (bumpSpawnGenAndBarrier) is guaranteed that any write
// still pending here either completed before it, or sees the new generation and
// is suppressed. Only the writes are covered, never the tmux calls, so a stop
// never waits on tmux.
//
// lifecycleLogPath and failureDir are resolved before the goroutine starts and
// passed by value, so the watcher cannot write through a later process-global
// HOME value.
//
// probeTool and probeMarker (see Instance.spawnToolLookup) let a death be
// attributed to a tool the pane could not find; both are "" when no probe
// was emitted.
//
// extraPrompts names prompt texts beyond the startup query and replayed task
// (a StartWithMessage prompt) that the persisted pane output must not carry.
func (i *Instance) startFastDeathWatcher(command string, gen uint64, wake <-chan struct{}, sess *tmux.Session, id, tool string, logger *slog.Logger, probeTool, probeMarker string, extraPrompts ...string) {
	lifecycleLogPath := GetSessionIDLifecycleLogPath()
	failureDir := spawnFailureDir()
	exitReceiptPath := i.trackedCommandExitReceiptPath()
	// Resolved before the goroutine, which must not read i's fields: the
	// watcher persists this command and the pane output it captures.
	prompts := i.spawnPromptTexts(extraPrompts...)
	command = redactSpawnPromptCommand(command, prompts)
	i.goSpawnWatcher(func() {
		i.watchForFastDeath(command, gen, wake, sess, id, tool, logger, lifecycleLogPath, failureDir, probeTool, probeMarker, exitReceiptPath, prompts)
	})
}

// waitForFastDeathWatchers blocks until every goroutine a spawn started and
// tracks in spawnWatchers has returned: the fast-death watcher and the
// ownership attribution pass. Bump the generation first (bumpSpawnGenAndBarrier)
// so they stop at their next wake instead of running out their window.
func (i *Instance) waitForFastDeathWatchers() {
	i.spawnWatchers.Wait()
}

// retireFastDeathWatchers supersedes the previous spawn's watcher and joins it
// before tmux.Session.Start runs again on the same session (#2805). The watcher
// reads sess.Name (Exists, IsPaneDead, CapturePane) with no lock, and Start
// rewrites Name when the old tmux session still exists, so without the join a
// restart races a watcher still holding the previous spawn. The bump closes the
// watcher's wake channel, so it returns after at most the tmux call it is in.
func (i *Instance) retireFastDeathWatchers() {
	i.bumpSpawnGen(false)
	i.waitForFastDeathWatchers()
}

func (i *Instance) watchForFastDeath(command string, gen uint64, wake <-chan struct{}, sess *tmux.Session, id, tool string, logger *slog.Logger, lifecycleLogPath, failureDir string, probeTool, probeMarker, exitReceiptPath string, prompts []string) {
	if sess == nil {
		return
	}
	start := time.Now()
	deadline := start.Add(spawnFastDeathWindow)
	var lastSnapshot string

	ticker := time.NewTicker(spawnFastDeathTick)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
		case <-wake:
			// A bump closed this — a newer spawn or a deliberate stop
			// happened, so the generation check below is guaranteed to
			// mismatch and return on this same iteration instead of waiting
			// out the rest of the tick interval. Drop the channel so a
			// closed-channel receive can never spin the loop if that
			// invariant is ever weakened.
			wake = nil
		}

		// A newer spawn or a deliberate stop bumped the generation — this
		// watcher is stale, so stop quietly and never record a failure.
		if i.spawnGen.Load() != gen {
			return
		}

		// #2202: remain-on-exit (sandbox sessions, and anything configured
		// that way) keeps the tmux session alive with a dead pane instead of
		// tearing it down when the initial process exits — Exists() alone
		// would call that "alive" forever and never record the fast death.
		// A dead pane is therefore treated exactly like a vanished session.
		if sess.Exists() && !sess.IsPaneDead() {
			// Alive: snapshot the current pane so we hold the dying output the
			// instant it disappears (tmux discards the pane on process exit for
			// non-remain-on-exit sessions).
			if content, err := sess.CapturePane(); err == nil {
				if trimmed := strings.TrimSpace(content); trimmed != "" {
					lastSnapshot = trimmed
				}
			}
			if time.Now().After(deadline) {
				// Survived the window: healthy start. A probe marker left by a
				// pane that fell through to a shell (exit-to-shell) is not a
				// spawn failure; drop it. The commit re-checks the generation
				// under the write barrier — CapturePane above shells out to
				// tmux, so a teardown can easily have started since the check
				// at the top of this iteration.
				if probeMarker != "" {
					_ = os.Remove(probeMarker)
				}
				_ = i.commitSpawnWatchWrite(gen, func() {
					_ = writeSessionIDLifecycleEventTo(SessionIDLifecycleEvent{
						InstanceID: id,
						Tool:       tool,
						Action:     "spawn_survived",
						Source:     "spawn_watcher",
					}, lifecycleLogPath)
				})
				return
			}
			continue
		}
		if i.spawnGen.Load() != gen {
			return
		}
		// A tracked one-shot command that ran to completion left its dead
		// pane and exit status behind on purpose. That is the command's
		// result, reported as process-exited, not a spawn failure.
		if trackedCommandExitObserved(sess, exitReceiptPath) {
			return
		}

		// Session is gone — but sess.Exists() shells out to tmux, so a
		// teardown may well have started during that call: killInternal and
		// the restart paths bump the generation BEFORE killing tmux, precisely
		// so this is visible here even though it was not visible at the top of
		// the iteration. Everything below therefore commits under the write
		// barrier, which re-checks the generation, rather than trusting the
		// earlier check.
		//
		// A dead-but-still-existing pane (remain-on-exit) still holds its
		// content, unlike a torn-down session — grab it now in case the
		// process died before any earlier tick captured a snapshot.
		if lastSnapshot == "" {
			if content, err := sess.CapturePane(); err == nil {
				if trimmed := strings.TrimSpace(content); trimmed != "" {
					lastSnapshot = trimmed
				}
			}
		}
		// The pane may show the session's prompt (a tool echoing its
		// startup query): withhold those lines before anything persists. A
		// snapshot too large to check is withheld whole.
		lastSnapshot = redactSpawnPromptPaneOutput(lastSnapshot, prompts)
		elapsed := time.Since(start).Milliseconds()
		// A tool the pane itself could not find (the probe's marker, see
		// spawn_path.go) is named instead of leaving the user to infer it
		// from a 261ms exit (g14 parity walk). Any other death, marker or
		// not, keeps the generic reason with the dying output.
		reason := "spawn_died_fast"
		if notFound := spawnToolNotFoundReason(probeTool, probeMarker); notFound != "" {
			reason = notFound
		}
		rec := SpawnFailureRecord{
			InstanceID:  id,
			Tool:        tool,
			Command:     command,
			Reason:      reason,
			DyingOutput: lastSnapshot,
			ElapsedMs:   elapsed,
		}
		var writeErr error
		committed := i.commitSpawnWatchWrite(gen, func() {
			writeErr = writeSpawnFailureRecordTo(rec, failureDir)
			_ = writeSessionIDLifecycleEventTo(SessionIDLifecycleEvent{
				InstanceID: id,
				Tool:       tool,
				Action:     "spawn_died_fast",
				Source:     "spawn_watcher",
				Reason:     lifecycleFastDeathReason(reason, elapsed),
			}, lifecycleLogPath)
		})
		if !committed {
			// Superseded mid-flight: a deliberate stop, not a spawn failure.
			return
		}

		// Logging happens OUTSIDE the write barrier. Teardown waits on that
		// mutex, and a slow or blocking log handler is not something a
		// deliberate stop should ever be held up by; the records above are the
		// part that must be ordered against teardown, not the diagnostics.
		if writeErr != nil {
			logger.Warn("spawn_failure_record_write_failed",
				slog.String("instance_id", strings.ReplaceAll(strings.ReplaceAll(logging.SanitizeValue(id), "\n", ""), "\r", "")),
				slog.String("error", strings.ReplaceAll(strings.ReplaceAll(logging.SanitizeValue(writeErr.Error()), "\n", ""), "\r", "")))
		}
		// Every value here is session-supplied: the tool and command come from
		// user config, and dying_output is raw captured pane content — newlines
		// and control characters in it would otherwise forge log records
		// (CodeQL go/log-injection). Secrets are redacted first (env values,
		// then credential-shaped options); the outer ReplaceAll pair is the
		// line-break strip in the form CodeQL models.
		logger.Error("spawn_died_fast",
			slog.String("instance_id", strings.ReplaceAll(strings.ReplaceAll(logging.SanitizeValue(id), "\n", ""), "\r", "")),
			slog.String("tool", strings.ReplaceAll(strings.ReplaceAll(logging.SanitizeValue(tool), "\n", ""), "\r", "")),
			slog.String("command", strings.ReplaceAll(strings.ReplaceAll(logging.RedactCommandEnv(redactSpawnFailureDiagnostic(command)), "\n", ""), "\r", "")),
			slog.Int64("elapsed_ms", elapsed),
			slog.String("dying_output", strings.ReplaceAll(strings.ReplaceAll(logging.SanitizeValue(redactSpawnFailureDiagnostic(lastSnapshot)), "\n", ""), "\r", "")))
		return
	}
}

// recordPrepareFailure persists a record for a start that failed BEFORE tmux
// was ever asked to do anything — command/wrapper assembly, sandbox setup,
// config regeneration (#1924).
//
// These paths returned a bare error, so the session landed on StatusError with
// no tmux session, no spawn-failure record and nothing in `session show`: an
// error state with no reason, which is a guess rendered as fact. They are also
// the paths most likely to be hit right after a user edits a wrapper or command,
// which is exactly when a reason is worth the most.
//
// extraPrompts names prompt texts beyond the startup query and replayed task
// (a StartWithMessage message) that neither the command nor the error text
// may carry.
func (i *Instance) recordPrepareFailure(command string, prepErr error, extraPrompts ...string) {
	if prepErr == nil {
		return
	}
	prompts := i.spawnPromptTexts(extraPrompts...)
	safeCommand := redactSpawnPromptCommand(command, prompts)
	safeError := redactSpawnFailureDiagnostic(redactSpawnPromptLines(prepErr.Error(), prompts))
	rec := SpawnFailureRecord{
		InstanceID: i.ID,
		Tool:       i.Tool,
		Command:    safeCommand,
		Reason:     "prepare_failed",
		// Reusing DyingOutput for the error string, as recordTmuxStartFailure
		// already does: there is no pane to snapshot, so the error IS the
		// diagnostic.
		DyingOutput: safeError,
	}
	if err := writeSpawnFailureRecord(rec); err != nil {
		sessionLog.Warn("spawn_failure_record_write_failed",
			slog.String("instance_id", i.ID),
			slog.String("error", err.Error()))
	}
	_ = WriteSessionIDLifecycleEvent(SessionIDLifecycleEvent{
		InstanceID: i.ID,
		Tool:       i.Tool,
		Action:     "spawn_failed",
		Source:     "prepare_command",
		Reason:     safeError,
	})
}

// recordTmuxStartFailure persists a record for the case where tmux itself
// failed to create the session (i.tmuxSession.Start returned an error). Unlike
// the fast-death path this has no pane to snapshot — the error string is the
// diagnostic.
//
// extraPrompts is as for recordPrepareFailure.
func (i *Instance) recordTmuxStartFailure(command string, startErr error, extraPrompts ...string) {
	prompts := i.spawnPromptTexts(extraPrompts...)
	safeCommand := redactSpawnPromptCommand(command, prompts)
	safeError := redactSpawnFailureDiagnostic(redactSpawnPromptLines(startErr.Error(), prompts))
	rec := SpawnFailureRecord{
		InstanceID:  i.ID,
		Tool:        i.Tool,
		Command:     safeCommand,
		Reason:      "tmux_start_failed",
		DyingOutput: safeError,
	}
	if err := writeSpawnFailureRecord(rec); err != nil {
		sessionLog.Warn("spawn_failure_record_write_failed",
			slog.String("instance_id", i.ID),
			slog.String("error", err.Error()))
	}
	_ = WriteSessionIDLifecycleEvent(SessionIDLifecycleEvent{
		InstanceID: i.ID,
		Tool:       i.Tool,
		Action:     "spawn_failed",
		Source:     "spawn_watcher",
		Reason:     safeError,
	})
}

// recordSpawnAttempt clears any stale record and logs a spawn_attempt lifecycle
// event so every start leaves a durable trace even when the process dies before
// any other code runs.
func (i *Instance) recordSpawnAttempt() {
	clearSpawnFailureRecord(i.ID)
	_ = WriteSessionIDLifecycleEvent(SessionIDLifecycleEvent{
		InstanceID: i.ID,
		Tool:       i.Tool,
		Action:     "spawn_attempt",
		Source:     "spawn_watcher",
	})
}
