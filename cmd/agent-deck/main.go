package main

import (
	"bufio"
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
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
	"golang.org/x/term"

	"github.com/asheshgoplani/agent-deck/internal/childenv"
	"github.com/asheshgoplani/agent-deck/internal/core"
	"github.com/asheshgoplani/agent-deck/internal/costs"
	"github.com/asheshgoplani/agent-deck/internal/crashreport"
	"github.com/asheshgoplani/agent-deck/internal/events"
	"github.com/asheshgoplani/agent-deck/internal/feedback"
	"github.com/asheshgoplani/agent-deck/internal/git"
	"github.com/asheshgoplani/agent-deck/internal/health"
	"github.com/asheshgoplani/agent-deck/internal/intervalhook"
	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/managed"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/telemetry"
	"github.com/asheshgoplani/agent-deck/internal/termbg"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/asheshgoplani/agent-deck/internal/ui"
	"github.com/asheshgoplani/agent-deck/internal/update"
	"github.com/asheshgoplani/agent-deck/internal/vcs"
	"github.com/asheshgoplani/agent-deck/internal/voicestate"
	"github.com/asheshgoplani/agent-deck/internal/web"
)

var Version = "1.16.48" // overridden at build time via -ldflags "-X main.Version=..."

// BuildDate is the build day, set by release and make builds with
// -ldflags "-X main.BuildDate=...". Empty falls back to the vcs.time the Go
// toolchain stamps (see web.SetBuildInfo).
var BuildDate = ""

// initWebBuildInfo hands the release version and build date to the web
// server, the way ui.SetVersion does for the TUI.
func initWebBuildInfo() {
	web.SetBuildInfo(Version, BuildDate)
}

// Table column widths for list command output
const (
	tableColTitle     = 20
	tableColStatus    = 8
	tableColGroup     = 15
	tableColPath      = 40
	tableColIDDisplay = 12
	tableColAccount   = 12
)

// init sets up color profile for consistent terminal colors across environments
func init() {
	initColorProfile()
}

// initUpdateSettings configures update checking from user config.
//
// Called from main(), NOT from package init(): it loads the user config,
// which resolves an agent-deck path. Under `go test`, package init runs
// before TestMain gets to call testutil.IsolateHome(), so an init-time load
// resolved the developer's REAL config and tripped the agentpaths
// unsandboxed-test warning on every run of this package (issue #2012).
func initUpdateSettings() {
	settings := session.GetUpdateSettings()
	update.SetCheckIntervalDuration(settings.GetCheckInterval())
	update.SetBridgeScriptInstaller(session.InstallBridgeScript)
	update.SetConductorDirResolver(session.ConductorDir)
	update.SetGitHubTokenFallback(storedGitHubToken)
}

// storedGitHubToken is a GitHub token the user already stored with
// `agent-deck secret set GITHUB_TOKEN` (or GH_TOKEN) in the effective
// profile, "" when there is none. The update check asks it last, after
// GITHUB_TOKEN, GH_TOKEN and gh: a background service (the notify daemon,
// a controller's nudge over ssh) usually has none of those. The value is
// never printed or logged; a missing or unreadable store is "no token".
func storedGitHubToken() string {
	store, err := session.OpenConfiguredSecretStore(session.GetEffectiveProfile(""))
	if err != nil {
		return ""
	}
	for _, name := range []string{"GITHUB_TOKEN", "GH_TOKEN"} {
		if v, err := store.Get(name); err == nil {
			if t := strings.TrimSpace(string(v)); t != "" {
				return t
			}
		}
	}
	return ""
}

// initTelemetrySettings passes the config.toml [telemetry] section to the
// telemetry package. Config can only turn telemetry OFF or change the
// receiver URL; consent itself lives in telemetry-state.json (TELEMETRY.md).
//
// The managed file (internal/managed, set by a company for its machines) is
// read first: it can lower the level or turn telemetry off, names the org,
// and may carry the crash-report DSN. It never grants consent.
func initTelemetrySettings() {
	managedConfig = managed.Load()
	telemetry.SetManaged(managedConfig)
	cfg, err := session.LoadUserConfig()
	if err != nil || cfg == nil {
		// Fail closed: the user may have written [telemetry].disabled = true
		// in a file we cannot parse right now.
		telemetry.SetConfigUnreadable()
		telemetry.SetOrgID(managedConfig.OrgID, "")
		crashState = decideCrashReporting(managedConfig, "")
		return
	}
	telemetry.SetConfigDisabled(cfg.Telemetry.Disabled)
	telemetry.SetEndpoint(cfg.Telemetry.Endpoint)
	telemetry.SetPostHogKey(cfg.Telemetry.PostHogKey)
	telemetry.SetConfigLevel(cfg.Telemetry.Level)
	telemetry.SetConfigOwner(cfg.Telemetry.Owner)
	telemetry.SetOrgID(managedConfig.OrgID, cfg.Telemetry.OrgID)
	crashState = decideCrashReporting(managedConfig, cfg.Telemetry.CrashDSN)
}

// telemetrySignalClose flushes the TUI's pending telemetry (activity hour,
// app.exit) when a signal ends the process; set once the home model exists.
var telemetrySignalClose atomic.Pointer[func(telemetry.ExitKind)]

func setTelemetrySignalClose(fn func(telemetry.ExitKind)) { telemetrySignalClose.Store(&fn) }

func closeTelemetryOnSignal() {
	if fn := telemetrySignalClose.Load(); fn != nil {
		(*fn)(telemetry.ExitSignal)
	}
}

// watcherEngineSignalStop stops the watcher engine this process owns and
// releases its owner lock when a signal ends the process, so another TUI or
// web process of the profile takes over without waiting for the kernel to
// close both (#2530); set once the home model exists.
var watcherEngineSignalStop atomic.Pointer[func()]

func setWatcherEngineSignalStop(fn func()) { watcherEngineSignalStop.Store(&fn) }

func stopWatcherEngineOnSignal() {
	if fn := watcherEngineSignalStop.Load(); fn != nil {
		(*fn)()
	}
}

// undoableDeletesSignalFinalize sweeps the deletes still undoable in this
// process (TUI undo stack, web undo stack) when a signal ends it: the exit
// makes them final. Whatever it misses is swept by the next start's
// reconcile. Set once the home model exists (and again with the web mutator).
var undoableDeletesSignalFinalize atomic.Pointer[func()]

func setUndoableDeletesSignalFinalize(fn func()) { undoableDeletesSignalFinalize.Store(&fn) }

// voiceProducerSignalStop stops agent-deck web's voice producer when a
// signal ends the process (its "off" frame must reach the bus first).
var voiceProducerSignalStop atomic.Pointer[func()]

func setVoiceProducerSignalStop(fn func()) { voiceProducerSignalStop.Store(&fn) }

func stopVoiceProducerOnSignal() {
	if fn := voiceProducerSignalStop.Load(); fn != nil {
		(*fn)()
	}
}

func finalizeUndoableDeletesOnSignal() {
	if fn := undoableDeletesSignalFinalize.Load(); fn != nil {
		(*fn)()
	}
}

// writeVersionOutput prints `Agent Deck vX.Y.Z` to `w`, appending
// ` (update available: vA.B.C)` when the on-disk cache says the user
// is behind. Offline — never touches the network. Conductor task #45.
func writeVersionOutput(w io.Writer, currentVersion string) {
	fmt.Fprintf(w, "Agent Deck v%s", currentVersion)
	info, err := update.CachedUpdateInfo(currentVersion)
	if err == nil && info != nil && info.Available {
		fmt.Fprintf(w, " (update available: v%s)", info.LatestVersion)
	}
	fmt.Fprintln(w)
}

// coreFeatures are the capabilities `agent-deck version --json` advertises,
// so a client (the Mac app) can pick a call shape without trial and error.
// A core that predates this list prints the plain version line instead of
// JSON for `version --json`; clients treat that as "no features".
//   - recall_timeline_batch: `recall timeline --json [--tail N] --sessions a,b,...`
//   - recall_timeline_kinds: `recall timeline --kinds a,b` and
//     `--skip-empty-body`, filtered on this host, with next_cursor
var coreFeatures = []string{"recall_timeline_batch", "recall_timeline_kinds"}

// writeVersionJSON prints {"version": "...", "features": [...], "latest":
// "...", "update_available": bool}. latest comes only from the local
// update-check cache (no network), so a client can mark this core outdated.
func writeVersionJSON(w io.Writer, currentVersion string) {
	writeVersionJSONWith(w, currentVersion, update.CachedUpdateInfo)
}

func writeVersionJSONWith(w io.Writer, currentVersion string, cached func(string) (*update.UpdateInfo, error)) {
	var latest string
	var available bool
	if info, err := cached(currentVersion); err == nil && info != nil {
		latest = strings.TrimPrefix(info.LatestVersion, "v")
		available = info.Available && !update.IsDevBuild(currentVersion)
	}
	out, _ := json.MarshalIndent(struct {
		Version         string   `json:"version"`
		Features        []string `json:"features"`
		Latest          string   `json:"latest,omitempty"`
		UpdateAvailable bool     `json:"update_available"`
	}{currentVersion, coreFeatures, latest, available}, "", "  ")
	fmt.Fprintln(w, string(out))
}

// printUpdateNotice checks for updates and prints a one-liner if available
// Uses cache to avoid API calls - only prints if update was already detected
func printUpdateNotice() {
	settings := session.GetUpdateSettings()
	if settings.AutomaticUpdatesOff() != "" || !settings.GetNotifyInCLI() {
		return
	}

	info, err := update.CheckForUpdate(Version, false)
	if err != nil || info == nil || !info.Available {
		return
	}

	// Print update notice to stderr so it doesn't interfere with JSON output
	fmt.Fprintf(os.Stderr, "\n💡 Update available: v%s → v%s (run: agent-deck update)\n",
		info.CurrentVersion, info.LatestVersion)
}

// promptForUpdate checks for updates and prompts user if auto_update is enabled
func promptForUpdate() bool {
	settings := session.GetUpdateSettings()
	if settings.AutomaticUpdatesOff() != "" {
		return false
	}

	info, err := update.CheckForUpdate(Version, false)
	if err != nil || info == nil || !info.Available {
		return false
	}

	// If auto_update is disabled, just show notification (don't prompt)
	if !settings.AutoUpdate {
		fmt.Fprintf(os.Stderr, "\n💡 Update available: v%s → v%s (run: agent-deck update)\n",
			info.CurrentVersion, info.LatestVersion)
		return false
	}

	// auto_update is enabled - prompt user
	fmt.Printf("\n⬆ Update available: v%s → v%s\n", info.CurrentVersion, info.LatestVersion)
	fmt.Print("Update now? [Y/n]: ")

	var response string
	_, _ = fmt.Scanln(&response)
	response = strings.TrimSpace(strings.ToLower(response))

	// Default to yes (empty or "y" or "yes")
	if response != "" && response != "y" && response != "yes" {
		fmt.Println("Skipped. Run 'agent-deck update' later.")
		return false
	}

	fmt.Println()
	if err := recordUpdateAttempt(info.CurrentVersion, info.LatestVersion, telemetry.UpdateManual, "startup-prompt", func(rec *update.FlipRecorder) error {
		release, err := update.FetchReleaseByTag(info.LatestVersion)
		if err != nil {
			return fmt.Errorf("failed to fetch release info: %w", err)
		}
		warnIfLaunchctlUnavailable()
		return update.PerformVerifiedUpdate(release, runtime.GOOS, runtime.GOARCH, rec)
	}); err != nil {
		fmt.Fprintf(os.Stderr, "Update failed: %v\n", err)
		return false
	}

	// The binary is replaced either way; a failed re-registration must not be
	// hidden behind the TUI, so exit here with the repair commands on screen.
	if !finishInstallHygiene(info.LatestVersion) {
		exitCLI(1)
	}

	fmt.Println("Restart agent-deck to use the new version.")
	return true
}

// initColorProfile configures lipgloss color profile based on terminal capabilities.
// Prefers TrueColor for best visuals, falls back to ANSI256 for compatibility.
func initColorProfile() {
	// Allow user override via environment variable
	// AGENTDECK_COLOR: truecolor, 256, 16, none
	if colorEnv := os.Getenv("AGENTDECK_COLOR"); colorEnv != "" {
		switch strings.ToLower(colorEnv) {
		case "truecolor", "true", "24bit":
			lipgloss.SetColorProfile(termenv.TrueColor)
			return
		case "256", "ansi256":
			lipgloss.SetColorProfile(termenv.ANSI256)
			return
		case "16", "ansi", "basic":
			lipgloss.SetColorProfile(termenv.ANSI)
			return
		case "none", "off", "ascii":
			lipgloss.SetColorProfile(termenv.Ascii)
			return
		}
	}

	// Auto-detect with TrueColor preference
	// Most modern terminals support TrueColor even if not advertised

	// Explicit TrueColor support
	colorTerm := os.Getenv("COLORTERM")
	if colorTerm == "truecolor" || colorTerm == "24bit" {
		lipgloss.SetColorProfile(termenv.TrueColor)
		return
	}

	// Check TERM for capability hints
	term := os.Getenv("TERM")

	// Known TrueColor-capable terminals
	trueColorTerms := []string{
		"xterm-256color",
		"screen-256color",
		"tmux-256color",
		"xterm-direct",
		"alacritty",
		"kitty",
		"wezterm",
	}
	for _, t := range trueColorTerms {
		if strings.Contains(term, t) || term == t {
			// These terminals typically support TrueColor
			lipgloss.SetColorProfile(termenv.TrueColor)
			return
		}
	}

	// Check for common terminal emulators via env vars
	// Windows Terminal, iTerm2, etc. set these
	if os.Getenv("WT_SESSION") != "" || // Windows Terminal
		os.Getenv("ITERM_SESSION_ID") != "" || // iTerm2
		os.Getenv("TERMINAL_EMULATOR") != "" || // JetBrains terminals
		os.Getenv("KONSOLE_VERSION") != "" { // Konsole
		lipgloss.SetColorProfile(termenv.TrueColor)
		return
	}

	// Fallback: Use ANSI256 for maximum compatibility
	// Works in SSH, basic terminals, and older emulators
	lipgloss.SetColorProfile(termenv.ANSI256)
}

// inheritedProfileEnv is AGENTDECK_PROFILE as this process inherited it,
// before -p/--profile overwrote it (inheritedProfileEnvSet false: it was
// unset). profileEnvOverridden records that -p actually overwrote it; the
// bare form (no -p) leaves the environment alone. Account variables are also
// retained when an explicit cross-profile selection removes them.
// See inheritedEnviron.
var (
	inheritedProfileEnv    string
	inheritedProfileEnvSet bool
	profileEnvOverridden   bool
	inheritedAccountEnv    []string
	accountEnvOverridden   bool
)

// applyProfileFlag propagates an explicit -p/--profile selection so config
// lookups (e.g., per-profile Claude config) resolve consistently across all
// command paths without inheriting another profile's account. Values are kept so a child
// this process runs on the user's behalf (the wrapped statusLine command)
// sees the environment it would have seen without the flag.
func applyProfileFlag(profile string) {
	if profile == "" {
		return
	}
	inheritedProfileEnv, inheritedProfileEnvSet = os.LookupEnv("AGENTDECK_PROFILE")
	profileEnvOverridden = true
	inheritedAccountEnv = nil
	callerProfile := strings.TrimSpace(inheritedProfileEnv)
	accountEnvOverridden = callerProfile != "" && callerProfile != strings.TrimSpace(profile)
	if accountEnvOverridden {
		// These variables select the caller's account, not the explicitly
		// selected profile. Keep their original presence/values for wrappers.
		for _, key := range []string{"AGENTDECK_ACCOUNT", "CLAUDE_CONFIG_DIR", "CLAUDE_SECURESTORAGE_CONFIG_DIR"} {
			if value, set := os.LookupEnv(key); set {
				inheritedAccountEnv = append(inheritedAccountEnv, key+"="+value)
			}
			_ = os.Unsetenv(key)
		}
	}
	_ = os.Setenv("AGENTDECK_PROFILE", profile)
}

// inheritedEnviron restores the profile and account variables as inherited:
// the -p flag selects a profile for THIS process, not for a command it runs
// on the user's behalf. A statusLine script that itself calls agent-deck
// keeps resolving the profile it always did. Without -p nothing was
// overridden and the environment is passed through untouched.
func inheritedEnviron() []string {
	// The statusLine wrapper passes the shell's environment through to the
	// wrapped command verbatim; it is the user's own command, not an agent
	// child, so the childenv scrubbing does not apply here.
	if !profileEnvOverridden {
		return os.Environ() //nolint:forbidigo // verbatim pass-through for the wrapped statusLine command
	}
	env := make([]string, 0, len(os.Environ())+1) //nolint:forbidigo // see above
	for _, kv := range os.Environ() {             //nolint:forbidigo // see above
		if strings.HasPrefix(kv, "AGENTDECK_PROFILE=") {
			continue
		}
		if accountEnvOverridden && (strings.HasPrefix(kv, "AGENTDECK_ACCOUNT=") ||
			strings.HasPrefix(kv, "CLAUDE_CONFIG_DIR=") || strings.HasPrefix(kv, "CLAUDE_SECURESTORAGE_CONFIG_DIR=")) {
			continue
		}
		env = append(env, kv)
	}
	if inheritedProfileEnvSet {
		env = append(env, "AGENTDECK_PROFILE="+inheritedProfileEnv)
	}
	return append(env, inheritedAccountEnv...)
}

func configureEventProfile(profile string) error {
	selected, err := session.ResolveProfileForStorage(profile)
	if err != nil {
		return err
	}
	events.SetProfile(selected)
	return nil
}

// credsRefreshRemovedIn is the release that removed the creds-refresh command.
const credsRefreshRemovedIn = "v1.16.21"

// printCredsRefreshRemoved answers a leftover `agent-deck creds-refresh`
// invocation, typically an old systemd user unit. It exits 0 on purpose: that
// unit has Restart=always, so a non-zero exit would crash-loop every 30 s.
// The command is not in commandRegistry, so it stays out of help, completion
// and remote-agent dispatch. Drop this stub two releases after
// credsRefreshRemovedIn.
func printCredsRefreshRemoved() {
	fmt.Printf("creds-refresh was removed in %s. Disable any old unit with: systemctl --user disable --now agent-deck-creds-refresh. For long-lived logins use: claude setup-token (see https://github.com/asheshgoplani/agent-deck/blob/main/docs/guide/tools.md#vendor-terms-and-logins).\n", credsRefreshRemovedIn)
}

func enableModifyOtherKeys(w io.Writer, settings session.TmuxSettings) {
	if settings.ExtendedKeysOff() {
		return
	}
	ui.EnableModifyOtherKeys(w)
}

func execSelfRestart(w io.Writer, settings session.TmuxSettings, exe string, handoff ui.RestartHandoff) error {
	// Only extended-keys=off users need the reset (startup skipped enabling it
	// for them); default users stay byte-identical to main.
	if settings.ExtendedKeysOff() {
		ui.DisableModifyOtherKeys(w)
	}
	return ui.ExecSelf(exe, handoff)
}

func main() {
	if err := prepareCustomHome(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	processStart := time.Now() // tui.first_frame start (optiming); one clock read
	// #3412: before any goroutine starts, so os.Stderr is only reassigned
	// while main is the only goroutine. A no-op off macOS.
	prepareForkChildStderr(os.Stderr)
	// The hosted dashboard (#3253) drops the host server's $TMUX before
	// anything reads it. A no-op everywhere else.
	enterDashboardHostChild()
	// #3412: no child may inherit macOS MallocStackLogging*; most children
	// (tmux polls, the tmux server) inherit this process's env as is.
	childenv.ScrubMallocStackLoggingEnv()
	// Must run before the first config load (initUpdateSettings below).
	configurePermissionWarnings(os.Args[1:])

	// Make bare `tmux` invocations resolve even when launched from a minimal
	// environment (notably a `terminal-notifier -execute` notification click,
	// whose launchd PATH omits Homebrew's /opt/homebrew/bin). Must run before any
	// tmux probe below. No-op when tmux is already on PATH.
	ensureTmuxOnPath()

	// Configure update checking before any command path can reach an update
	// check (printUpdateNotice, `update`, `version`). See the doc comment.
	initUpdateSettings()
	initTelemetrySettings()
	telemetry.SetProcess(Version, telemetry.SurfaceCLI)
	initWebBuildInfo()
	// Off (a no-op) unless a crash DSN is configured; see managed_settings.go.
	initCrashReporting()
	defer crashreport.Recover()

	// Extract global -p/--profile flag before subcommand dispatch
	profile, args := extractProfileFlag(os.Args[1:])
	// #2683: scrub CLAUDE_JOB_DIR before anything can exec tmux, the same
	// way TELEGRAM_* is scrubbed before a child launch.
	scrubClaudeJobDirForCommand(args)
	if len(args) > 0 && args[0] == "creds-refresh" {
		printCredsRefreshRemoved()
		return
	}
	applyProfileFlag(profile)
	// Extract global --run-hooks (alias --allow-repo-scripts) and --trust
	// before subcommand dispatch (mirrors -p/--profile above). One-shot run
	// of unapproved worktree hooks for non-interactive callers (CI) that
	// can't answer a prompt and would otherwise skip them under the "prompt"
	// default; --trust additionally records the version that ran.
	// Remote arguments belong to the server, including its script-consent flag.
	var allowRepoScripts, trustRepoScripts bool
	remoteCommand := len(args) > 0 && args[0] == "remote"
	fileCommand := len(args) > 0 && args[0] == "file"
	if !remoteCommand && !fileCommand {
		allowRepoScripts, trustRepoScripts, args = extractAllowRepoScriptsFlag(args)
	}
	requireExistingProfiles(profile)
	// File export must stay read-only, including when telemetry is opted in.
	if len(args) > 0 {
		switch args[0] {
		case "file":
			handleFile(profile, args[1:])
			return
		}
	}
	if err := configureEventProfile(profile); err != nil {
		fmt.Fprintf(os.Stderr, "Error: failed to resolve events profile: %v\n", err)
		exitCLI(1)
	}
	defer func() { _ = events.CloseDefault() }()
	if remoteCommand {
		beginCLITelemetry(args[0], args[1:])
		enableTimingsFromConfig() // remote dispatches before the config block below
		beginCLITiming(args[0], args[1:])
		defer settleCLITelemetry()
		handleRemote(profile, args[1:])
		return
	}
	if envVal := strings.TrimSpace(os.Getenv("AGENT_DECK_ALLOW_REPO_SCRIPTS")); envVal != "" {
		allowRepoScripts = allowRepoScripts || envVal == "1" || strings.EqualFold(envVal, "true")
	}
	git.SetScriptConsentConfig(git.ScriptConsentConfig{
		Policy:          session.GetWorktreeSettings().ScriptConsentPolicy(),
		AllowOverride:   allowRepoScripts,
		PersistOverride: allowRepoScripts && trustRepoScripts,
		// True here: every switch case below that can reach a worktree
		// script (add/remove/worktree/session/etc.) `return`s before the
		// TUI/web startup code further down, so it's still a real CLI
		// invocation with a real, non-raw terminal — safe to prompt as
		// before. Overridden to false just below for the TUI/web paths.
		AllowInteractivePrompt: true,
	})

	// Seed the tmux socket-isolation default from `[tmux].socket_name` once
	// per process (v1.7.50+, issue #687). Package-level tmux probes
	// (KillSessionsWithEnvValue, ListAllSessions, version check, stale-
	// socket recovery) read this value to decide which tmux server to
	// target. Empty string preserves pre-v1.7.50 behavior. Per-Instance
	// calls use Instance.TmuxSocketName directly — this default is only
	// the installation-wide fallback for callers without a session handle.
	tmux.SetDefaultSocketName(session.GetTmuxSettings().GetSocketName())
	// [tmux.binaries]: the tmux binary per socket, for every tmux call.
	tmux.SetSocketBinaries(session.GetTmuxSettings().Binaries)
	if cfg, err := session.LoadUserConfig(); err == nil && cfg != nil {
		session.ConfigureTmuxDisplay(cfg.Display)
	}
	enableTimingsFromConfig()

	// Nudge macOS users whose tmux predates the upstream fix for the
	// control-mode NULL-deref (tmux #4980, issue #737). Once per process,
	// no-op on non-macOS, suppressible via AGENTDECK_SUPPRESS_TMUX_WARNING.
	tmux.WarnIfVulnerableTmux()

	// One stderr WARNING per CLI process when the profile store layout needs
	// the user's hand (stray or unpinned second store). CLI processes never
	// open the debug log, so this is their only trace of the decision; the
	// TUI and the notify daemon log `store_selected` after logging.Init.
	// Hook and completion handlers must stay silent, doctor/health/migrate-
	// paths print the same information themselves.
	if len(args) > 0 && !storeRootQuietCommands[args[0]] {
		// The warning carries data paths: print it through the one
		// sanitizer for profile and storage text.
		var warning strings.Builder
		session.WarnStoreRootDivergence(&warning)
		if warning.Len() > 0 {
			// The sanitizer drops line breaks: end the line as main did.
			fmt.Fprintln(os.Stderr, profileErrorText(strings.TrimSuffix(warning.String(), "\n")))
		}
	}
	// LOC-8: tighten a group/other-accessible state root to 0700 once, with
	// a stderr notice. Quiet commands (hook handlers, completion) skip it so
	// the notice is printed by the next ordinary command instead of being
	// swallowed.
	if len(args) == 0 || !storeRootQuietCommands[args[0]] {
		session.EnsureStateRootPrivate(os.Stderr)
	}
	// FX-8 safe defaults: an install that predates them keeps today's values
	// for every unset switch (dangerous_mode, auto_trust_folders), written
	// into its config.toml once with a one-time notice. Only at an
	// interactive start: daemons, hooks, scripts and the auto-update restart
	// path never edit config.toml (their unset switches resolve the same way
	// through session.InstallKind). The TUI prints the notice after it exits.
	if (len(args) == 0 || !storeRootQuietCommands[args[0]]) && stdinStdoutIsTerminal() {
		applyInstallDefaults(len(args) == 0 || !commandRegistry[args[0]])
	}

	var webEnabled bool
	// webHeadless: true when --no-tui is passed to the `web` subcommand.
	// Skips bubbletea boot (the bulk of ~60 MB RSS) and runs HTTP-server only.
	var webHeadless bool
	var webOptions webCommandOptions

	// Handle subcommands
	if len(args) > 0 {
		beginCLITelemetry(args[0], args[1:])
		beginCLITiming(args[0], args[1:])
		defer settleCLITelemetry()
		switch args[0] {
		case "telemetry":
			handleTelemetry(args[1:])
			return
		case "version", "--version", "-v":
			if len(args) > 1 && args[1] == "--json" {
				writeVersionJSON(os.Stdout, Version)
				return
			}
			writeVersionOutput(os.Stdout, Version)
			return
		case "help", "--help", "-h":
			printHelp()
			return
		case "completion":
			handleCompletion(args[1:])
			return
		case "__complete":
			handleComplete(profile, args[1:])
			return
		case "add":
			handleAdd(profile, args[1:])
			return
		case "list", "ls":
			if coreRegistryEnabled() {
				cliList(profile, args[1:])
			} else {
				handleList(profile, args[1:])
			}
			return
		case "remove", "rm":
			handleRemove(profile, args[1:])
			return
		case "rename", "mv":
			handleRename(profile, args[1:])
			return
		case "status":
			handleStatus(profile, args[1:])
			return
		case "profile":
			handleProfile(args[1:])
			return
		case "update":
			handleUpdate(args[1:])
			return
		case "session":
			handleSession(profile, args[1:])
			return
		case "fleet":
			handleFleet(profile, args[1:])
			return
		case "autostart":
			handleAutostart(profile, args[1:])
			return
		case "mcp":
			handleMCP(profile, args[1:])
			return
		case "plugin":
			handlePlugin(profile, args[1:])
			return
		case "skill":
			handleSkill(profile, args[1:])
			return
		case "secret", "secrets":
			handleSecret(profile, args[1:])
			return
		case "mcp-proxy":
			if helpRequested(args[1:]) {
				fmt.Println("Usage: agent-deck mcp-proxy <socket-path>")
				return
			}
			// Bound the index explicitly: CodeQL does not model exitCLI as
			// non-returning (go/index-out-of-bounds).
			if socketPath, ok := mcpProxySocketArg(args); ok {
				runMCPProxy(socketPath)
				return
			}
			fmt.Fprintln(os.Stderr, "Usage: agent-deck mcp-proxy <socket-path>")
			exitCLI(1)
			return
		case "group":
			handleGroup(profile, args[1:])
			return
		case "try":
			handleTry(profile, args[1:])
			return
		case "launch":
			handleLaunch(profile, args[1:])
			return
		case "health":
			handleHealth(profile, args[1:])
			return
		case "doctor":
			handleDoctor(args[1:])
			return
		case "perf":
			handlePerf(args[1:])
			return
		case "accounts":
			handleAccounts(args[1:])
			return
		case "harness":
			handleHarness(profile, args[1:])
			return
		case "limits":
			handleLimits(profile, args[1:])
			return
		case "conductor":
			handleConductor(profile, args[1:])
			return
		case "agents":
			handleAgents(profile, args[1:])
			return
		case "agent":
			handleAgent(profile, args[1:])
			return
		case "telegram-doctor":
			handleTelegramDoctor(profile, args[1:])
			return
		case "watcher":
			handleWatcher(profile, args[1:])
			return
		case "openclaw", "oc":
			handleOpenClaw(profile, args[1:])
			return
		case "voice":
			handleVoice(profile, args[1:])
			return
		case "needs-me":
			handleNeedsMe(profile, args[1:])
			return
		case "remote":
			handleRemote(profile, args[1:])
			return
		case "remote-agent":
			handleRemoteAgent(profile, args[1:])
			return
		case "provider":
			handleProvider(profile, args[1:])
			return
		case "system":
			handleSystem(args[1:])
			return
		case "worktree", "wt":
			handleWorktree(profile, args[1:])
			return
		case "costs":
			handleCosts(profile, args[1:])
			return
		case "stats":
			handleStats(profile, args[1:])
			return
		case "discover":
			handleDiscover(profile, args[1:])
			return
		case "open":
			handleOpen(profile, args[1:])
			return
		case "switch":
			handleSwitch(profile, args[1:])
			return
		case "todo":
			handleTodo(profile, args[1:])
			return
		case "ask":
			handleAsk(profile, args[1:])
			return
		case "browser":
			handleBrowser(profile, args[1:])
			return
		case "events":
			handleEvents(profile, args[1:])
			return
		case "triggers":
			handleTriggers(profile, args[1:])
			return
		case "orders":
			handleOrders(profile, args[1:])
			return
		case "trace":
			handleTrace(profile, args[1:])
			return
		case "daemon":
			handleDaemon(profile, args[1:])
			return
		case "recall":
			handleRecall(profile, args[1:])
			return
		case "connect":
			handleConnect(profile, args[1:])
			return
		case "usage":
			handleUsage(profile, args[1:])
			return
		case "config":
			handleConfig(profile, args[1:])
			return
		case "web":
			webEnabled = true
			var err error
			webOptions, err = parseWebCommandOptions(args[1:])
			if errors.Is(err, flag.ErrHelp) {
				markCLINoop()
				return
			}
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: web flag parsing failed: %v\n", err)
				exitCLI(1)
			}
			webHeadless = webOptions.noTUI
			ensureTmuxInPathOrExit()
			// web_ui is counted once the server listens (see SetOnListening).
			// fall through to TUI launch below (or headless server boot if --no-tui)
		case "uninstall":
			handleUninstall(args[1:])
			return
		case "migrate-paths":
			handleMigratePaths(args[1:])
			return
		case "hook-handler":
			quietUnknownProfiles()
			handleHookHandler()
			return
		case "codex-notify":
			quietUnknownProfiles()
			handleCodexNotify()
			return
		case "hooks":
			handleHooks(args[1:])
			return
		case "codex-hooks":
			handleCodexHooks(args[1:])
			return
		case "gemini-hooks":
			handleGeminiHooks(args[1:])
			return
		case "hermes-hooks":
			handleHermesHooks(args[1:])
			return
		case "kimi-hooks":
			handleKimiHooks(args[1:])
			return
		case "cursor-hooks":
			handleCursorHooks(args[1:])
			return
		case "tmux-hooks":
			handleTmuxHooks(args[1:])
			return
		case "pi-hooks":
			handlePiHooks(args[1:])
			return
		case "deepseek":
			handleDeepSeek(args[1:])
			return
		case "notify-daemon":
			handleNotifyDaemon(args[1:])
			return
		case "run-task":
			handleRunTask(args[1:])
			return
		case "inbox":
			handleInbox(profile, args[1:])
			return
		case "msg":
			handleMsg(profile, args[1:])
			return
		case "feedback":
			handleFeedback(args[1:])
			return
		case "whats-new":
			handleWhatsNew(args[1:])
			return
		case "debug-dump":
			if helpRequested(args[1:]) {
				fmt.Println("Usage: agent-deck debug-dump")
				return
			}
			handleDebugDump()
			return
		}

		// An unrecognised subcommand used to fall through and launch the TUI.
		// Every plausible guess at a command that exists under another name —
		// `agent-deck context`, `ctx`, `inspect`, `tokens` — therefore opened a
		// full-screen app instead of saying "no such command", and with no TTY
		// it hung until killed. A word that is not a flag and not a command is a
		// mistake, and the shell's job is to say so.
		//
		// Only handled here when there's a real terminal to print the
		// "did you mean" suggestion to; the non-TTY case (a forwarded SSH
		// exec, a redirect, CI) falls through to the walk-defect-#4 guard
		// below, which carries the "not a terminal" wording that guard's
		// own regression test checks for.
		if !webEnabled && args[0] != "" && !strings.HasPrefix(args[0], "-") && stdinStdoutIsTerminal() {
			fmt.Fprintf(os.Stderr, "Error: unknown command %q.\n", args[0])
			if suggestion := suggestCommand(args[0]); suggestion != "" {
				fmt.Fprintf(os.Stderr, "Did you mean: %s\n", suggestion)
			}
			fmt.Fprintln(os.Stderr, "Run 'agent-deck help' for the command list, or 'agent-deck' with no arguments for the TUI.")
			exitCLI(1)
		}
	}

	// Extract --group / -g and --select, and validate/warn on them, before
	// the no-TTY gate below: a scripted or non-interactive invocation must
	// still get its scope/select diagnostics rather than only the "needs an
	// interactive terminal" error (#2011 follow-up — this used to run after
	// the gate, so TestEval_SelectFlag_GroupScopeWarning never saw the
	// warning in a non-PTY harness).
	// The TUI and web dashboard create the selected profile on first use
	// (with a notice). Once running, a store error is shown in the UI, not
	// turned into an exit.
	quietUnknownProfiles()
	var groupScope string
	groupScope, args = extractGroupFlag(args)
	var initialSelect string
	initialSelect, _ = extractSelectFlag(args)
	if groupScope != "" {
		normalizedGroup := normalizeGroupPath(groupScope)
		// Validate group exists by loading current sessions
		if storage, err := session.OpenStorage(profile, session.MayCreateProfile); err == nil {
			if _, groups, err := storage.LoadWithGroups(); err == nil {
				groupTree := session.NewGroupTreeWithGroups(nil, groups)
				if _, exists := groupTree.Groups[normalizedGroup]; !exists {
					fmt.Fprintf(os.Stderr, "Error: group '%s' not found\n", groupScope)
					exitCLI(2)
				}
			} else {
				fmt.Fprintf(os.Stderr, "Warning: could not verify group '%s' (storage error)\n", groupScope)
			}
		} else {
			fmt.Fprintf(os.Stderr, "Warning: could not verify group '%s' (storage error)\n", groupScope)
		}
	}
	// Warn if --select names a session outside the --group scope (#709).
	// When both are given, the preselect runs AFTER the group scope is
	// applied: Home.applyInitialSelection will fail silently if the session
	// is outside the scope; we pre-warn here so the user sees both outputs
	// without digging through logs.
	if initialSelect != "" && groupScope != "" {
		normalizedGroup := normalizeGroupPath(groupScope)
		if storage, err := session.OpenStorage(profile, session.MayCreateProfile); err == nil {
			if instances, _, err := storage.LoadWithGroups(); err == nil {
				found := false
				for _, inst := range instances {
					if inst == nil {
						continue
					}
					if inst.ID != initialSelect && !strings.EqualFold(inst.Title, initialSelect) {
						continue
					}
					gp := inst.GroupPath
					if gp == normalizedGroup || strings.HasPrefix(gp, normalizedGroup+"/") {
						found = true
					}
					break
				}
				if !found {
					fmt.Fprintf(os.Stderr, "Warning: --select %q is not in group %q; cursor will not be repositioned\n", initialSelect, groupScope)
				}
			}
		}
	}

	// walk defect #4: args[0] not matching any case above is silently
	// discarded below (nothing reads the raw `args` slice again — only
	// flags like --group/--select survive extraction), so a stale or
	// unrecognized command word falls all the way through into the
	// alt-screen TUI boot exactly like a bare `agent-deck` invocation. That
	// is how a remote on an agent-deck release that predates a given
	// subcommand (a forwarded `remote <name> health` reaching a remote that
	// predates `health`, or any future command added to only one side)
	// hangs instead of erroring: the forwarded SSH exec has no pty, so the
	// TUI's synchronous input read never returns. Refuse instead of hanging
	// whenever this fallthrough is reached without a real terminal.
	// "web" is the one case above that intentionally falls through instead
	// of returning (it needs the shared boot code below to start its HTTP
	// server, headless or not) — it is a recognized command, not the
	// unrecognized-args[0] fallthrough this guard targets.
	if len(args) > 0 && !webEnabled && !stdinStdoutIsTerminal() {
		fmt.Fprintf(os.Stderr, "Error: %q is not a recognized command and stdout is not a terminal, so the interactive UI cannot open; run 'agent-deck help' for the command list\n", args[0])
		exitCLI(2)
	}

	// Every path that reaches this point boots the bubbletea TUI (which
	// takes raw-mode ownership of stdin/stdout — term.IsTerminal stays true
	// in raw mode, so a blocking synchronous read here would race the TUI's
	// own input reader, most likely never return since Enter yields '\r'
	// under raw mode rather than the '\n' a prompt waits for, and steal
	// keystrokes either way) and/or runs the web/remote server (a mutation
	// arriving over HTTP must never block on the operator's terminal, even
	// a real non-raw one, since nobody is watching it for that request).
	// Re-resolve the consent config with interactive prompting forced off;
	// every CLI subcommand that wants the original prompt-on-a-real-terminal
	// behavior already returned above and never reaches this line.
	git.SetScriptConsentConfig(git.ScriptConsentConfig{
		Policy:                 session.GetWorktreeSettings().ScriptConsentPolicy(),
		AllowOverride:          allowRepoScripts,
		PersistOverride:        allowRepoScripts && trustRepoScripts,
		AllowInteractivePrompt: false,
	})

	// Block TUI launch when stdin is not a terminal.
	//
	// A full-screen app with no keyboard is not a screen, it is a hang: bubbletea
	// reads keys from stdin, so with stdin on a pipe or /dev/null there is no way
	// to press q and the process paints into the void until it is killed. That is
	// literally what a cold reviewer's first typo produced — `agent-deck context`
	// fell through to the TUI and their terminal was dead for two minutes. The
	// unknown-command guard above closes the common path; this closes the rest of
	// it (a redirect, a CI job, a `| head`, a scripted invocation).
	//
	// Headless web mode never boots a TUI, so it is exempt, and the escape hatch
	// exists for harnesses that deliberately drive the TUI without a PTY.
	if !webHeadless && !term.IsTerminal(int(os.Stdin.Fd())) && os.Getenv("AGENT_DECK_ALLOW_NO_TTY") == "" {
		fmt.Fprintln(os.Stderr, "Error: the agent-deck TUI needs an interactive terminal, and stdin is not one.")
		fmt.Fprintln(os.Stderr, "Started without a terminal it would draw a full-screen app you cannot type into,")
		fmt.Fprintln(os.Stderr, "and there would be no key that closes it.")
		fmt.Fprintln(os.Stderr, "")
		fmt.Fprintln(os.Stderr, "Every reporting command works without a terminal. For example:")
		fmt.Fprintln(os.Stderr, "  agent-deck list                       # List sessions")
		fmt.Fprintln(os.Stderr, "  agent-deck status --json              # Status counts as JSON")
		fmt.Fprintln(os.Stderr, "  agent-deck session context <id>       # What is loaded into every turn")
		fmt.Fprintln(os.Stderr, "  agent-deck help                       # The full command list")
		fmt.Fprintln(os.Stderr, "")
		fmt.Fprintln(os.Stderr, "To drive the TUI from a harness that has no PTY, set AGENT_DECK_ALLOW_NO_TTY=1.")
		exitCLI(1)
	}

	// Block TUI launch inside a managed session to prevent infinite nesting.
	// CLI commands (add, session start/stop, mcp attach, etc.) still work fine.
	// In headless web mode (--no-tui), no TUI launches, so this guard is skipped.
	if !webHeadless && isNestedSession() {
		fmt.Fprintln(os.Stderr, "Error: Cannot launch the agent-deck TUI inside an agent-deck session.")
		fmt.Fprintln(os.Stderr, "This would create a recursive nested session.")
		fmt.Fprintln(os.Stderr, "")
		fmt.Fprintln(os.Stderr, "CLI commands work inside sessions. For example:")
		fmt.Fprintln(os.Stderr, "  agent-deck add /path -t \"Title\"    # Add a new session")
		fmt.Fprintln(os.Stderr, "  agent-deck session start <id>      # Start a session")
		fmt.Fprintln(os.Stderr, "  agent-deck mcp attach <id> <mcp>   # Attach MCP")
		fmt.Fprintln(os.Stderr, "  agent-deck list                    # List sessions")
		fmt.Fprintln(os.Stderr, "")
		fmt.Fprintln(os.Stderr, "To open the TUI, detach first with Ctrl+Q.")
		exitCLI(1)
	}

	// Block TUI launch inside a *generic* (non-agentdeck) tmux session (#560).
	// Detach semantics get confusing when nested: Ctrl+Q returns to the outer
	// tmux instead of a clean shell. CLI subcommands still work inside tmux —
	// this guard only fires on the interactive TUI path. Headless web mode
	// (--no-tui) skips it for the same reason: no TUI, no detach surprise.
	if !webHeadless && isOuterTmuxWithoutOptIn() {
		// Same rows and words as the TUI quick check page (check_text.go).
		fmt.Fprint(os.Stderr, outerTmuxRefusalText(tmuxVersionLine(), Version))
		exitCLI(1)
	}

	// [instances] dashboard_in_tmux (#3253): attach to the profile's running
	// hosted dashboard, or start one, and hand this terminal to tmux. Does
	// not return when it does; past here a plain dashboard boots.
	hostConds := hostConditions{
		tmuxEnv:     os.Getenv("TMUX"),
		webHeadless: webHeadless,
		hostChild:   dashboardHosted,
	}
	if !webHeadless {
		settings := session.GetInstanceSettings()
		hostConds.enabled = settings.DashboardInTmux
		hostConds.allowMultiple = settings.GetAllowMultiple()
		hostDashboardOrContinue(profile, os.Args[1:], hostConds)
	}

	// Ask the terminal for its background colour now, before the TUI owns
	// the terminal. Only the TUI renders adaptive colours; every other
	// command skips the query (#3105, see internal/termbg).
	if !webHeadless {
		termbg.DetectForTUI()
	}

	// Set version for UI update checking
	ui.SetVersion(Version)

	// Initialize theme from config (resolves "system" to actual dark/light)
	theme := session.ResolveTheme()
	ui.InitTheme(theme)

	// Check for updates and prompt user before launching TUI. Headless web
	// mode (--no-tui) skips this — it's an interactive prompt that would
	// hang a non-TTY process.
	if !webHeadless {
		if promptForUpdate() {
			// Update was performed, exit so user can restart with new version
			return
		}
	}

	// This process is the TUI or the web server and lives long enough to reuse
	// one persistent channel per remote. One-shot CLI commands never get here,
	// so they do not dial a channel they would drop on exit (#2481).
	session.EnableRemoteChannels()

	// [updates] auto_update_remotes: bring older remotes up to this version
	// in the background. On by default (auto_update_remotes = false opts
	// out); never prompts, never blocks (#2164).
	startRemoteAutoUpdate()

	// Web parses its own flags and preflights during subcommand dispatch so
	// help remains tmux-free and startup probes see the repaired PATH.
	if !webEnabled {
		ensureTmuxInPathOrExitTUI()
	}

	healthRole := "tui"
	if webHeadless {
		healthRole = "web"
	}
	stopHealth := startRuntimeHealth(profile, healthRole)
	defer stopHealth()
	hostConds.beforeExec = stopHealth

	// Create storage early to register instance via SQLite. A headless web
	// server polls no session status, so it does not register: the
	// notifier reads any fresh heartbeat as a live TUI, stops probing tmux
	// and misses every child turn end while only the web server runs (#3268).
	earlyStorage, err := session.OpenStorage(profile, session.MayCreateProfile)
	if err == nil {
		if db := earlyStorage.GetDB(); db != nil {
			statedb.SetGlobal(db)
			if !webHeadless {
				_ = db.RegisterInstance(false)
			}
		}
	}

	// Startup reviver scan (v1.7.8, REPORT-D). Fire-and-forget — rebuilds
	// control pipes for any instance whose tmux server is alive but whose
	// pipe got killed by e.g. an SSH logout scope cleanup. Runs in the
	// background so it never blocks TUI boot. See .planning/v178-ssh-reviver/PLAN.md.
	// Read the restart hand-off now: the TUI unsets it as soon as it boots.
	//
	// It runs only past the no-TTY and outer-tmux guards above: a TUI that
	// exits there must not open (and, on a first touch, create) a profile
	// store. The 2026-09-20 03:06 stray XDG store was created by exactly
	// this goroutine in a TUI that then exited at the outer-tmux guard.
	// Let the foreground open initialize a new profile before the scan
	// tries to open the same SQLite database.
	go reviveOnStartup(profile, startupReviveDelay(os.Getenv))

	// Check if multiple instances are allowed (uses primary election as single-instance gate).
	// In headless web mode (--no-tui), skip the gate — a headless HTTP server is meant to
	// coexist with an interactive TUI for the same profile (the whole point of --no-tui), and
	// the sibling TUI-launch guards above skip the same way. Without this, restarting the web
	// daemon while a TUI holds the profile primary makes it lose ElectPrimary and exit.
	instanceSettings := session.GetInstanceSettings()
	if !webHeadless && !instanceSettings.GetAllowMultiple() {
		if db := statedb.GetGlobal(); db != nil {
			isFirst, electErr := db.ElectPrimary(30 * time.Second)
			if electErr == nil && !isFirst {
				// Names the running dashboard and offers to take it over
				// (#3253); returns only once this process is the primary.
				handlePrimaryTaken(db, profile, os.Args[1:], hostConds)
			}
		}
	}

	// Set up signal handling for graceful shutdown and crash dumps.
	// SIGHUP is included so closing the terminal window/tab also runs cleanup;
	// without it the default action is an abrupt terminate that leaks every
	// `tmux -C attach-session` control client (they reparent to launchd and
	// pile up against the single-threaded tmux server).
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		<-sigChan
		closeTelemetryOnSignal()
		stopHealth()
		// Stop interval hooks and wait for their kill to land. Hook commands
		// run in their own process groups — intentionally detached from the
		// terminal's hangup safety net — and only the in-app quit path
		// (performFinalShutdown) stopped the runner, so a hook mid-run when
		// the terminal closed or the process was signalled kept running until
		// its own timeout, stacking one orphan per launch/close cycle (#1829).
		// Stop blocks (bounded) until in-flight runs are reaped, which is
		// what makes it safe to os.Exit below.
		if hooks := intervalhook.GetGlobal(); hooks != nil {
			hooks.Stop()
		}
		stopWatcherEngineOnSignal()
		// One-shot ssh children run in their own process groups, out of
		// reach of a terminal hangup; kill them so none outlives the TUI.
		session.KillSSHProcesses()
		finalizeUndoableDeletesOnSignal()
		// Close control-mode pipes so their tmux clients detach cleanly instead
		// of orphaning, or aborting the tmux server (#3783). The clean in-app
		// quit path already does this via performFinalShutdown; the signal
		// path must too, or the clients leak (killStaleControlClients
		// only sweeps them up on a later Connect).
		tmux.CloseControlClients()
		if db := statedb.GetGlobal(); db != nil {
			_ = db.ResignPrimary()
			_ = db.ReleaseAllClaims()
			_ = db.UnregisterInstance()
		}
		signalTerminalCleanup()
		// agent-deck web's voice producer publishes "off" (reason stopped)
		// before the bus is drained, so no follower keeps "listening".
		stopVoiceProducerOnSignal()
		_ = events.CloseDefault()
		exitCLI(0)
	}()

	// Set up structured logging (JSONL format with rotation)
	// When AGENTDECK_DEBUG is set, logs go to the XDG cache debug.log.
	// When not set, logs are discarded to avoid TUI interference
	debugMode := os.Getenv("AGENTDECK_DEBUG") != ""
	if cacheDir, err := ensureEffectiveCacheDir(); err == nil {
		logCfg := logging.Config{
			Debug:                 debugMode,
			LogDir:                cacheDir,
			Level:                 "debug",
			Format:                "json",
			MaxSizeMB:             10,
			MaxBackups:            5,
			MaxAgeDays:            10,
			Compress:              true,
			RingBufferSize:        10 * 1024 * 1024,
			AggregateIntervalSecs: 30,
		}

		// Override defaults from user config if available
		if userCfg, err := session.LoadUserConfig(); err == nil {
			ls := userCfg.Logs
			if ls.DebugLevel != "" {
				logCfg.Level = ls.DebugLevel
			}
			if ls.DebugFormat != "" {
				logCfg.Format = ls.DebugFormat
			}
			if ls.DebugMaxMB > 0 {
				logCfg.MaxSizeMB = ls.DebugMaxMB
			}
			if ls.DebugBackups > 0 {
				logCfg.MaxBackups = ls.DebugBackups
			}
			if ls.DebugRetentionDays > 0 {
				logCfg.MaxAgeDays = ls.DebugRetentionDays
			}
			logCfg.Compress = ls.GetDebugCompress()
			if ls.RingBufferMB > 0 {
				logCfg.RingBufferSize = ls.RingBufferMB * 1024 * 1024
			}
			if ls.PprofEnabled {
				logCfg.PprofEnabled = ls.PprofEnabled
			}
			if ls.AggregateIntervalS > 0 {
				logCfg.AggregateIntervalSecs = ls.AggregateIntervalS
			}
		}

		logging.Init(logCfg)
		defer logging.Shutdown()

		// OBS-01: emit the cgroup-isolation decision exactly once on TUI
		// startup. The line lands in the XDG cache debug.log via the
		// dynamicHandler + lumberjack pipeline that logging.Init wires up.
		// See internal/session/userconfig.go LogCgroupIsolationDecision.
		session.LogCgroupIsolationDecision()
		// Same shape: the profile store root decision, made long before the
		// log file was open, is emitted here exactly once.
		session.LogStoreRootSelection()
		// ui.InitTheme ran above, before logging was up; log the
		// [theme_colors] entries it skipped now that they reach the file.
		ui.FlushThemeColorWarnings()

		if debugMode {
			logging.ForComponent(logging.CompUI).Info("instance_started",
				slog.Int("pid", os.Getpid()))
		}

		// SIGUSR1 dumps the ring buffer for post-mortem debugging
		usr1Chan := make(chan os.Signal, 1)
		signal.Notify(usr1Chan, syscall.SIGUSR1)
		go func() {
			for range usr1Chan {
				dumpPath := filepath.Join(cacheDir, fmt.Sprintf("crash-dump-%d.jsonl", time.Now().Unix()))
				if err := logging.DumpRingBuffer(dumpPath); err != nil {
					logging.ForComponent(logging.CompUI).Error("crash_dump_failed",
						slog.String("error", err.Error()))
				} else {
					logging.ForComponent(logging.CompUI).Info("crash_dump_written",
						slog.String("path", dumpPath))
				}
			}
		}()
	}

	// v1.7.41: record TUI launch for feedback-prompt pacing. Seeds
	// FirstSeenAt on the very first launch and bumps LaunchCount on every
	// subsequent launch, so feedback.ShouldShow can enforce the min-days +
	// min-launches threshold for new users. Non-TUI subcommands (add, list,
	// feedback, etc.) deliberately skip this so scripted usage doesn't
	// inflate the counter.
	// Opt-in usage telemetry: from here on this process is the TUI (its
	// app.start is recorded by the home model once the fleet is loaded).
	// Headless `web --no-tui` never boots the TUI and records nothing here.
	if !webHeadless {
		telemetry.SetProcess(Version, telemetry.SurfaceTUI)
	}

	if fbSt, _ := feedback.LoadState(); fbSt != nil {
		feedback.RecordLaunch(fbSt, time.Now())
		// #967: migrate pre-existing forever-opt-outs to per-release-series.
		// Idempotent — no-op once OptOutVersion is set or feedback is enabled.
		feedback.MigrateLegacyOptOut(fbSt, Version)
		_ = feedback.SaveState(fbSt)
	}

	// Start TUI with the specified profile
	ui.SetProcessStart(processStart)
	homeModel := ui.NewHomeWithProfileAndMode(profile, webHeadless)
	setTelemetrySignalClose(homeModel.CloseTelemetry)
	setWatcherEngineSignalStop(homeModel.StopWatcherEngine)
	setUndoableDeletesSignalFinalize(func() { homeModel.FinalizeUndoableDeletes(3 * time.Second) })
	// Once per process (TUI and web): sweep the deletes an earlier process
	// left undoable when it crashed or was killed. Off the startup path.
	go homeModel.ReconcileRemovedSessionSweeps()
	// --group / --select were already extracted and validated above, before
	// the no-TTY gate; apply them to the model now that it exists.
	if groupScope != "" {
		homeModel.SetGroupScope(normalizeGroupPath(groupScope))
	}
	if initialSelect != "" {
		homeModel.SetInitialSelection(initialSelect)
	}

	// ═══════════════════════════════════════════════════════════════════
	// Cost Tracking Initialization
	// ═══════════════════════════════════════════════════════════════════
	var costStore *costs.Store
	if db := statedb.GetGlobal(); db != nil && session.GetCostTrackingEnabled(profile) {
		costStore = costs.NewStore(db.DB())

		// Load user config for pricing overrides and budgets
		userCfg, _ := session.LoadUserConfig()

		// Set up pricer with overrides
		cacheDir, cacheErr := effectiveCacheDir()
		if cacheErr != nil {
			cacheDir = ""
		}
		pricerCfg := costs.PricerConfig{}
		if cacheDir != "" {
			pricerCfg.CachePath = cacheDir
		}
		if userCfg != nil && len(userCfg.Costs.Pricing.Overrides) > 0 {
			pricerCfg.Overrides = make(map[string]costs.PriceOverride)
			for model, ov := range userCfg.Costs.Pricing.Overrides {
				pricerCfg.Overrides[model] = costs.PriceOverride{
					InputPerMtok:      ov.InputPerMtok,
					OutputPerMtok:     ov.OutputPerMtok,
					CacheReadPerMtok:  ov.CacheReadPerMtok,
					CacheWritePerMtok: ov.CacheWritePerMtok,
				}
			}
		}
		pricer := costs.NewPricer(pricerCfg)
		if cacheDir != "" {
			_ = pricer.LoadCache()

			// Start daily price fetcher
			fetchCtx, fetchCancel := context.WithCancel(context.Background())
			defer fetchCancel()
			fetcher := &costs.Fetcher{CachePath: filepath.Join(cacheDir, "pricing.json"), Pricer: pricer}
			go fetcher.StartDaily(fetchCtx)
		}

		// Set up budget checker
		// An invalid costs timezone must not keep the TUI from starting:
		// budgets then fall back to local time, as before.
		budgetCfg, budgetErr := session.CostBudgetConfig(userCfg)
		if budgetErr != nil {
			slog.Warn("cost budgets use local time", "error", budgetErr)
		}
		budgetChecker := costs.NewBudgetChecker(budgetCfg, costStore)

		// Wire into TUI
		homeModel.SetCostStore(costStore)
		homeModel.SetCostPricer(pricer)
		homeModel.SetCostBudget(budgetChecker)

		// Background token sync: the Stop hook sees only the last message
		// of a turn and nothing at all while no deck process runs, so read
		// the transcripts of every account on a timer (files changed in the
		// last two days; each message is stored once).
		syncInterval := 30 * time.Minute
		if userCfg != nil {
			syncInterval = userCfg.Costs.GetSyncInterval()
		}
		// Start cost event watcher (for Claude hook events)
		costEventsDir := getCostEventsDir()
		costWatcher, watchErr := costs.NewCostEventWatcher(costEventsDir)
		if watchErr == nil {
			go costWatcher.Start()
			defer costWatcher.Stop()

			// Process incoming cost events from hooks
			go func() {
				for raw := range costWatcher.EventCh() {
					// A hook file of an older binary has no message id, so it
					// cannot be matched with the transcript row of the same
					// turn: the transcript sync records that turn instead.
					if raw.MessageID == "" && syncInterval > 0 {
						continue
					}
					ev := costs.CostEvent{
						ID:               costs.HookCostEventID(raw.InstanceID, raw.MessageID, raw.MessageUUID, raw.Timestamp),
						SessionID:        raw.InstanceID,
						Timestamp:        time.Unix(0, raw.Timestamp),
						Model:            raw.Model,
						InputTokens:      raw.InputTokens,
						OutputTokens:     raw.OutputTokens,
						CacheReadTokens:  raw.CacheReadTokens,
						CacheWriteTokens: raw.CacheWriteTokens,
						CostMicrodollars: pricer.ComputeCost(raw.Model, raw.InputTokens, raw.OutputTokens, raw.CacheReadTokens, raw.CacheWriteTokens),
						MessageID:        raw.MessageID,
						ProjectPath:      raw.ProjectPath,
						Account:          raw.Account,
						Source:           "hook",
					}
					// A transcript sync may already hold this message.
					_, _ = costStore.UpsertUsageTx(nil, ev)
				}
			}()
		}

		if syncInterval > 0 {
			syncCtx, syncCancel := context.WithCancel(context.Background())
			defer syncCancel()
			go costs.RunBackgroundSync(syncCtx, costStore, pricer, discoverClaudeCostRoots, session.GetKimiConfigDir,
				time.Minute, syncInterval, 30*24*time.Hour)
		}

		// Run retention cleanup on startup
		if userCfg != nil {
			retDays := userCfg.Costs.GetRetentionDays()
			if retDays > 0 {
				_, _ = costStore.PurgeOlderThan(retDays)
			}
		}
	}

	// Observability retention ([observability] status_history_days,
	// security_days, links_days, trace_days): one prune run at startup of
	// the TUI or web server (one-shot subcommands returned above), next to
	// the cost purge above, over the state.db status history and the
	// profile's trace.db (security signals, links, errors, spans and
	// events) when it exists. Off the startup path: the first run after an
	// upgrade may scan large tables. Each prune is one transaction, so a
	// process that exits mid-run leaves the data as it was.
	go func() {
		var obs session.ObservabilitySettings
		if obsCfg, _ := session.LoadUserConfig(); obsCfg != nil {
			obs = obsCfg.Observability
		}
		var profileDir string
		if p, err := session.ResolveProfileForStorage(profile); err == nil {
			if p == "" {
				p = session.DefaultProfile
			}
			profileDir, _ = session.GetProfileDir(p)
		}
		if _, err := pruneObservability(statedb.GetGlobal(), profileDir, obs, time.Now()); err != nil {
			slog.Warn("observability_prune_failed", slog.String("error", err.Error()))
		}
	}()

	// Start web server alongside TUI if "web" subcommand was used.
	// When --no-tui is also set, run the HTTP server in the foreground and
	// skip bubbletea entirely — the perf win that motivated this flag.
	if webEnabled {
		// #1790: resolve (and refuse to silently auto-create) the same way
		// NewStorageWithProfile does. Without this, GetEffectiveProfile
		// returns a CLAUDE_CONFIG_DIR-inferred name unconditionally, and
		// passing that concrete name into NewSessionDataService below makes
		// its own internal NewStorageWithProfile call look like an explicit
		// -p selection — bypassing the guard and re-opening the exact
		// silent-empty-profile hole the guard exists to close, just via the
		// web/headless entry point instead of the CLI/TUI one.
		effectiveProfile, err := session.ResolveProfileForStorage(profile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: failed to resolve profile for web server: %v\n", err)
			exitCLI(1)
		}
		fallbackMenuData := web.NewSessionDataService(effectiveProfile)
		liveMenuData := web.NewMemoryMenuData(fallbackMenuData)
		homeModel.SetWebMenuData(liveMenuData)

		// #1397: in headless mode no bubbletea loop ever populates the Home's
		// in-memory registry, so the WebMutator must hydrate it from storage on
		// each mutation. NewHomeWithProfileAndMode flagged the model headless
		// so WebMutator.ensureHydrated activates; otherwise
		// delete/restart/close/group-mutate on pre-existing sessions fail
		// ("session not found" / empty-sweep guard).

		webMutator := ui.NewWebMutator(homeModel)
		setUndoableDeletesSignalFinalize(func() {
			homeModel.FinalizeUndoableDeletes(3 * time.Second)
			webMutator.FinalizePendingDeletesWithin(3 * time.Second)
		})
		server, webStart, err := buildWebServerFromOptions(effectiveProfile, webOptions, liveMenuData, webMutator)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: web server setup failed: %v\n", err)
			exitCLI(1)
		}
		if costStore != nil {
			server.SetCostStore(costStore)
		}
		// The TUI hides the startup warnings printed to stderr; show the
		// weak-token and legacy-token ones in its footer too.
		if server.WeakOwnerToken() {
			homeModel.AddStartupNotice(weakOwnerTokenWarning)
		}
		if notice := refusedTokenNotice(server.RefusedAssistantTokens()); notice != "" {
			homeModel.AddStartupNotice(notice)
		}
		if notice := legacyTokenNotice(server.LegacyAssistantTokens()); notice != "" {
			homeModel.AddStartupNotice(notice)
		}
		// Someone guessing the owner token (a shared failed-auth lock
		// started): tell the owner in the footer too, not only the log.
		server.SetAuthLockNotice(func(text string) {
			if p := tuiProgram.Load(); p != nil {
				p.Send(ui.WebNoticeMsg{Text: "Web: " + text})
			}
		})
		// The web UI is up once it listens: count it then, not when the
		// long-running server exits. A failure before that counts as failed.
		server.SetOnListening(func() { finishCLITelemetry(0) })
		setVoiceProducerSignalStop(server.StopVoiceProducer)

		if webHeadless {
			// Headless: block on server.Start() and skip bubbletea. The
			// HTTP server uses SessionDataService (storage-backed) as a
			// fallback when MemoryMenuData has no snapshot, so the web UI
			// reads live data from storage on each request.
			fmt.Println("Headless mode: TUI disabled")
			// WT3-2: bind first; the link is printed only once the port
			// is ours. A failed bind prints no link and exits non-zero.
			// WT4-1: the link names the bound IP, not the typed host.
			if err := listenWebServer(server, os.Stderr); err != nil {
				exitCLI(1)
			}
			printWebStartup(os.Stdout, os.Stderr, webShownAddr(server.Addr(), server.BoundAddr()), webStart)
			defer func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = server.Shutdown(ctx)
			}()
			// Run the profile's watcher engine here, or take it over once
			// the TUI or web process that owns it exits (#2530). No Bubble
			// Tea loop runs, so Home's conductor lookup reads storage.
			homeModel.StartWatcherEngine()
			defer homeModel.StopWatcherEngineAndDeliveries(5 * time.Second)
			watchCtx, stopWatch := context.WithCancel(context.Background())
			defer stopWatch()
			startHeadlessAutoInstall(watchCtx)
			startHeadlessTimerRepoint(watchCtx)
			startHeadlessSelfRestart(watchCtx, server.Idle)
			err := server.Start()
			tmux.CloseControlClients()
			if err != nil {
				logging.ForComponent(logging.CompWeb).Error("web_server_error",
					slog.String("error", err.Error()))
				fmt.Fprintf(os.Stderr, "Error: web server: %v\n", err)
				// exitCLI skips the deferred stop, and the engine may already
				// be receiving events: stop it and its deliveries first.
				homeModel.StopWatcherEngineAndDeliveries(5 * time.Second)
				exitCLI(1)
			}
			return
		}

		// WT3-2: bind first. Only once the port is ours does the TUI show
		// the link; a failed bind shows the error on that row instead and
		// the TUI runs without the web UI.
		if err := listenWebServer(server, os.Stderr); err != nil {
			homeModel.SetWebAccessNotice(webBindFailureTUINotice(server.Addr(), err))
			finishCLITelemetry(1)
		} else {
			// OLD-W-1: the /?token= link or the --no-auth warning, on its
			// own footer row until Esc hides it. The link carries the
			// token, which no log may record. WT4-1: it names the bound
			// IP, not the typed host.
			if notice, ok := webStartupTUINotice(webShownAddr(server.Addr(), server.BoundAddr()), webStart); ok {
				homeModel.SetWebAccessNotice(notice)
			}
			go func() {
				if err := server.Start(); err != nil {
					logging.ForComponent(logging.CompWeb).Error("web_server_error",
						slog.String("error", err.Error()))
					finishCLITelemetry(1)
				}
			}()
			printWebStartup(os.Stdout, os.Stderr, webShownAddr(server.Addr(), server.BoundAddr()), webStart)
			defer func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = server.Shutdown(ctx)
			}()
		}
	}

	// Disable the Kitty keyboard protocol before starting the TUI.
	// Wayland terminals (Ghostty, Foot, Alacritty) send keys using CSI u
	// encoding by default; Bubble Tea v1.3.10 does not parse those sequences,
	// so uppercase shortcuts and uppercase text input (including '_') are
	// silently dropped. Pushing keyboard mode 0 (legacy) restores standard
	// key reporting. Terminals that don't support the protocol ignore this
	// sequence safely.
	//
	// As a belt-and-suspenders fallback, the selected compatibility input path
	// translates any remaining CSI u sequences (including
	// Shift+hyphen → '_', codepoint 95) to their legacy byte equivalents
	// before Bubble Tea sees them. This handles terminals that send CSI u
	// sequences even after the disable request (e.g. tmux with extended-keys).
	ui.DisableKittyKeyboard(os.Stdout)
	defer ui.RestoreKittyKeyboard(os.Stdout)

	// Issue #1093: also request xterm modifyOtherKeys mode 1 so iTerm2 (and
	// other xterm-compatible terminals) send Shift+Enter as a distinct
	// CSI 27;2;13~ sequence instead of plain '\r'. Without this, Bubble Tea
	// v1.3.10 cannot distinguish Shift+Enter from Enter on a fresh launch,
	// and the "open in new iTerm window" binding shipped in #1077 falls
	// through to the in-pane attach handler. Plain Enter is unaffected.
	// An explicit extended-keys=off also keeps the outer terminal in legacy
	// mode; otherwise its modified Unicode keys can be dropped by tmux 3.4.
	enableModifyOtherKeys(os.Stdout, session.GetTmuxSettings())
	defer ui.DisableModifyOtherKeys(os.Stdout)

	// Check for atuin pty-proxy incompatibility (#1558).
	// Atuin pty-proxy intercepts PTY I/O and breaks Bubble Tea's TUI rendering.
	// The alternate screen, mouse tracking, and raw-mode interactions all fail
	// because os.Stdin/os.Stdout are proxied pipes, not direct terminal FDs.
	if tmux.IsAtuinPTYProxy() {
		fmt.Fprint(os.Stderr, "WARNING: Agent Deck's TUI is incompatible with atuin pty-proxy.\n"+
			"The TUI may appear blank or fail to render.\n"+
			"\n"+
			"To fix this, replace the pty-proxy init with the normal init in your shell config:\n"+
			"  - zsh:   replace 'eval \"$(atuin pty-proxy init zsh)\"' with 'eval \"$(atuin init zsh)\"' in .zshrc\n"+
			"  - bash:  replace 'eval \"$(atuin pty-proxy init bash)\"' with 'eval \"$(atuin init bash)\"' in .bashrc\n"+
			"  - fish:  replace 'atuin pty-proxy init fish | source' with 'atuin init fish | source' in config.fish\n"+
			"\n"+
			"Atuin pty-proxy is only needed for the atuin TUI overlay feature,\n"+
			"and is not required for normal atuin shell history functionality.\n")
	}

	// Reap orphaned control-mode clients left behind by prior crashed /
	// SIGKILL'd / OOM-killed TUIs before this process starts connecting its
	// own pipes. killStaleControlClients only sweeps per-session on Connect(),
	// so orphans for sessions this TUI never reopens would otherwise pile up
	// until they exhaust the pty table (observed: 176 orphaned `tmux -C`
	// clients vs the macOS kern.tty.ptmx_max=511 cap, blocking all new
	// terminals). This server-wide sweep clears the whole backlog once at
	// startup; live sibling TUIs (allow_multiple=true) are preserved.
	tmux.SweepStaleControlClients(tmux.DefaultSocketName())

	programOptions := []tea.ProgramOption{tea.WithAltScreen()}
	if homeModel.EmbeddedTerminalEnabled() {
		// The input/output wrappers let the dashboard temporarily hand terminal
		// traffic to an embedded tmux client without giving up the outer TUI.
		sessionOutput := ui.NewSessionOutput(os.Stdout)
		sessionInput := ui.NewSessionInputRouter(os.Stdin)
		// One release for every exit: the normal return below, the signal
		// handler, and the p.Run error path (both of which os.Exit past defers).
		setEmbeddedTerminalCleanup(func() {
			sessionInput.Deactivate()
			sessionOutput.ReleaseEmbeddedCursor()
		})
		defer runEmbeddedTerminalCleanup()
		homeModel.SetSessionIO(sessionInput, sessionOutput)
		programOptions = append(
			programOptions,
			// The embedded terminal may request all-motion mouse reporting even
			// while Bubble Tea owns the outer TTY. The input router translates
			// coordinates before forwarding those events to the child tmux client.
			tea.WithMouseAllMotion(),
			tea.WithReportFocus(),
			tea.WithInput(ui.NewTUIRouterInput(sessionInput)),
			tea.WithOutput(sessionOutput),
		)
	} else {
		// Preserve the original Agent Deck protocol exactly when the feature is
		// omitted or disabled: cell-motion mouse tracking, no focus reporting,
		// and only the existing CSI-u compatibility reader around stdin.
		programOptions = append(
			programOptions,
			tea.WithMouseCellMotion(),
			tea.WithInput(ui.NewTUIInput(os.Stdin)),
		)
	}
	p := tea.NewProgram(homeModel, programOptions...)
	tuiProgram.Store(p)
	defer tuiProgram.Store(nil)
	// Unapproved worktree hooks are asked about in a TUI dialog (the TUI owns
	// the terminal, so the git layer cannot prompt on stdin here).
	git.SetScriptConsentPrompter(ui.NewHookTrustPrompter(p.Send))
	defer git.SetScriptConsentPrompter(nil)

	maintenanceCtx, maintenanceCancel := context.WithCancel(context.Background())
	defer maintenanceCancel()

	// #3412: fork children (every tmux poll) must not print onto the TUI's
	// terminal through the fd 2 they inherit before exec. fd 2 is diverted
	// before the maintenance worker starts and back on the terminal when
	// this returns, before the run error is reported or the process
	// restarts in place. Children forked before the divert cannot print
	// over the TUI: the divert waits on syscall.ForkLock for every fork in
	// flight to exec, and Bubble Tea switches to the alternate screen only
	// inside p.Run.
	tuiRunning.Store(true)
	_, runErr, stderrRestoreErr := runWithForkChildStderrDiverted(func() {
		// Start maintenance worker (background goroutine, respects config toggle)
		session.StartMaintenanceWorker(maintenanceCtx, func(result session.MaintenanceResult) {
			p.Send(ui.MaintenanceCompleteMsg{Result: result})
		})
	}, p.Run)
	tuiRunning.Store(false)
	// Every way out of the TUI ends here, also a signal Bubble Tea took itself
	// or a run error, which skip performFinalShutdown. A return, an exit and
	// the in-place restart below would all drop open control clients at once.
	tmux.CloseControlClients()
	stderrNotRestored := reportStderrRestoreError(os.Stderr, stderrRestoreErr)
	printDeferredInstallNotice()
	homeModel.CloseTelemetryAfterRun(runErr)
	if runErr != nil {
		reportTUIRunError(runErr)
		exitCLI(1)
	}

	// In-place restart (restart_deck hotkey or auto_restart): the TUI has
	// flushed its state and restored the terminal, so replace this process
	// with the executable on disk using the same args and environment plus
	// the hand-off (selected session, old version). The target was probed
	// with `<exe> version` before the restart was armed and is stat-checked
	// again inside ExecSelf, so the exec practically cannot fail; if it
	// still does there is no TUI to go back to, so say so and exit non-zero.
	if exe, ok := homeModel.RestartTarget(); ok {
		maintenanceCancel()
		if stderrNotRestored {
			// The new image would inherit /dev/null as its stderr.
			fmt.Fprintln(os.Stderr, "Could not restart in place (stderr was not restored). Run `agent-deck` again.")
			exitCLI(1)
		}
		if err := execSelfRestart(os.Stdout, session.GetTmuxSettings(), exe, homeModel.RestartHandoff()); err != nil {
			fmt.Fprintf(os.Stderr, "Could not restart in place (%v). Run `agent-deck` again.\n", err)
			exitCLI(1)
		}
	}
}

// headlessAutoRestartEnabled is the shared gate for the headless
// self-restart paths (`web --no-tui`, the remote agent): [updates]
// .auto_restart is on and nothing marks this process as test-, CI- or
// script-driven (update.AutoUpdateSuppressed, issue #2251). Daemons keep
// their idle-point restart otherwise; only the terminal rule of the TUI
// does not apply to them.
func headlessAutoRestartEnabled() bool {
	if reason := headlessAutoUpdateSuppressed(); reason != "" {
		logging.ForComponent(logging.CompUpdate).Info("auto_update_suppressed", slog.String("reason", reason))
		return false
	}
	return session.GetUpdateSettings().GetAutoRestart()
}

// headlessAutoUpdateSuppressed is a seam over update.AutoUpdateSuppressed
// so tests can drive both outcomes (the real one always suppresses under
// go test).
var headlessAutoUpdateSuppressed = update.AutoUpdateSuppressed

// startHeadlessSelfRestart makes `web --no-tui` pick up an installed
// update on its own: once a newer binary is on disk and idle reports no
// request in flight, the process re-execs itself with the same args and
// environment, so the server comes back on the same port (the listener
// closes with the exec; Go listeners set SO_REUSEADDR). Nothing is shut
// down first on purpose: a graceful Shutdown would return Start() and
// race main's exit against the exec, while the exec itself is atomic
// from the kernel's point of view. Only the tmux control clients leave
// first (restartHeadless). Open event streams reconnect from the browser. Off with [updates].auto_restart = false, for Homebrew-managed
// binaries (brew owns those), and under AGENTDECK_SKIP_UPDATE_CHECK.
func startHeadlessSelfRestart(ctx context.Context, idle func() bool) {
	webLog := logging.ForComponent(logging.CompWeb)
	if !headlessAutoRestartEnabled() {
		webLog.Debug("self_restart_disabled", slog.String("reason", "auto_restart off or update check skipped"))
		return
	}
	if _, _, managed, _ := update.DetectHomebrewManagedInstall(); managed {
		webLog.Debug("self_restart_disabled", slog.String("reason", "homebrew-managed install"))
		return
	}
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return
	}
	w := &update.Watcher{
		Exe:            exe,
		RunningVersion: Version,
		Idle:           idle,
		Restart:        restartHeadless,
		Log:            webLog,
	}
	go w.Run(ctx)
}

// headlessExecSelf is a seam over update.ExecSelf for tests.
var headlessExecSelf = update.ExecSelf

// restartHeadless replaces this process with exe. The exec closes the stdin of
// every tmux control client at the same moment, which can abort the tmux
// server and all its sessions (#3783), so they leave first, within a fixed
// limit. If the exec fails the server keeps running and may open them again.
func restartHeadless(exe string) error {
	if err := update.CheckExecutable(exe); err != nil {
		return err
	}
	reopen := tmux.CloseControlClients()
	defer reopen()
	return headlessExecSelf(exe, nil)
}

// startHeadlessAutoInstall makes `web --no-tui` install a release that
// lands while it runs, the way an open TUI does: every
// update.RecheckInterval it asks the cache-backed check and, with
// [updates].auto_install on, runs `<exe> update --unattended --trigger
// web` (lock-protected, so a TUI or the timer doing the same is harmless).
// startHeadlessSelfRestart then re-execs into the new file at the next
// idle point. Same gates as the restart: nothing when the process is test-,
// CI- or script-driven (issue #2251) or Homebrew owns the binary, and no
// check at all while [updates] check_enabled = false (asked every tick).
func startHeadlessAutoInstall(ctx context.Context) {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return
	}
	inst := newHeadlessAutoInstaller(exe, func() bool {
		_, _, managed, _ := update.DetectHomebrewManagedInstall()
		return managed
	})
	if inst == nil {
		return
	}
	go inst.Run(ctx)
}

// newHeadlessAutoInstaller builds the daemon's installer, or nil when the
// process must not install on its own.
func newHeadlessAutoInstaller(exe string, homebrewManaged func() bool) *update.Installer {
	webLog := logging.ForComponent(logging.CompWeb)
	if reason := headlessAutoUpdateSuppressed(); reason != "" {
		webLog.Info("auto_install_suppressed", slog.String("reason", reason))
		return nil
	}
	if homebrewManaged() {
		webLog.Debug("auto_install_disabled", slog.String("reason", "homebrew-managed install"))
		return nil
	}
	return &update.Installer{
		Exe:            exe,
		RunningVersion: Version,
		Trigger:        "web",
		Interval:       session.GetUpdateSettings().GetCheckInterval(),
		Off:            session.AutomaticUpdatesOff,
		Enabled:        func() bool { return session.GetUpdateSettings().GetAutoInstall() },
		Log:            webLog,
	}
}

// headlessEnsureUpdateTimer is web --no-tui's timer heal; a seam so tests
// never touch the host's launchd or systemd.
var headlessEnsureUpdateTimer = session.AutoEnsureUpdateTimer

// headlessTimerRepoint is web --no-tui's timer heal while automatic updates
// are off: it asks the gate at start and every interval, and the first time
// it says off it runs the heal once and stops. With updates off the heal
// checks and installs nothing; it only points a timer that reads another,
// updates-on config.toml (one installed before the timer carried
// XDG_CONFIG_HOME reads ~/.config) at this one. With updates on it never
// heals: the unattended child of an install does that, as before.
type headlessTimerRepoint struct {
	off      func() string
	heal     func(*slog.Logger) (update.TimerEnsureResult, error)
	interval time.Duration
	log      *slog.Logger
}

// newHeadlessTimerRepoint builds it, or nil when the process is test-, CI-
// or script-driven (update.AutoUpdateSuppressed).
func newHeadlessTimerRepoint() *headlessTimerRepoint {
	if reason := headlessAutoUpdateSuppressed(); reason != "" {
		return nil
	}
	return &headlessTimerRepoint{
		off:      session.AutomaticUpdatesOff,
		heal:     headlessEnsureUpdateTimer,
		interval: update.RecheckInterval,
		log:      logging.ForComponent(logging.CompWeb),
	}
}

// run blocks until ctx is done or the one heal has run.
func (p *headlessTimerRepoint) run(ctx context.Context) {
	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()
	for {
		if p.off() != "" {
			res, err := p.heal(p.log)
			switch {
			case err != nil:
				p.log.Warn("headless_update_timer_repoint_failed", slog.String("action", res.Action), slog.String("error", err.Error()))
			case res.Changed():
				p.log.Info("headless_update_timer_repointed", slog.String("action", res.Action), slog.String("line", res.Line()))
			default:
				p.log.Info("headless_update_timer_repoint_skipped", slog.String("action", res.Action), slog.String("reason", res.Reason))
			}
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// startHeadlessTimerRepoint runs headlessTimerRepoint on its own goroutine
// until ctx (web --no-tui's watch context) is done.
func startHeadlessTimerRepoint(ctx context.Context) {
	if p := newHeadlessTimerRepoint(); p != nil {
		go p.run(ctx)
	}
}

// configurePermissionWarnings sends config-file permission warnings (an
// unsafe config.toml, a skipped dir-local config) to stderr for plain CLI
// commands. The TUI (no subcommand, or `web`) must not write over the screen
// and quiet commands feed other programs; both keep them in the debug log.
func configurePermissionWarnings(rawArgs []string) {
	_, args := extractProfileFlag(rawArgs)
	if len(args) > 0 && !storeRootQuietCommands[args[0]] && args[0] != "web" {
		session.SetPermissionWarningWriter(os.Stderr)
	}
}

// storeRootQuietCommands never print the profile store WARNING to stderr:
// hook and completion handlers feed other programs, and doctor, health and
// migrate-paths report the layout themselves. discover is strictly
// read-only, so it also skips the state-root chmod and the install-default
// config.toml write that every other command may do once.
var storeRootQuietCommands = map[string]bool{
	"hook-handler":  true,
	"__complete":    true,
	"completion":    true,
	"doctor":        true,
	"health":        true,
	"perf":          true,
	"migrate-paths": true,
	"discover":      true,
	"telemetry":     true,
	"version":       true,
	"--version":     true,
	"-v":            true,
	"help":          true,
	"--help":        true,
	"-h":            true,
}

// commandRegistry lists every token that main()'s dispatch switch treats
// as a subcommand. extractProfileFlag stops honoring the global -p/--profile
// flag once it reaches one of these, so a subcommand that defines its own -p
// (launch/add --parent, group move --position) is not shadowed by the global
// profile flag. KEEP IN SYNC with the switch in main().
var commandRegistry = map[string]bool{
	"add": true, "accounts": true, "harness": true, "limits": true, "doctor": true, "perf": true, "health": true, "list": true, "ls": true, "remove": true, "rm": true,
	"rename": true, "mv": true, "status": true, "profile": true, "update": true,
	"session": true, "fleet": true, "autostart": true, "mcp": true, "plugin": true, "skill": true, "secret": true, "secrets": true, "mcp-proxy": true,
	"group": true, "try": true, "launch": true, "conductor": true,
	"agents": true, "agent": true,
	"telegram-doctor": true, "watcher": true, "openclaw": true, "oc": true,
	"remote": true, "remote-agent": true, "provider": true, "system": true, "worktree": true, "wt": true, "costs": true, "stats": true, "discover": true, "open": true, "switch": true, "todo": true, "ask": true, "browser": true, "file": true, "events": true, "triggers": true, "orders": true, "trace": true, "daemon": true, "usage": true, "web": true, "config": true, "recall": true, "connect": true, "voice": true, "needs-me": true,
	"uninstall": true, "migrate-paths": true, "hook-handler": true,
	"codex-notify": true, "hooks": true, "codex-hooks": true, "gemini-hooks": true,
	"hermes-hooks": true, "kimi-hooks": true, "cursor-hooks": true, "tmux-hooks": true, "pi-hooks": true, "deepseek": true, "notify-daemon": true,
	"run-task": true, "inbox": true, "msg": true, "feedback": true, "whats-new": true, "telemetry": true,
	"debug-dump": true, "version": true, "--version": true, "-v": true,
	"help": true, "--help": true, "-h": true, "completion": true,
	"__complete": true,
}

// extractProfileFlag extracts the global -p or --profile flag from args,
// returning the profile and remaining args.
//
// The global flag is only honored BEFORE the subcommand token. Without this
// boundary, `agent-deck launch . -p <parent>` had its -p swallowed here as a
// profile: handleLaunch then opened profiles/<parent>/state.db (a phantom
// per-id profile DB, invisible to the default-profile TUI) and the launch
// subcommand's own --parent went unset, so the child was never linked. The
// same collision affected `add -p <parent>` and `group move -p <position>`.
// The long-form --parent was unaffected because it is not matched here.
func extractProfileFlag(args []string) (string, []string) {
	var profile string
	var remaining []string

	for i := 0; i < len(args); i++ {
		arg := args[i]

		// Reached the subcommand: global flag parsing is over. Everything from
		// here belongs to the subcommand, which may define its own -p.
		if commandRegistry[arg] {
			remaining = append(remaining, args[i:]...)
			return profile, remaining
		}

		// Check for -p=value or --profile=value
		if strings.HasPrefix(arg, "-p=") {
			profile = strings.TrimPrefix(arg, "-p=")
			continue
		}
		if strings.HasPrefix(arg, "--profile=") {
			profile = strings.TrimPrefix(arg, "--profile=")
			continue
		}

		// Check for -p value or --profile value
		if arg == "-p" || arg == "--profile" {
			if i+1 < len(args) {
				profile = args[i+1]
				i++ // Skip the value
				continue
			}
		}

		remaining = append(remaining, arg)
	}

	return profile, remaining
}

// extractAllowRepoScriptsFlag extracts --run-hooks (and its pre-1.16.22
// spelling --allow-repo-scripts) plus --trust from args, returning whether
// each was present and the args with them removed. Mirrors
// the usual boolean-flag scan: supports the bare flag
// and =true/false/1. --trust is only consumed when a run-hooks flag is
// present, so it never steals a --trust meant for another subcommand.
func extractAllowRepoScriptsFlag(args []string) (allow, trust bool, remaining []string) {
	isRunHooks := func(a string) (bool, bool) {
		for _, name := range []string{"--run-hooks", "--allow-repo-scripts"} {
			if a == name {
				return true, true
			}
			if v, ok := strings.CutPrefix(a, name+"="); ok {
				return true, v == "true" || v == "1"
			}
		}
		return false, false
	}
	// Arguments after "--" are data (a message, say), never global flags.
	flagArgs, rest := args, []string(nil)
	if i := slices.Index(args, "--"); i >= 0 {
		flagArgs, rest = args[:i], args[i:]
	}
	present := false
	for _, a := range flagArgs {
		if ok, _ := isRunHooks(a); ok {
			present = true
		}
	}
	remaining = make([]string, 0, len(args))
	for _, a := range flagArgs {
		if ok, v := isRunHooks(a); ok {
			allow = v
			continue
		}
		if present && a == "--trust" {
			trust = true
			continue
		}
		remaining = append(remaining, a)
	}
	return allow, trust, append(remaining, rest...)
}

// extractGroupFlag extracts -g or --group from args, returning the group path and remaining args.
// This only applies to the TUI launch path; subcommands like add/launch have their own -g flag.
func extractGroupFlag(args []string) (string, []string) {
	var group string
	var remaining []string

	for i := 0; i < len(args); i++ {
		arg := args[i]

		// Check for -g=value or --group=value
		if strings.HasPrefix(arg, "-g=") {
			group = strings.TrimPrefix(arg, "-g=")
			continue
		}
		if strings.HasPrefix(arg, "--group=") {
			group = strings.TrimPrefix(arg, "--group=")
			continue
		}

		// Check for -g value or --group value
		if arg == "-g" || arg == "--group" {
			if i+1 < len(args) {
				group = args[i+1]
				i++ // Skip the value
				continue
			}
		}

		remaining = append(remaining, arg)
	}

	return group, remaining
}

// extractSelectFlag extracts --select <session-id-or-title> from args (#709).
// Unlike -g / --group, --select does NOT scope the TUI to one group — it only
// positions the cursor on a matching session while keeping every group visible.
func extractSelectFlag(args []string) (string, []string) {
	var selectVal string
	var remaining []string

	for i := 0; i < len(args); i++ {
		arg := args[i]

		if strings.HasPrefix(arg, "--select=") {
			selectVal = strings.TrimPrefix(arg, "--select=")
			continue
		}
		if arg == "--select" {
			if i+1 < len(args) {
				selectVal = args[i+1]
				i++
				continue
			}
		}

		remaining = append(remaining, arg)
	}

	return selectVal, remaining
}

// isDuplicateSessionAt and generateUniqueTitleAt live in session_location.go,
// where they compare WHERE A SESSION RUNS instead of its ProjectPath string. For an
// --ssh session ProjectPath is only a local placeholder, so the old string
// comparison reported every remote session registered from one directory as
// co-located with every other one (#1850, #1852).

// isWorktreeAlreadyExistsError detects whether git worktree creation failed because
// the destination path already exists. This preserves friendly UX while avoiding
// TOCTOU race windows from separate filesystem pre-checks.
func isWorktreeAlreadyExistsError(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "already exists")
}

// resolveAutoParentInstanceChecked distinguishes a top-level invocation (no
// managed caller identity) from a child creation whose authoritative injected
// identity is stale. The latter must fail at creation instead of silently
// producing an orphan that can only be discovered in delivery dead-letter.
func resolveAutoParentInstanceChecked(instances []*session.Instance) (*session.Instance, string) {
	candidates := []string{
		strings.TrimSpace(os.Getenv("AGENT_DECK_SESSION_ID")),
		strings.TrimSpace(os.Getenv("AGENTDECK_INSTANCE_ID")),
	}
	authoritative := ""
	for _, candidate := range candidates {
		if candidate != "" {
			authoritative = candidate
			break
		}
	}

	seen := map[string]bool{}
	resolve := func(candidate string) *session.Instance {
		if candidate == "" || seen[candidate] {
			return nil
		}
		seen[candidate] = true
		inst, _, _ := ResolveSession(candidate, instances)
		return inst
	}
	for _, candidate := range candidates {
		if inst := resolve(candidate); inst != nil {
			return inst, ""
		}
	}
	// The tmux probe runs last, only when the environment named no session.
	// The tmux name ends in a random suffix, so it is matched whole.
	if inst := instanceOwningTmuxName(currentAgentDeckTmuxName(), instances); inst != nil {
		return inst, ""
	}
	return nil, authoritative
}

// resolveGroupPathForAdd resolves a user-provided group selector to a stored group path.
// It accepts exact paths, normalized paths, and case-insensitive group display names.
// A selector matching no group names a new one and resolves to the path `group
// create` would store for it (session.CanonicalGroupPath).
// A display name shared by several groups is an error listing the candidate
// paths; the selector is still returned so callers that ignore it keep it as is.
func resolveGroupPathForAdd(groupTree *session.GroupTree, groupSelector string) (string, error) {
	if groupTree == nil || groupSelector == "" {
		return groupSelector, nil
	}

	if _, exists := groupTree.Groups[groupSelector]; exists {
		return groupSelector, nil
	}

	normalized := strings.ToLower(strings.ReplaceAll(groupSelector, " ", "-"))
	if _, exists := groupTree.Groups[normalized]; exists {
		return normalized, nil
	}

	// Groups is a map: taking the first name match would pick a random group
	// when the same name exists under several parents.
	var matches []string
	for path, group := range groupTree.Groups {
		if strings.EqualFold(group.Name, groupSelector) {
			matches = append(matches, path)
		}
	}
	switch len(matches) {
	case 0:
		// A new group: the path `group create` would store for this name, so
		// the session and the group created for it share one path.
		canonical, err := newGroupPath(groupTree, groupSelector)
		if err != nil {
			return groupSelector, err
		}
		if canonical != "" {
			return canonical, nil
		}
		return groupSelector, nil
	case 1:
		return matches[0], nil
	default:
		sort.Strings(matches)
		return groupSelector, fmt.Errorf("group %q is ambiguous: %s; use the full path", groupSelector, strings.Join(matches, ", "))
	}
}

// newGroupPath returns the path a group named by a selector that matches no
// group gets: session.CanonicalGroupPath, level by level, where a level that
// matches an existing group's path in another case is that group ("big
// org/New" lands under an existing "Big-Org"). A level that matches several
// existing groups in another case is an error listing them, as for a whole
// selector, instead of a further group next to them.
func newGroupPath(groupTree *session.GroupTree, selector string) (string, error) {
	path := ""
	for _, level := range strings.Split(session.CanonicalGroupPath(selector), "/") {
		if level == "" {
			continue
		}
		candidate := strings.TrimPrefix(path+"/"+level, "/")
		if _, ok := groupTree.Groups[candidate]; !ok {
			var folded []string
			for existing := range groupTree.Groups {
				if strings.EqualFold(existing, candidate) {
					folded = append(folded, existing)
				}
			}
			switch len(folded) {
			case 0:
			case 1:
				candidate = folded[0]
			default:
				sort.Strings(folded)
				return "", fmt.Errorf("group %q is ambiguous: %s; use the full path", selector, strings.Join(folded, ", "))
			}
		}
		path = candidate
	}
	return path, nil
}

// derivedGroupPath returns the group path a new session gets when no group is
// named and derived is the name taken from its project directory
// (session.GroupPathForProject). A group stored under exactly that name is kept:
// older sessions may be in it. Otherwise it is the path `group create` would
// store, so a directory "My Proj" makes the one group "My-Proj", not that plus
// a second group at the raw name.
func derivedGroupPath(groupTree *session.GroupTree, derived string) string {
	if derived == "" || derived == session.DefaultGroupPath || derived == session.DefaultGroupName {
		return derived
	}
	if groupTree != nil {
		if _, ok := groupTree.Groups[derived]; ok {
			return derived
		}
	}
	if canonical := session.CanonicalGroupPath(derived); canonical != "" {
		return canonical
	}
	return derived
}

// shouldLockTitle is the #1615-class chokepoint deciding whether a new CLI
// session's title is locked against Claude's folder-name sync. An explicit
// user title locks, as do the explicit lock flags.
func shouldLockTitle(userProvidedTitle, titleLockFlag, noTitleSyncFlag bool) bool {
	return userProvidedTitle || titleLockFlag || noTitleSyncFlag
}

// handleAdd adds a new session from CLI
func handleAdd(profile string, args []string) {
	handleAddCommand(profile, args, nil)
}

func handleAddCommand(profile string, args []string, inspectFlags func(*flag.FlagSet)) {
	fs := flag.NewFlagSet("add", flag.ContinueOnError)
	title := fs.String("title", "", "Session title (defaults to folder name)")
	titleShort := fs.String("t", "", "Session title (short)")
	group := fs.String("group", "", "Group path (defaults to parent folder)")
	groupShort := fs.String("g", "", "Group path (short)")
	command := fs.String("cmd", "", "Tool/command to run (e.g., 'claude' or 'codex --dangerously-bypass-approvals-and-sandbox')")
	commandShort := fs.String("c", "", "Tool/command to run (short)")
	wrapper := fs.String(
		"wrapper",
		"",
		"Wrapper command (use {command} to include tool command, e.g., 'nvim +\"terminal {command}\"'; an unquoted {command} after a prefix gets a compound command (&&, ;, |, export ...) as one bash -c argv, so for remote use --ssh or quote {command})",
	)
	parent := fs.String("parent", "", "Parent session (creates sub-session, inherits group)")
	parentShort := fs.String("p", "", "Parent session (short)")
	noParent := fs.Bool("no-parent", false, "Disable automatic parent linking (use 'session set-parent' later to link manually)")
	noTransitionNotify := fs.Bool("no-transition-notify", false, "Suppress transition event notifications to parent session")
	// #697: conductor-friendly title lock. When set, Claude's session name
	// (--name / /rename) never overwrites the agent-deck title. --no-title-sync
	// is an alias for discoverability.
	titleLock := fs.Bool("title-lock", false, "Lock session title so Claude's session name never overrides it (#697)")
	noTitleSync := fs.Bool("no-title-sync", false, "Alias for --title-lock")
	noIdentity := fs.Bool("no-identity", false, "Do not inject the agent-deck session identity block into the harness (global default: [launch] inject_identity)")
	quickCreate := fs.Bool("quick", false, "Create a quick session with a machine-generated handle; TUI shows Claude's live task description when available")
	quickCreateShort := fs.Bool("Q", false, "Create a quick session (short)")
	installCodexHooks := fs.Bool("install-codex-hooks", false, "Install a missing Codex notify hook in the shared Codex home; persists independently of this session")
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	quiet := fs.Bool("quiet", false, "Minimal output")
	quietShort := fs.Bool("q", false, "Minimal output (short)")
	attach := fs.Bool("attach", false, "Start and attach to the session immediately after creating it (requires an interactive terminal; not supported with --ssh)")

	// Worktree flags
	worktreeBranch := fs.String("w", "", "Create session in git worktree for branch (not supported with --ssh)")
	worktreeBranchLong := fs.String("worktree", "", "Create session in git worktree for branch (not supported with --ssh)")
	newBranch := fs.Bool("b", false, "Create new branch (use with --worktree; not supported with --ssh)")
	newBranchLong := fs.Bool("new-branch", false, "Create new branch")
	worktreeLocation := fs.String("location", "", "Worktree location: sibling, subdirectory, or custom path")

	// MCP flag - can be specified multiple times
	var mcpFlags []string
	fs.Func("mcp", "MCP to attach (can specify multiple times; Codex writes $CODEX_HOME/config.toml)", func(s string) error {
		mcpFlags = append(mcpFlags, s)
		return nil
	})

	// Plugin channel flag - can be specified multiple times; requires -c claude.
	// Persisted on Instance.Channels and emitted as one --channels <entry> per channel on every
	// claude Start/Restart so plugin channels deliver inbound messages.
	var channelFlags []string
	fs.Func("channel", "Plugin channel id (can specify multiple times); requires -c claude", func(s string) error {
		channelFlags = append(channelFlags, s)
		return nil
	})

	// Plugin enablement flag — repeatable, catalog-only, claude-only.
	// Persisted on Instance.Plugins; resolved at spawn through
	// [plugins.<name>] in the user config and applied via the
	// per-session scratch settings.json (RFC docs/rfc/PLUGIN_ATTACH.md).
	var pluginFlags []string
	fs.Func("plugin", fmt.Sprintf("Catalog plugin to enable for this session (can specify multiple times); requires -c claude; configure in [plugins.<name>] in %s", effectiveUserConfigPathForHelp()), func(s string) error {
		pluginFlags = append(pluginFlags, s)
		return nil
	})
	noChannelLink := fs.Bool("no-channel-link", false, "Disable auto-link between --plugin entries with emits_channel=true and --channel (RFC §4.7)")

	// Recall phase 1: creation-time hints (docs/recall.md). Written to
	// state.db right after the session row exists.
	creationHints := registerCreationHintFlags(fs)

	// Extra claude CLI tokens - repeatable; each invocation is one already-
	// tokenised arg (e.g. --extra-arg --agent --extra-arg reviewer).
	// Persisted on Instance.ExtraArgs (plaintext — do NOT pass secrets) and
	// appended verbatim to every claude Start/Restart/Fork command via
	// buildClaudeExtraFlags.
	var extraArgFlags []string
	fs.Func("extra-arg", "Extra claude CLI token (can specify multiple times); requires -c claude; persisted plaintext — no secrets", func(s string) error {
		if err := session.ValidateClaudeExtraArgToken(s); err != nil {
			return err
		}
		extraArgFlags = append(extraArgFlags, s)
		return nil
	})
	instructionsFileFlags := registerInstructionsFileFlag(fs)

	// --create-dir is what the TUI's remote new-session dialog forwards after
	// the user confirms creating a missing directory on the server; the local
	// dialog asks the same question and calls os.MkdirAll itself.
	createDir := fs.Bool("create-dir", false, "Create the project directory when it does not exist (like mkdir -p)")
	trustFolder := fs.Bool("trust-folder", false, "Let agent-deck mark this folder trusted for the tool (adds it to [security] trusted_folders in config.toml)")

	// Sandbox flags
	sandbox := fs.Bool("sandbox", false, "Run session in Docker sandbox")
	sandboxImage := fs.String("sandbox-image", "", "Docker image for sandbox (overrides config default)")

	// SSH remote flags
	sshHost := fs.String("ssh", "", "SSH destination (e.g., user@host)")
	sshRemotePath := fs.String("remote-path", "", "Remote working directory (used with --ssh)")

	// Resume session flag
	resumeSession := fs.String("resume-session", "", "Claude session ID to resume (skips new session creation)")
	modelID := fs.String("model", "", "Model ID/version to use for this session (claude, codex, gemini, opencode, kimi, antigravity)")
	effort := fs.String("effort", "", "Reasoning effort for this session (claude: low, medium, high, xhigh, max; codex: minimal, low, medium, high, xhigh, max, ultra)")
	yoloMode := fs.Bool("yolo", false, "Full auto-approve for Gemini, Codex or Hermes; Kimi: Ask When Needed (middle tier)")
	geminiYoloMode := fs.Bool("gemini-yolo", false, "Enable YOLO mode (alias for --yolo)")
	autoMode := fs.Bool("auto", false, "Kimi only: Never Ask (full auto-approve)")
	claudeFlags := registerClaudeOptionFlags(fs) // the dialog's Claude Options rows

	// Socket isolation (v1.7.50+, issue #687). Overrides the installation-
	// wide `[tmux].socket_name` for this one session. Empty = fall back to
	// config. Captured once at creation and persisted on the Instance —
	// subsequent start/restart/revive always target the same socket.
	tmuxSocket := fs.String("tmux-socket", "", "tmux -L socket name for this session (overrides [tmux].socket_name)")

	// Per-session named account slot (#924). Maps to
	// [profiles.<account>.claude].config_dir in ~/.agent-deck/config.toml
	// and becomes the most-specific level of CLAUDE_CONFIG_DIR resolution.
	// Empty = fall through to conductor/group/env/profile/global/default.
	account := fs.String("account", "", "Named account slot (uses its per-tool config_dir; overrides AGENTDECK_ACCOUNT)")

	capabilities := fs.Bool("capabilities", false, "Report authoritative creation fields and host catalogs (requires --json)")
	startupQuery := fs.String("startup-query", "", "Claude startup query, delivered once on initial start")
	var additionalPaths []string
	fs.Func("additional-path", "Additional project directory on this host (repeatable)", func(value string) error { additionalPaths = append(additionalPaths, value); return nil })
	if inspectFlags != nil {
		inspectFlags(fs)
		return
	}

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck add [path] [options]")
		fmt.Println()
		fmt.Println("Add a new session to Agent Deck.")
		fmt.Println()
		fmt.Println("Arguments:")
		fmt.Println("  [path]    Project directory (default: group default_path, then global default_path,")
		fmt.Println("            then the group's most recent session path, then current directory)")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
		fmt.Println()
		fmt.Println("Examples:")
		fmt.Println("  agent-deck add                       # Use current directory")
		fmt.Println("  agent-deck add /path/to/project")
		fmt.Println("  agent-deck add -t \"My Project\" -g \"work\"")
		fmt.Println("  agent-deck add -c claude .")
		fmt.Println("  agent-deck add -c codex --model gpt-5.5 .")
		fmt.Println("  agent-deck add -c claude --model claude-opus-5 --effort high .")
		fmt.Println("  agent-deck add -c claude --skip-permissions --chrome --continue .   # the dialog's Claude Options rows")
		fmt.Println("  agent-deck add -c gemini --model gemini-3.1-pro-preview .")
		fmt.Println("  agent-deck -p work add               # Add to 'work' profile")
		fmt.Println("  agent-deck add -t \"Sub-task\" --parent \"Main Project\"  # Create sub-session")
		fmt.Println("  agent-deck add -t \"Research\" -c claude --mcp memory --mcp sequential-thinking /tmp/x")
		fmt.Println("  agent-deck add -c codex --mcp memory .  # writes to Codex config.toml")
		fmt.Println("  agent-deck add -t \"Bot\" -c claude --channel plugin:telegram@user/repo .  # subscribe to plugin channel")
		fmt.Println("  agent-deck add -c opencode --wrapper \"nvim +'terminal {command}' +'startinsert'\" .")
		fmt.Println("  agent-deck add -c \"codex --dangerously-bypass-approvals-and-sandbox\" .")
		fmt.Println("  agent-deck add -c gemini --yolo .")
		fmt.Println("  agent-deck add -c claude -g work .   # -c is shorthand for --cmd")
		fmt.Println("  agent-deck add -g ard --no-parent -c claude .")
		fmt.Println("  agent-deck add --quick -c claude .   # Quick session; TUI shows Claude's live task description")
		fmt.Println()
		fmt.Println("Worktree Examples:")
		fmt.Println("  agent-deck add -w feature/login .    # Create worktree for existing branch")
		fmt.Println("  agent-deck add -w feature/new -b .   # Create worktree with new branch")
		fmt.Println("  agent-deck add --worktree fix/bug-123 --new-branch /path/to/repo")
		fmt.Println()
		fmt.Println("SSH Examples:")
		fmt.Println("  agent-deck add --ssh user@host --remote-path /home/user/project -c claude")
		fmt.Println("  agent-deck add /home/user/project --ssh user@host -c claude   # positional path shortcut for --remote-path; must be absolute")
		fmt.Println("  agent-deck add --ssh user@host -c claude -t \"remote-dev\"")
	}

	// Reorder args: move path to end so flags are parsed correctly
	// Go's flag package stops parsing at first non-flag argument
	// This allows: "add . -c claude" to work same as "add -c claude ."
	// #1923: catch --account swallowing the next flag because its own value was
	// omitted. `add` stores the account verbatim and never rejects an unknown
	// name, so otherwise the session is created against a bogus account and only
	// surfaces later as a quota error the user cannot trace back to here.
	//
	// Runs on the ORIGINAL argv, before reordering. A reorder pass that does
	// not recognise a flag as value-taking moves its value away, which can
	// leave two flags adjacent that the user never wrote that way — so
	// checking after it reports a mistake the user did not make (#1928).
	if err := checkFlagValueNotFlag(fs, args); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}

	if err := parseCLIFlags(fs, normalizeCreationArgs(fs, args)); err != nil {
		exitCLI(1)
	}
	if *capabilities {
		writeCreationCatalog(profile, fs, *jsonOutput)
		return
	}
	if *attach {
		if *jsonOutput || *sshHost != "" {
			NewCLIOutput(*jsonOutput, false).Error("--attach cannot be combined with --json or --ssh", ErrCodeInvalidOperation)
			exitCLI(2)
		}
		if !stdinStdoutIsTerminal() {
			NewCLIOutput(false, false).Error("--attach requires an interactive terminal", ErrCodeInvalidOperation)
			exitCLI(2)
		}
	}
	if *sshHost != "" {
		if err := session.ValidateSSHHost(*sshHost); err != nil {
			NewCLIOutput(*jsonOutput, false).Error("--ssh: "+err.Error(), ErrCodeInvalidOperation)
			exitCLI(1)
		}
	}
	if *sshHost != "" && len(additionalPaths) > 0 {
		NewCLIOutput(*jsonOutput, false).Error("--additional-path requires creation on the owning host; use remote add", ErrCodeInvalidOperation)
		exitCLI(1)
	}
	validatedAdditionalPaths, pathValidationErr := validateCreationPaths(additionalPaths)
	if pathValidationErr != nil {
		NewCLIOutput(*jsonOutput, false).Error(pathValidationErr.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	instructionsFiles, instructionsErr := normalizeInstructionsFileFlag(*instructionsFileFlags)
	if instructionsErr != nil {
		NewCLIOutput(*jsonOutput, false).Error("--instructions-file: "+instructionsErr.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}

	if *sshHost != "" && len(pluginFlags) > 0 {
		fmt.Fprintln(os.Stderr, "Warning: --plugin is persisted but cannot be installed or enabled automatically over SSH; configure the selected plugins in the remote Claude profile.")
	}

	// Path argument is optional; if omitted with -g/--group, we'll try group default_path.
	// Fix: sanitize input to remove surrounding quotes that cause issues.
	rawPathArg := strings.Trim(fs.Arg(0), "'\"")
	explicitPathProvided := rawPathArg != ""
	path := ""

	// Resolve worktree flags
	wtBranch := *worktreeBranch
	if *worktreeBranchLong != "" {
		wtBranch = *worktreeBranchLong
	}
	createNewBranch := *newBranch || *newBranchLong

	// Merge short and long flags
	sessionTitle := mergeFlags(*title, *titleShort)
	sessionGroup := mergeFlags(*group, *groupShort)
	explicitGroupProvided := strings.TrimSpace(sessionGroup) != ""
	sessionCommandInput := mergeFlags(*command, *commandShort)
	sessionCommandTool, sessionCommandResolved, sessionWrapperResolved, sessionCommandNote, sessionCommandIsPassthrough, cmdErr := resolveSessionCommand(sessionCommandInput, *wrapper)
	if cmdErr != nil {
		fmt.Printf("Error: %v\n", cmdErr)
		exitCLI(1)
	}
	selectedAccount, accountErr := resolveCLIAccountSlot(*account, sessionCommandTool, sessionCommandResolved, sessionCommandIsPassthrough)
	if accountErr != nil {
		NewCLIOutput(*jsonOutput, *quiet || *quietShort).Error(accountErr.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	sessionParent := mergeFlags(*parent, *parentShort)
	if sessionParent != "" && *noParent {
		fmt.Println("Error: --parent and --no-parent cannot be used together")
		exitCLI(1)
	}

	if err := validateCreationOptions(firstNonEmpty(sessionCommandTool, detectTool(sessionCommandInput)), selectedAccount, *modelID, *effort, *yoloMode || *geminiYoloMode, *autoMode, claudeFlags, mcpFlags, pluginFlags, channelFlags, extraArgFlags); err != nil {
		NewCLIOutput(*jsonOutput, false).Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	queryMode := "new"
	if *resumeSession != "" {
		queryMode = "resume"
	}
	if *claudeFlags.continueMode {
		queryMode = "continue"
	}
	if err := validateCreationStartupQuery(*startupQuery, firstNonEmpty(sessionCommandTool, detectTool(sessionCommandInput)), queryMode, *attach && *sshHost == "", extraArgFlags...); err != nil {
		NewCLIOutput(*jsonOutput, false).Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}

	// Validate --resume-session requires Claude
	if *resumeSession != "" {
		tool := firstNonEmpty(sessionCommandTool, detectTool(sessionCommandInput))
		if !session.IsClaudeCompatible(tool) {
			fmt.Println("Error: --resume-session only works with Claude sessions (-c claude)")
			exitCLI(1)
		}
		// #1815 (Codex review on #1830): the value below is passed to
		// MarkClaudeSessionIDVerified — it becomes a VOUCHED ownership
		// declaration — and is then interpolated into `--session-id "%s"`,
		// a double-quoted shell context where $(...) still substitutes.
		// "Operator-named" has to mean the operator named an actual
		// conversation id, so refuse anything that is not a bare UUID
		// rather than vouching for it or silently continuing unverified.
		if !session.IsBareClaudeSessionUUID(*resumeSession) {
			fmt.Println("Error: --resume-session must be a bare Claude conversation UUID " +
				"(8-4-4-4-12 lowercase hex, e.g. 91fd7978-1a2b-3c4d-5e6f-7a8b9c0d1e2f)")
			exitCLI(1)
		}
	}

	regLock, regLockErr := session.AcquireRegistrationLock(profile)
	if regLockErr != nil {
		NewCLIOutput(*jsonOutput, false).Error(fmt.Sprintf("failed to acquire session registration lock: %v", regLockErr), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	releaseRegistration := func() {
		if regLock != nil {
			regLock.Release()
			regLock = nil
		}
	}
	defer releaseRegistration()
	// Load existing sessions with profile
	storage, err := session.OpenStorage(profile, session.MayCreateProfile)
	if err != nil {
		fmt.Printf("Error: failed to initialize storage: %v\n", err)
		exitCLI(1)
	}

	instances, groups, err := storage.LoadWithGroups()
	if err != nil {
		fmt.Printf("Error: failed to load sessions: %v\n", err)
		exitCLI(1)
	}

	// #2683: an archived record holding this id would silently win the
	// duplicate-id guard and the new session would start fresh.
	if *resumeSession != "" {
		if msg, code := checkArchivedClaudeIDConflict(instances, nil, *resumeSession); msg != "" {
			NewCLIOutput(*jsonOutput, false).Error(msg, code)
			exitCLI(1)
		}
	}

	groupTree := session.NewGroupTreeWithGroups(instances, groups)

	// Seed groups declared in config.toml into the DB before resolving the
	// new session's group and working directory.
	if cfg, cfgErr := session.LoadUserConfig(); cfgErr == nil && cfg != nil {
		session.ReconcileDeclarativeGroups(groupTree, cfg)
	}

	// Resolve parent session (see selectLaunchParent)
	parentInstance, launchedBy, parentNote, parentErr := selectLaunchParent(sessionParent, *noParent, launchNestUnderParent(), instances)
	if parentErr != nil {
		message, _ := launchParentErrorParts(parentErr)
		fmt.Printf("Error: %s\n", message)
		exitCLI(1)
	}
	if parentNote != "" {
		fmt.Fprintln(os.Stderr, parentNote)
	}
	if parentInstance != nil {
		// handleAdd resolves `path` AFTER this block (see below), so the
		// cwd-derived group is not available here. Passing "" preserves
		// handleAdd's existing behavior; the #972 cwd-over-parent priority
		// is wired into `launch` where path is already known at this point.
		sessionGroup = resolveGroupSelection(sessionGroup, "", parentInstance.GroupPath, explicitGroupProvided, false)
	}

	// Resolve group selector to a canonical path when possible.
	typedGroup := sessionGroup
	if sessionGroup != "" {
		sessionGroup, err = resolveGroupPathForAdd(groupTree, sessionGroup)
		if err != nil {
			NewCLIOutput(*jsonOutput, false).Error(err.Error(), ErrCodeInvalidOperation)
			exitCLI(1)
		}
	}

	if explicitPathProvided {
		path, err = resolveAddPath(rawPathArg)
		if err != nil {
			fmt.Printf("Error: failed to resolve path: %v\n", err)
			exitCLI(1)
		}
	} else {
		// No explicit path provided: use the group's explicitly configured
		// default_path first, then global config default_path, then the
		// group's most-recent-session path, then cwd.
		//
		// #1879: the most-recent-session path is derived, not configured — it
		// must not shadow the global config default_path the way an explicit
		// per-group default_path does.
		var recentSessionPath string
		if sessionGroup != "" {
			if explicitPath, hasExplicit := groupTree.ExplicitDefaultPathForGroup(sessionGroup); hasExplicit {
				path = explicitPath
			} else {
				recentSessionPath = groupTree.RecentSessionPathForGroup(sessionGroup)
			}
		}
		if path == "" {
			if userCfg, cfgErr := session.LoadUserConfig(); cfgErr == nil {
				path = resolveConfiguredDefaultPath(userCfg.DefaultPath)
			}
		}
		if path == "" {
			path = recentSessionPath
		}
		if path == "" {
			path, err = os.Getwd()
			if err != nil {
				fmt.Printf("Error: failed to get current directory: %v\n", err)
				exitCLI(1)
			}
		}
	}

	if *startupQuery != "" {
		if err := validateStartupQueryCapacity(profile, sessionGroup, sessionParent, path, *noParent, true, true, nil); err != nil {
			NewCLIOutput(*jsonOutput, false).Error(err.Error(), ErrCodeInvalidOperation)
			exitCLI(1)
		}
	}
	if err := validateMultiRepoCreation(path, validatedAdditionalPaths, wtBranch, createNewBranch, *worktreeLocation); err != nil {
		NewCLIOutput(*jsonOutput, false).Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	if err := validatePrimaryCreationPath(path, validatedAdditionalPaths); err != nil {
		NewCLIOutput(*jsonOutput, false).Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	// Verify path exists and is a directory (skip for SSH remote sessions)
	if *sshHost != "" {
		// An explicitly given path (positional arg, e.g. `add <remote-path>
		// --ssh <host>`) names the REMOTE working directory when --ssh is in
		// play: the project lives on the remote host, so this is never a
		// local path to validate or launch tmux in. Prior to this fix an
		// explicit positional path was silently dropped on the floor here:
		// it became the session's local ProjectPath placeholder (nonsensical,
		// since it names a path that typically doesn't exist locally) while
		// SSHRemotePath stayed empty, so wrapForSSH never `cd`'d into it and
		// the session launched in the SSH login shell's default directory
		// instead of the intended remote worktree. Route it into
		// --remote-path (an explicit --remote-path flag still wins, matching
		// the documented `--ssh --remote-path` pattern) and fall back to CWD
		// as the local placeholder, exactly as the no-positional-path case
		// already does. Fixes asheshgoplani/agent-deck#1711 / #1710.
		// A positional path is routed as the RAW argument (rawPathArg, before
		// resolveAddPath's local ExpandPath/Abs above), never the already
		// locally-resolved `path`: see resolveSSHAddPaths' doc comment for why
		// local resolution of a remote path is never correct.
		if explicitPathProvided && *sshRemotePath != "" {
			fmt.Fprintf(os.Stderr, "warning: both a positional path (%q) and --remote-path (%q) were given; "+
				"the positional path is discarded, --remote-path is used\n", rawPathArg, *sshRemotePath)
		}
		var localPlaceholder string
		localPlaceholder, *sshRemotePath, err = resolveSSHAddPaths(explicitPathProvided, rawPathArg, *sshRemotePath)
		if err != nil {
			fmt.Printf("Error: %v\n", err)
			exitCLI(1)
		}
		path = localPlaceholder
	} else {
		info, err := os.Stat(path)
		if err != nil && *createDir {
			if mkErr := os.MkdirAll(path, 0o755); mkErr != nil {
				fmt.Printf("Error: failed to create directory %s: %v\n", path, mkErr)
				exitCLI(1)
			}
			info, err = os.Stat(path)
		}
		if err != nil {
			fmt.Printf("Error: path does not exist: %s\n", path)
			exitCLI(1)
		}
		if !info.IsDir() {
			fmt.Printf("Error: path is not a directory: %s\n", path)
			exitCLI(1)
		}
	}
	if *trustFolder && *sshHost == "" {
		if err := session.AddTrustedFolder(path); err != nil {
			fmt.Printf("Error: %v\n", err)
			exitCLI(1)
		}
	}

	// Handle worktree creation
	var worktreePath, worktreeRepoRoot, worktreeType string
	if wtBranch != "" && len(validatedAdditionalPaths) == 0 {
		// -w/-b worktree creation is a 100% local filesystem operation
		// (detectAndCreateBackend + git/jj worktree add below all run against
		// `path` on THIS machine). Combined with --ssh, `path` at this point
		// is the local CWD placeholder (see the --ssh branch above), never
		// the remote repo the director intended. Before this fix that meant
		// silently creating a worktree in the local Mac's checkout instead of
		// on the remote host, ignoring --remote-path entirely. Remote
		// worktree creation over SSH is not yet implemented, so refuse loudly
		// rather than repeat that silent local-Mac side effect. Workaround:
		// create the worktree on the remote host directly
		// (ssh <host> "cd <repo> && git worktree add <path> ..."), then
		// register it with `agent-deck add --ssh <host> --remote-path <path>`.
		// Tracking: asheshgoplani/agent-deck#1711 / #1710.
		if *sshHost != "" {
			fmt.Fprintln(os.Stderr, "Error: -w/--worktree (and -b) cannot be combined with --ssh; agent-deck cannot create a git worktree on a remote host yet")
			fmt.Fprintln(os.Stderr, "Workaround: create the worktree on the remote host directly, then register it:")
			fmt.Fprintln(os.Stderr, "  ssh "+*sshHost+" \"cd <remote-repo> && git worktree add <remote-worktree-path> "+wtBranch+"\"")
			fmt.Fprintln(os.Stderr, "  agent-deck add --ssh "+*sshHost+" --remote-path <remote-worktree-path> ...")
			exitCLI(1)
		}
		backend, err := detectAndCreateBackend(path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			exitCLI(1)
		}
		worktreeType = string(backend.Type())
		repoRoot := backend.RepoDir()

		// Determine worktree settings and apply configured branch prefix
		// (e.g., "$USER/" -> "dani.fernandez/") before validation/existence
		// checks. Resolved for repoRoot so directory-local
		// .agent-deck/config.toml overrides (#2093) apply before the
		// worktree path is calculated.
		wtSettings, err := session.GetWorktreeSettingsForDir(repoRoot)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: invalid directory-local config: %v\n", err)
			exitCLI(1)
		}
		wtBranch = wtSettings.ApplyBranchPrefix(wtBranch)

		// Pre-validate branch name for better error messages
		if err := git.ValidateBranchName(wtBranch); err != nil {
			fmt.Fprintf(os.Stderr, "Error: invalid branch name: %v\n", err)
			exitCLI(1)
		}

		// Check -b flag logic: if -b is passed, branch must NOT exist (user wants new branch)
		branchExists := backend.BranchExists(wtBranch)
		if createNewBranch && branchExists {
			fmt.Fprintf(
				os.Stderr,
				"Error: branch '%s' already exists (remove -b flag to use existing branch)\n",
				wtBranch,
			)
			exitCLI(1)
		}

		location, template := worktreeLocationAndTemplate(wtSettings, *worktreeLocation)

		// Generate worktree path
		worktreePath = backend.WorktreePath(vcs.WorktreePathOptions{
			Branch:    wtBranch,
			Location:  location,
			SessionID: git.GeneratePathID(),
			Template:  template,
		})

		// Check for an existing worktree for this branch before creating a new one
		if existingPath, err := backend.GetWorktreeForBranch(wtBranch); err == nil && existingPath != "" {
			fmt.Fprintf(os.Stderr, "Reusing existing worktree at %s for branch %s\n", existingPath, wtBranch)
			worktreePath = existingPath
		} else {
			// Ensure parent directory exists (needed for subdirectory mode)
			if err := os.MkdirAll(filepath.Dir(worktreePath), 0o755); err != nil {
				fmt.Fprintf(os.Stderr, "Error: failed to create parent directory: %v\n", err)
				exitCLI(1)
			}

			// Create worktree atomically (git handles existence checks).
			// This avoids a TOCTOU race from separate check-then-create steps.
			// Sparse state is inherited from `path` (the directory the user
			// pointed at), never from backend.RepoDir() — see #1708.
			setupErr, err := createWorktreeWithSetup(backend, worktreePath, wtBranch,
				wtSettings.CreateOptions(path),
				os.Stdout, os.Stderr, session.GetWorktreeSettings().SetupTimeout())
			if err != nil {
				if isWorktreeAlreadyExistsError(err) {
					fmt.Fprintf(os.Stderr, "Error: worktree already exists at %s\n", worktreePath)
					fmt.Fprintf(os.Stderr, "Tip: Use 'agent-deck add %s' to add the existing worktree\n", worktreePath)
					exitCLI(1)
				}
				fmt.Fprintf(os.Stderr, "Error: failed to create worktree: %v\n", err)
				exitCLI(1)
			}
			// A skipped (unapproved) hook already printed its notice above.
			if setupErr != nil && !errors.Is(setupErr, git.ErrWorktreeScriptNotApproved) {
				fmt.Fprintf(os.Stderr, "Warning: worktree setup script failed: %v\n", setupErr)
			}

			if !*jsonOutput {
				fmt.Printf("Created worktree at: %s\n", worktreePath)
			}
		}
		worktreeRepoRoot = repoRoot
		// Update path to point to worktree so session uses worktree as working directory
		path = worktreePath
	}

	// Default title to folder name
	if sessionTitle == "" {
		sessionTitle = filepath.Base(path)
	}

	// Track if user provided explicit title or we auto-generated from folder name
	userProvidedTitle := (mergeFlags(*title, *titleShort) != "")
	isQuick := *quickCreate || *quickCreateShort

	quietMode := *quiet || *quietShort
	out := NewCLIOutput(*jsonOutput, quietMode)

	// Registration is a read-decide-write window: the instance list loaded at
	// the top of this function answers "is this (title, location) taken?", and
	// the INSERT happens hundreds of lines later. A concurrent `add`/`launch`
	// can take the pair in between, so two racing `add -t dup <path>` runs would
	// both see "free" and both create — the exact state #1850 makes `add`
	// refuse — and two racing bumps would pick the same "(2)".
	//
	// The lock closes that window for goroutines AND for separate processes; the
	// re-read below is the half that matters, because a list loaded before the
	// lock is the stale snapshot the lock exists to invalidate. Released
	// explicitly right after the save so an interactive `--attach` does not hold
	// it for the length of the attach.
	freshInstances, freshGroups, reloadErr := reloadForRegistration(storage)
	if reloadErr != nil {
		// Never fall back to the pre-lock snapshot: that is the stale list the
		// lock exists to invalidate, and `add` would then rewrite the whole
		// instances table from it, erasing any row registered in between.
		out.Error(reloadErr.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	instances, groups = freshInstances, freshGroups

	// Where the session will ACTUALLY run. For an --ssh session `path` is only a
	// local placeholder (it defaults to the controller's working directory), so
	// deciding identity from it makes every remote session registered from one
	// directory look co-located with every other one (#1850 case 3). These are
	// the same two flag values assigned verbatim to the instance below, so the
	// decision and what gets stored cannot skew.
	addLocation := localLocation(path)
	if *sshHost != "" {
		addLocation = remoteLocation(*sshHost, *sshRemotePath)
	}

	if isQuick && !userProvidedTitle {
		// Quick mode: use auto-generated adjective-noun name
		sessionTitle = session.GenerateUniqueSessionName(instances, sessionGroup)
	} else {
		decision := decideAddTitle(instances, sessionTitle, addLocation, userProvidedTitle)
		if decision.Duplicate != nil {
			// #1850 case 1: this used to print a line and exit 0, with --json
			// ignored entirely, so a script could not tell "created" from
			// "already existed". Same ALREADY_EXISTS contract as `launch`.
			msg, code := decision.DuplicateError()
			out.ErrorWithData(msg, code, decision.DuplicateJSONFields())
			exitCLI(1)
		}
		sessionTitle = decision.Title
		// #1850 case 2: the rename stays (two agents on one checkout is a real
		// workflow) but it leaves a trace. stderr keeps stdout and the exit code
		// unchanged; --json and -q suppress it.
		if warning := decision.RenameWarning(); warning != "" && !*jsonOutput && !quietMode {
			fmt.Fprintln(os.Stderr, warning)
		}
	}

	// Create new instance (without starting tmux)
	var newInstance *session.Instance
	if sessionGroup != "" {
		newInstance = session.NewInstanceWithGroup(sessionTitle, path, sessionGroup)
	} else {
		newInstance = session.NewInstance(sessionTitle, path)
		// The group taken from the project directory follows the -g path rule.
		typedGroup = newInstance.GroupPath
		newInstance.GroupPath = derivedGroupPath(groupTree, typedGroup)
	}

	// Quick mode generated a machine-named adjective-noun handle; mark it so the
	// TUI shows Claude's live task description in place of the random name. This
	// mirrors the exact condition used above to generate sessionTitle.
	if isQuick && !userProvidedTitle {
		newInstance.SetAutoName(true)
	}

	// Socket-isolation CLI override (issue #687 phase 1, v1.7.50). The
	// `--tmux-socket` flag beats `[tmux].socket_name`. Whitespace-only
	// values fall back to the config default via the GetSocketName trim
	// logic already applied during NewInstance, so we only override when
	// the user typed something non-empty.
	if flagSocket := strings.TrimSpace(*tmuxSocket); flagSocket != "" {
		newInstance.TmuxSocketName = flagSocket
		if ts := newInstance.GetTmuxSession(); ts != nil {
			ts.SocketName = flagSocket
		}
	}

	// Set parent if specified (includes parent's project path for --add-dir access)
	if parentInstance != nil {
		newInstance.SetParentWithPath(parentInstance.ID, parentInstance.ProjectPath)
	}
	// Issue #3165: see launch; `add` from a sub-session reports to it too.
	if reportsTo := reportsToLauncher(launchedBy); reportsTo != nil {
		newInstance.SetReportsTo(reportsTo.ID)
	}

	// Suppress transition notifications if requested
	if *noTransitionNotify {
		newInstance.NoTransitionNotify = true
	}

	// #697/#1615: title-lock blocks Claude's session-name sync. An explicit
	// user title (-t/--title) locks too — otherwise Claude's folder-name sync
	// silently clobbers it (the #1615 class), matching the TUI dialog and
	// `launch` paths.
	if shouldLockTitle(userProvidedTitle, *titleLock, *noTitleSync) {
		newInstance.TitleLocked = true
	}

	// Per-session opt-out of harness identity injection (identity_injection.go).
	if *noIdentity {
		newInstance.IdentityInjectionDisabled = true
	}
	// #3206: per-session instruction files, read into the identity block at
	// every spawn.
	newInstance.InstructionsFiles = instructionsFiles

	// Set command if provided
	if sessionCommandInput != "" {
		newInstance.Tool = firstNonEmpty(sessionCommandTool, detectTool(sessionCommandInput))
		newInstance.Command = sessionCommandResolved
		newInstance.SubcommandPassthrough = sessionCommandIsPassthrough
		newInstance.TrackCommandExit = newInstance.Tool == "shell" && !sessionCommandIsPassthrough
	}

	// Apply --channel flags (claude only — channels is a Claude Code CLI flag).
	if len(channelFlags) > 0 {
		if !session.IsClaudeCompatible(newInstance.Tool) {
			fmt.Println("Error: --channel only supported for claude sessions (use -c claude); requires --channels on the claude binary")
			exitCLI(1)
		}
		newInstance.Channels = channelFlags
	}

	// Apply --plugin flags (catalog-only, claude-only, RFC docs/rfc/PLUGIN_ATTACH.md).
	if len(pluginFlags) > 0 {
		if !session.IsClaudeCompatible(newInstance.Tool) {
			fmt.Println("Error: --plugin only supported for claude sessions (use -c claude); plugins enable Claude Code plugin features per-session via enabledPlugins")
			exitCLI(1)
		}
		if err := validatePluginFlags(pluginFlags); err != nil {
			fmt.Println("Error:", err)
			exitCLI(1)
		}
		newInstance.Plugins = pluginFlags
		newInstance.PluginChannelLinkDisabled = *noChannelLink
		applyPluginChannelAutolink(newInstance)
	} else if *noChannelLink {
		// No-op flag without --plugin — quietly persist the preference
		// for future session set / dialog edits.
		newInstance.PluginChannelLinkDisabled = true
	}

	// Apply --extra-arg flags (claude only for now — these are passed to the
	// claude binary via buildClaudeExtraFlags; other tools have their own builders).
	if len(extraArgFlags) > 0 {
		if !session.IsClaudeCompatible(newInstance.Tool) {
			fmt.Println("Error: --extra-arg only supported for claude sessions (use -c claude); claude is the only tool whose builder appends user extra args")
			exitCLI(1)
		}
		newInstance.ExtraArgs = extraArgFlags
	}

	// Set wrapper if provided
	if sessionWrapperResolved != "" {
		newInstance.Wrapper = sessionWrapperResolved
	}

	// Validate the selected slot before account-dependent loadout or registration.
	var accountNote string
	newInstance.Account = selectedAccount
	// #2895: no --account or AGENTDECK_ACCOUNT → [claude].default_account.
	// Not for --ssh: the slot names a config_dir on this machine.
	if newInstance.Account == "" && *sshHost == "" {
		newInstance.Account, accountNote = defaultCLIAccountSlot(newInstance, parentInstance, instances)
	}
	if err := newInstance.ValidateAccount(); err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}

	// Apply per-session model override after command/tool resolution so the
	// tool-specific option field is populated correctly.
	selectedModelID := strings.TrimSpace(*modelID)
	if selectedModelID != "" {
		if err := applyCLIModelOverride(newInstance, selectedModelID); err != nil {
			fmt.Printf("Error: %v\n", err)
			exitCLI(1)
		}
	}
	if err := applyCLIEffortOverride(newInstance, *effort); err != nil {
		fmt.Printf("Error: %v\n", err)
		exitCLI(1)
	}

	// Set worktree fields if created
	if worktreePath != "" {
		newInstance.WorktreePath = worktreePath
		newInstance.WorktreeRepoRoot = worktreeRepoRoot
		newInstance.WorktreeBranch = wtBranch
		newInstance.WorktreeType = worktreeType
	}

	// Apply sandbox config if requested.
	if *sandbox {
		newInstance.Sandbox = session.NewSandboxConfig(*sandboxImage)
	}

	// Apply SSH remote config if requested.
	if *sshHost != "" {
		if *sandbox {
			fmt.Println("Error: --ssh and --sandbox cannot be used together")
			exitCLI(1)
		}
		newInstance.SSHHost = *sshHost
		newInstance.SSHRemotePath = *sshRemotePath
	}

	// Handle --resume-session: set Claude session ID and resume mode
	if *resumeSession != "" {
		newInstance.ClaudeSessionID = *resumeSession
		// #1815: operator-named conversation — explicit ownership.
		session.MarkClaudeSessionIDVerified(newInstance)
		newInstance.ClaudeDetectedAt = time.Now()

		opts := newInstance.GetClaudeOptions()
		if opts == nil {
			userConfig, _ := session.LoadUserConfig()
			opts = session.NewClaudeOptions(userConfig)
		}
		opts.SessionMode = "resume"
		opts.ResumeSessionID = *resumeSession
		if err := newInstance.SetClaudeOptions(opts); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: failed to set resume options: %v\n", err)
		}
	}

	if err := applyCLIYoloOverride(newInstance, *yoloMode || *geminiYoloMode, cliFlagWasSet(fs, "yolo", "gemini-yolo")); err != nil {
		fmt.Printf("Error: %v\n", err)
		exitCLI(1)
	}
	if err := applyCLIKimiPermissionFlags(newInstance, *yoloMode || *geminiYoloMode, *autoMode, cliFlagWasSet(fs, "yolo", "gemini-yolo"), cliFlagWasSet(fs, "auto")); err != nil {
		fmt.Printf("Error: %v\n", err)
		exitCLI(1)
	}
	if err := applyCLIClaudeOptionFlags(newInstance, claudeFlags); err != nil {
		fmt.Printf("Error: %v\n", err)
		exitCLI(1)
	}

	if err := applyCreationExtras(newInstance, *startupQuery, validatedAdditionalPaths, wtBranch, createNewBranch, *worktreeLocation); err != nil {
		NewCLIOutput(*jsonOutput, false).Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}

	// Materialize the declarative per-group/per-conductor skill+mcp loadout
	// at create time (ProjectPath, group, and tool are final here), so the
	// floor exists even before first start. Start/Restart re-assert.
	for _, w := range session.ApplyConfiguredLoadout(newInstance) {
		fmt.Fprintf(os.Stderr, "Warning: loadout: %s\n", w)
	}

	// Add to instances
	instances = append(instances, newInstance)

	// Rebuild group tree and save
	groupTree = session.NewGroupTreeWithGroups(instances, groups)
	if cfg, err := session.LoadUserConfig(); err == nil && cfg != nil {
		session.ReconcileDeclarativeGroups(groupTree, cfg)
	}
	mainCfg, _ := session.LoadUserConfig()
	groupTree.DefaultMaxConcurrent = mainCfg.GroupDefaults.MaxConcurrent
	// Ensure the session's group exists
	groupTree.EnsureGroupForNewSession(newInstance, typedGroup)

	if err := storage.SaveWithGroups(instances, groupTree); err != nil {
		fmt.Printf("Error: failed to save session: %v\n", err)
		exitCLI(1)
	}
	// The (title, location) pair is now taken in the state db; everything below
	// is per-session setup that no other registration can race with.
	releaseRegistration()

	if *installCodexHooks {
		if err := installMissingCodexHooks(newInstance); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: Codex hooks: %v\n", err)
		}
	}

	autoHints := map[string]string{}
	if parentInstance != nil {
		autoHints[hintKeyParent] = parentInstance.ID
	}
	if launchedBy != nil {
		autoHints[hintKeyLaunchedBy] = launchedBy.ID
	}
	sessionHints, sessionTags := applyCreationHints(storage, newInstance, creationHints, autoHints)
	// An operator-named conversation (--resume-session) is an explicit
	// ownership declaration, so it is an authoritative harness link from
	// creation: the recall index binds the transcript to this session
	// without waiting for a hook (docs/recall.md, "Harness links").
	if *resumeSession != "" {
		if db := storage.GetDB(); db != nil {
			if err := db.UpsertSessionLink(newInstance.ID, "claude", *resumeSession, "", true); err != nil {
				fmt.Fprintf(os.Stderr, "Warning: session link: %v\n", err)
			}
		}
	}

	// Attach MCPs if specified
	if len(mcpFlags) > 0 {
		// Validate MCPs exist in config.toml
		availableMCPs := session.GetAvailableMCPs()
		for _, mcpName := range mcpFlags {
			if _, exists := availableMCPs[mcpName]; !exists {
				fmt.Printf("Error: MCP '%s' not found in config.toml\n", mcpName)
				fmt.Println("\nAvailable MCPs:")
				for name := range availableMCPs {
					fmt.Printf("  • %s\n", name)
				}
				exitCLI(1)
			}
		}

		// Write MCPs to the selected tool's MCP store.
		if err := newInstance.WriteLocalMCPConfig(mcpFlags); err != nil {
			fmt.Printf("Error: failed to write MCPs: %v\n", err)
			exitCLI(1)
		}
	}

	// quietMode / out are established before the registration decision above,
	// which is the first place `add` can refuse.

	// --attach: create → start → attach, so `add --attach` "instantly opens"
	// the new session in one step. Refused loudly (never silently) under
	// --json or without an interactive terminal; the session is left created
	// and started in those cases. Remote (ssh) sessions use a different attach
	// path and are out of scope here.
	if *attach {
		if *jsonOutput {
			out.Error("--attach cannot be combined with --json; session was created", ErrCodeInvalidOperation)
			exitCLI(3)
		}
		if *sshHost != "" {
			out.Error("--attach is not supported with --ssh (remote sessions); session was created", ErrCodeInvalidOperation)
			exitCLI(3)
		}
		if err := newInstance.Start(); err != nil {
			out.Error(fmt.Sprintf("failed to start session: %v", err), ErrCodeInvalidOperation)
			exitCLI(1)
		}
		newInstance.RecordTelemetryCreate(telemetry.ViaCLIAdd)
		newInstance.PostStartSync(3 * time.Second)
		if err := storage.SaveWithGroups(instances, groupTree); err != nil {
			fmt.Fprintf(os.Stderr, "Error: failed to save session state: %v\n", err)
			exitCLI(1)
		}
		if err := attachInstanceInteractive(newInstance); err != nil {
			if errors.Is(err, errAttachNoTTY) {
				fmt.Fprintf(os.Stderr, "Error: %v; session was created and started\n", err)
				exitCLI(3)
			}
			fmt.Fprintf(os.Stderr, "Error: failed to attach: %v\n", err)
			exitCLI(1)
		}
		return
	}

	// add without --attach only registers the session, and the later
	// `session start` has no create hook, so record the create here: a
	// session is counted when it is created, once, on every add path.
	newInstance.RecordTelemetryCreate(telemetry.ViaCLIAdd)

	// Build human-readable output
	var humanLines []string
	humanLines = append(humanLines, fmt.Sprintf("Added session: %s", sessionTitle))
	humanLines = append(humanLines, fmt.Sprintf("  Profile: %s", storage.Profile()))
	humanLines = append(humanLines, fmt.Sprintf("  Path:    %s", path))
	humanLines = append(humanLines, fmt.Sprintf("  Group:   %s", newInstance.GroupPath))
	humanLines = append(humanLines, fmt.Sprintf("  ID:      %s", newInstance.ID))
	if sessionCommandInput != "" {
		humanLines = append(humanLines, fmt.Sprintf("  Cmd:     %s", sessionCommandInput))
		if newInstance.Wrapper != "" {
			humanLines = append(humanLines, fmt.Sprintf("  Wrapper: %s", newInstance.Wrapper))
		}
		if sessionCommandNote != "" {
			humanLines = append(humanLines, fmt.Sprintf("  Note:    %s", sessionCommandNote))
		}
	}
	if len(mcpFlags) > 0 {
		humanLines = append(humanLines, fmt.Sprintf("  MCPs:    %s", strings.Join(mcpFlags, ", ")))
	}
	if parentInstance != nil {
		humanLines = append(humanLines, fmt.Sprintf("  Parent:  %s (%s)", parentInstance.Title, parentInstance.ID[:8]))
	}
	if worktreePath != "" {
		humanLines = append(humanLines, fmt.Sprintf("  Worktree: %s (branch: %s)", worktreePath, wtBranch))
		humanLines = append(humanLines, fmt.Sprintf("  Repo:    %s", worktreeRepoRoot))
	}
	if *sshHost != "" {
		humanLines = append(humanLines, fmt.Sprintf("  SSH:     %s", *sshHost))
		if *sshRemotePath != "" {
			humanLines = append(humanLines, fmt.Sprintf("  Remote:  %s", *sshRemotePath))
		}
	}
	if *resumeSession != "" {
		humanLines = append(humanLines, fmt.Sprintf("  Resume:  %s", *resumeSession))
	}
	modelInfo := newInstance.LaunchModelInfo()
	if modelInfo.ModelID != "" {
		humanLines = append(humanLines, fmt.Sprintf("  Model:   %s", modelInfo.Display()))
		humanLines = append(humanLines, fmt.Sprintf("  ModelID: %s", modelInfo.ModelID))
	}
	humanLines = append(humanLines, "")
	humanLines = append(humanLines, "Next steps:")
	humanLines = append(humanLines, fmt.Sprintf("  agent-deck session start %s   # Start the session", sessionTitle))
	humanLines = append(humanLines, "  agent-deck                         # Open TUI and press Enter to attach")

	// Build JSON data
	jsonData := map[string]interface{}{
		"success": true,
		"id":      newInstance.ID,
		"title":   newInstance.Title,
		"path":    path,
		"tool":    newInstance.Tool,
		"group":   newInstance.GroupPath,
		"profile": storage.Profile(),
		// #2202: `add` only registers the session — it never spawns tmux.
		// Say so explicitly rather than leaving a caller to infer it from
		// the absence of any start-related field.
		"started": false,
	}
	if accountNote != "" {
		jsonData["account_note"] = accountNote
		jsonData["account"] = newInstance.Account
		if !*jsonOutput && !quietMode {
			printAccountChoice(newInstance.Account, accountNote)
		}
	}
	if sessionCommandInput != "" {
		jsonData["command"] = sessionCommandInput
		jsonData["resolved_command"] = newInstance.Command
		if newInstance.Wrapper != "" {
			jsonData["wrapper"] = newInstance.Wrapper
		}
		if sessionCommandNote != "" {
			jsonData["command_note"] = sessionCommandNote
		}
	}
	if len(mcpFlags) > 0 {
		jsonData["mcps"] = mcpFlags
	}
	if parentInstance != nil {
		jsonData["parent_id"] = parentInstance.ID
		jsonData["parent_title"] = parentInstance.Title
	}
	if newInstance.ReportsTo != "" {
		jsonData["reports_to"] = newInstance.ReportsTo
	}
	if len(sessionHints) > 0 {
		jsonData["hints"] = sessionHints
	}
	if len(sessionTags) > 0 {
		jsonData["tags"] = sessionTags
	}
	if worktreePath != "" {
		jsonData["worktree_path"] = worktreePath
		jsonData["worktree_branch"] = wtBranch
		jsonData["worktree_repo_root"] = worktreeRepoRoot
	}
	if *resumeSession != "" {
		jsonData["resume_session"] = *resumeSession
	}
	addModelInfoJSON(jsonData, modelInfo)
	addEffortJSON(jsonData, newInstance)
	addClaudeOptionsJSON(jsonData, newInstance)
	if *sandbox {
		jsonData["sandbox"] = true
		humanLines = append(humanLines[:len(humanLines)-3],
			"  Sandbox: enabled",
		)
		humanLines = append(humanLines, "", "Next steps:",
			fmt.Sprintf("  agent-deck session start %s   # Start the session", sessionTitle),
			"  agent-deck                         # Open TUI and press Enter to attach",
		)
	}

	out.Success(humanLines[0], jsonData)
	if !*jsonOutput && !quietMode {
		for _, line := range humanLines[1:] {
			fmt.Println(line)
		}
	}
}

func resolveConfiguredDefaultPath(defaultPath string) string {
	defaultPath = strings.TrimSpace(defaultPath)
	if defaultPath == "" {
		return ""
	}

	resolved, err := resolveAddPath(defaultPath)
	if err != nil {
		return ""
	}

	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return ""
	}
	return resolved
}

// handleList lists all sessions
func handleList(profile string, args []string) {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	allProfiles := fs.Bool("all", false, "List sessions from all profiles")
	includeSuperseded := fs.Bool("include-superseded", false, "Include archived source rows retained for cross-harness recovery")
	noArchived := fs.Bool("no-archived", false, noArchivedFlagUsage)
	// Undocumented: SSHRunner passes this on its own remote invocation
	// (#2331) so a slow `list --json` names its own status-pass duration
	// instead of leaving the caller with one opaque round-trip number.
	statsFlag := fs.Bool(strings.TrimLeft(session.ListStatsFlag, "-"), false, "")
	// `list --json --sync` (remote pollers): see list_sync_cmd.go.
	syncFlags := registerListSyncFlags(fs)
	// `list --cached --json` (#3220): versioned status feed, no tmux.
	cachedFlag := fs.Bool("cached", false, listCachedFlagUsage)

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck list [options]")
		fmt.Println()
		fmt.Println("List all sessions.")
		fmt.Println("JSON includes transcript_path and native IDs when known; paths belong to the session host.")
		fmt.Println("ACCOUNT shows the quoted stored account slot, not a resolved account or login identity.")
		fmt.Println(`JSON always includes the raw "account" string, including "" when no slot is stored.`)
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
		fmt.Println()
		fmt.Println("Examples:")
		fmt.Println("  agent-deck list                    # List from default profile")
		fmt.Println("  agent-deck -p work list            # List from 'work' profile")
		fmt.Println("  agent-deck list --all              # List from all profiles")
		fmt.Println("  agent-deck list --json --no-archived  # Live listing without archived sessions")
		fmt.Println("  agent-deck list --cached --json    # Stored status + last substate, no tmux (status feed v1)")
	}

	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}
	if ok, err := listCachedOptions(fs, *cachedFlag, *jsonOutput, *allProfiles, *syncFlags.sync, *statsFlag); err != nil {
		fmt.Printf("Error: %v\n", err)
		exitCLI(1)
	} else if ok {
		handleListCached(profile, *includeSuperseded, *noArchived)
		return
	}
	if opts, ok, err := syncFlags.options(fs, *jsonOutput, *allProfiles, *noArchived, *statsFlag); err != nil {
		fmt.Printf("Error: %v\n", err)
		exitCLI(1)
	} else if ok {
		release, _ := beginStatusPoll(profile, false, true)
		defer release()
		handleListSync(profile, *includeSuperseded, opts)
		return
	}
	if !*allProfiles || *jsonOutput {
		release, live := beginStatusPoll(profile, *allProfiles, false)
		defer release()
		if !live {
			printStoredList(profile, *allProfiles, *includeSuperseded, *noArchived, *jsonOutput, false)
			return
		}
	}

	if *allProfiles {
		handleListAllProfiles(*jsonOutput, *includeSuperseded, *noArchived)
		return
	}
	ensureTmuxInPathOrExit()

	storage, err := session.NewStorageWithProfile(profile)
	if err != nil {
		fmt.Printf("Error: failed to initialize storage: %v\n", err)
		exitCLI(1)
	}

	instances, _, err := storage.LoadWithGroups()
	if err != nil {
		fmt.Printf("Error: failed to load sessions: %v\n", err)
		exitCLI(1)
	}

	// Keep hidden parents only for supervision, never for displayed parent paths.
	profileRows := instances
	if !*includeSuperseded {
		instances = defaultListInstances(instances)
	}
	// all keeps the archived rows for parent-path recovery; only the listed
	// rows get a status pass (#3089).
	all := instances
	if *noArchived {
		instances = session.FilterInstancesByArchive(instances, false)
	}

	if len(instances) == 0 {
		if *jsonOutput {
			// Still a list: --json consumers decode stdout as an array, and the
			// human sentinel below is not JSON.
			fmt.Println("[]")
			return
		}
		fmt.Printf("No sessions found in profile '%s'.\n", storage.Profile())
		return
	}

	if *jsonOutput {
		// Warm tmux pane-title cache + load hook statuses so the CLI
		// reports the same Status the TUI and /api/menu do (issue #610).
		statusStarted := time.Now()
		tmuxBefore := tmux.SubprocessStarts()
		skipsBefore := tmux.CaptureBatchSkips()
		session.PrefetchListInventory(instances)
		refresh, cached := session.CLIStatusCandidates(instances)
		session.RefreshInstancesForCLIStatus(refresh)
		output, err := buildListJSONRowsWithVoice(storage.Profile(), instances, all, profileRows, cached, core.ReadStatusStamps(storage), core.CurrentVoiceState())
		statusElapsed := time.Since(statusStarted)
		tmuxCalls := tmux.SubprocessStarts() - tmuxBefore
		// #2331: this status pass is the one thing both the poll (`list
		// --json`) and the remote-agent's push probe run, but unlike its
		// TUI/web siblings (backgroundStatusUpdate, refreshStatuses) it never
		// recorded itself, so a slow remote gave the controller one opaque
		// wall-clock number with no stage to blame. Record it locally like
		// the other two surfaces, plus emit a stderr stats line an SSH caller
		// can read, since a remote's own health.jsonl is never fetched back.
		health.RecordStatusPass(statusElapsed, len(instances), tmuxCalls)
		if *statsFlag {
			emitListStats(session.ListStats{
				StatusPassMS:    statusElapsed.Milliseconds(),
				TmuxCalls:       tmuxCalls,
				Sessions:        len(instances),
				CapturesSkipped: tmux.CaptureBatchSkips() - skipsBefore,
			})
		}
		if err != nil {
			fmt.Printf("Error: failed to format JSON output: %v\n", err)
			exitCLI(1)
		}
		fmt.Print(string(output))
		return
	}

	// Table output. STATUS is the live status list --json reports.
	refreshLiveStatus(instances)
	autostartEnabled := autostartEnabledIDsForProfile(storage.Profile())
	showAutostart := false
	for _, inst := range instances {
		if strings.TrimSpace(inst.SSHHost) == "" && autostartEnabled[inst.ID] {
			showAutostart = true
			break
		}
	}
	fmt.Printf("Profile: %s\n\n", storage.Profile())
	if showAutostart {
		fmt.Printf("%-*s %-*s %-*s %-*s %-*s %-*s %s\n", tableColTitle, "TITLE", tableColStatus, "STATUS", tableColGroup, "GROUP", tableColPath, "PATH", tableColIDDisplay, "ID", tableColAccount, "ACCOUNT", "AUTOSTART")
		fmt.Println(strings.Repeat("-", tableColTitle+tableColStatus+tableColGroup+tableColPath+tableColIDDisplay+tableColAccount+16))
	} else {
		fmt.Printf("%-*s %-*s %-*s %-*s %-*s %s\n", tableColTitle, "TITLE", tableColStatus, "STATUS", tableColGroup, "GROUP", tableColPath, "PATH", tableColIDDisplay, "ID", "ACCOUNT")
		fmt.Println(strings.Repeat("-", tableColTitle+tableColStatus+tableColGroup+tableColPath+tableColIDDisplay+6))
	}
	for _, inst := range instances {
		title := truncate(inst.Title, tableColTitle)
		group := truncate(inst.GroupPath, tableColGroup)
		path := truncate(inst.ProjectPath, tableColPath)
		// Safe ID display with bounds check to prevent panic
		idDisplay := inst.ID
		if len(idDisplay) > tableColIDDisplay {
			idDisplay = idDisplay[:tableColIDDisplay]
		}
		if showAutostart {
			autoCol := "off"
			if strings.TrimSpace(inst.SSHHost) == "" && autostartEnabled[inst.ID] {
				autoCol = "on"
			}
			fmt.Printf("%-*s %-*s %-*s %-*s %-*s %-*s %s\n", tableColTitle, title, tableColStatus, listTableStatus(inst.Status, inst.IsArchived()), tableColGroup, group, tableColPath, path, tableColIDDisplay, idDisplay, tableColAccount, strconv.Quote(inst.Account), autoCol)
		} else {
			fmt.Printf("%-*s %-*s %-*s %-*s %-*s %s\n", tableColTitle, title, tableColStatus, listTableStatus(inst.Status, inst.IsArchived()), tableColGroup, group, tableColPath, path, tableColIDDisplay, idDisplay, strconv.Quote(inst.Account))
		}
	}
	fmt.Printf("\nTotal: %d sessions\n", len(instances))

	// Show update notice if available
	printUpdateNotice()
}

// defaultListInstances hides only archived cross-harness sources. Clearing the
// normal archive flag (via `session unarchive`) intentionally restores a source
// row to the default list without replaying or deleting its retained lineage.
func defaultListInstances(instances []*session.Instance) []*session.Instance {
	return session.VisibleInstances(instances)
}

// noArchivedFlagUsage is the `list --no-archived` help text, shared by both
// list implementations.
const noArchivedFlagUsage = "Skip archived sessions (no status work or output for them); for pollers that only need live sessions"

func emitListStats(stats session.ListStats) {
	encoded, err := json.Marshal(stats)
	if err != nil {
		return
	}
	fmt.Fprintln(os.Stderr, session.ListStatsPrefix+string(encoded))
}

// formatLastAccessedAt is the attach time as list --json emits it: RFC 3339
// with nanoseconds, or "" when the session has never been attached (which the
// remote side reads as "unknown", never as the zero instant).
func formatLastAccessedAt(inst *session.Instance) string {
	if t := inst.GetLastAccessedAtThreadSafe(); !t.IsZero() {
		return t.Format(time.RFC3339Nano)
	}
	return ""
}

// buildListJSONStamped is buildListJSONRows over the whole profile, with the
// profile's status-change stamps, so a listing pushed by the remote agent carries waiting_since
// like a fetched one.
func buildListJSONStamped(profileName string, instances []*session.Instance, cached map[*session.Instance]bool, stamps map[string]statedb.StatusStamp) ([]byte, error) {
	return buildListJSONRows(profileName, instances, instances, cached, stamps)
}

// buildListJSONRows builds the `list --json` output, also for a subset of the
// profile's rows (`list --no-archived`): instances are the rows listed, all the full set
// their parent paths are recovered from.
func buildListJSONRows(profileName string, instances, all []*session.Instance, cached map[*session.Instance]bool, stamps map[string]statedb.StatusStamp) ([]byte, error) {
	return buildListJSONRowsWithVoice(profileName, instances, all, all, cached, stamps, core.CurrentVoiceState())
}

func buildListJSONRowsWithVoice(profileName string, instances, all, profileRows []*session.Instance, cached map[*session.Instance]bool, stamps map[string]statedb.StatusStamp, voiceState *voicestate.State) ([]byte, error) {
	type sessionJSON struct {
		ID                string `json:"id"`
		ParentSessionID   string `json:"parent_session_id,omitempty"`
		ReportsTo         string `json:"reports_to,omitempty"`
		ForkedFrom        string `json:"forked_from,omitempty"` // #3639: the session this one was forked from
		ParentProjectPath string `json:"parent_project_path,omitempty"`
		Title             string `json:"title"`
		Path              string `json:"path"`
		Group             string `json:"group"`
		Tool              string `json:"tool"`
		Account           string `json:"account"`
		Command           string `json:"command,omitempty"`
		ModelID           string `json:"model_id,omitempty"`
		Model             string `json:"model,omitempty"`
		ModelVersion      string `json:"model_version,omitempty"`
		Status            string `json:"status"`
		StatusSource      string `json:"status_source,omitempty"`
		Substate          string `json:"substate,omitempty"` // Honest Status v2: additive refinement
		ExitCode          *int   `json:"exit_code,omitempty"`
		SubstateDetail    string `json:"substate_detail,omitempty"` // free text for the substate (codex usage-limit retry time; usage-limit window, model-limit model, account-blocked reason)
		TmuxSession       string `json:"tmux_session,omitempty"`
		// TmuxSocketName and TmuxBinary: see addTmuxRouteJSON.
		TmuxSocketName    string    `json:"tmux_socket_name,omitempty"`
		TmuxBinary        string    `json:"tmux_binary,omitempty"`
		Profile           string    `json:"profile"`
		CreatedAt         time.Time `json:"created_at"`
		SSHHost           string    `json:"ssh_host,omitempty"`
		SSHRemotePath     string    `json:"ssh_remote_path,omitempty"`
		Channels          []string  `json:"channels,omitempty"`
		ExtraArgs         []string  `json:"extra_args,omitempty"`
		Color             string    `json:"color,omitempty"` // issue #391
		Favorite          bool      `json:"favorite,omitempty"`
		Autostart         bool      `json:"autostart,omitempty"`
		Archived          bool      `json:"archived"`
		ArchivedAt        time.Time `json:"archived_at,omitempty"`
		SupersededBy      string    `json:"superseded_by,omitempty"`
		Supersedes        string    `json:"supersedes,omitempty"`
		CodexSessionID    string    `json:"codex_session_id,omitempty"`
		ClaudeSessionID   string    `json:"claude_session_id,omitempty"`
		TranscriptPath    string    `json:"transcript_path,omitempty"`
		ResolvedCodexHome string    `json:"resolved_codex_home,omitempty"`
		// LastActivityAt lets a remote caller (session.RemoteSessionInfo)
		// apply the local recency filter (session.TimeFilterMode) to this
		// session, the same way it applies to a local one.
		LastActivityAt string `json:"last_activity_at,omitempty"`
		// LastAccessedAt is when the user last attached to this session, so a
		// remote caller can order rows the way the remote's own TUI does in
		// "actionable" mode (Instance.LastAccessedAt). Activity and attach
		// time are different facts: attaching to look at a quiet session does
		// not move the activity clock. Absent when never attached, or on a
		// remote build older than this field.
		LastAccessedAt string `json:"last_accessed_at,omitempty"`
		// WaitingSince is when a waiting session's status changed to
		// waiting, from state.db's status_changes stamp (statedb
		// ReadStatusChanges); its last activity when it has waited since
		// before that table existed (core.ListedWaitingSince, the same
		// value core.SessionRow carries). Absent when the session is not
		// waiting or the start is unknown (needs-me, docs/voice.md).
		WaitingSince string `json:"waiting_since,omitempty"`
		// Viewers are the people attached to the tmux session (the remote
		// deck's "who else is viewing" indicator reads it from here). A
		// pointer so "nobody" ([]) and "unknown" (absent: tmux could not be
		// asked, or a build predating the field) stay distinct.
		Viewers *[]tmux.Viewer `json:"viewers,omitempty"`

		// BackgroundWork is the in-flight background work behind substate
		// background-work (issue #2473): kind, task, step/steps, elapsed,
		// source. Omitted when nothing is in flight.
		BackgroundWork *tmux.BackgroundWork `json:"background_work,omitempty"`

		// IntendedSwitch: see core.SessionRow (omitted when none or expired).
		IntendedSwitch *session.IntendedSwitchJSON `json:"intended_switch,omitempty"`

		// ConductorName: see core.SessionRow (absent for non-conductors).
		ConductorName string `json:"conductor_name,omitempty"`

		// SupervisedBy is the conductor whose heartbeat counts this session
		// (session.ConductorSupervision); the conductor bridge matches on
		// it. Absent for conductors and when no conductor supervises it.
		SupervisedBy string `json:"supervised_by,omitempty"`

		// VoiceTarget: see core.SessionRow (true on the single row holding the voice mic; absent otherwise).
		VoiceTarget bool `json:"voice_target,omitempty"`
	}
	sessions := make([]sessionJSON, len(instances))
	transcripts := session.ListedTranscriptPaths(instances)
	viewers := session.ViewersByTmuxSession(context.Background(), instances)
	voiceTarget := core.VoiceTargetInstance(voiceState, profileName, instances)
	supervision := session.NewConductorSupervision(profileRows)
	autostartEnabled := autostartEnabledIDsForProfile(profileName)
	var pass session.StatusUpdatePass
	for i, inst := range instances {
		// Listings need live status, not native-session discovery. Persisted
		// rows have no status freshness stamp, so still validate liveness.
		if !cached[inst] {
			_ = pass.UpdateStatusOnly(inst)
		}
		// The substate read is this pass's one pane capture and can settle
		// the status it reads (hook lag, session/hook_lag.go): take it
		// before the status so both describe the same frame.
		substate := ""
		if !cached[inst] {
			substate = string(inst.Substate())
		} else {
			substate = string(inst.HistoricalSubstate())
		}
		parentProjectPath := listParentProjectPath(inst, all)
		sj := sessionJSON{
			ID:                inst.ID,
			ParentSessionID:   inst.ParentSessionID,
			ReportsTo:         inst.ReportsTo,
			ForkedFrom:        inst.ForkedFrom,
			ParentProjectPath: parentProjectPath,
			Title:             inst.Title,
			Path:              inst.ProjectPath,
			Group:             inst.GroupPath,
			Tool:              inst.Tool,
			Account:           inst.Account,
			Command:           inst.Command,
			Status:            StatusString(inst.Status),
			StatusSource:      "live",
			Substate:          substate,
			ExitCode:          inst.ExitCode(),
			SubstateDetail:    inst.SubstateDetail(),
			BackgroundWork:    inst.BackgroundWorkJSON(),
			Profile:           profileName,
			CreatedAt:         inst.CreatedAt,
			SSHHost:           inst.SSHHost,
			SSHRemotePath:     inst.SSHRemotePath,
			Channels:          inst.Channels,
			ExtraArgs:         inst.ExtraArgs,
			Color:             inst.Color,
			Favorite:          inst.Favorite,
			Autostart:         strings.TrimSpace(inst.SSHHost) == "" && autostartEnabled[inst.ID],
			Archived:          inst.IsArchived(),
			ArchivedAt:        inst.ArchivedAtThreadSafe(),
			SupersededBy:      inst.SupersededByThreadSafe(),
			Supersedes:        inst.Supersedes,
			CodexSessionID:    inst.CodexSessionID,
			ClaudeSessionID:   inst.ClaudeSessionID,
			TranscriptPath:    transcripts[inst],
			ResolvedCodexHome: inst.ResolvedCodexHome(),
			LastActivityAt:    inst.DisplayLastActivityTime().Format(time.RFC3339Nano),
			LastAccessedAt:    formatLastAccessedAt(inst),
			IntendedSwitch:    inst.ActiveIntendedSwitchJSON(time.Now()),
			ConductorName:     inst.ListedConductorName(),
			SupervisedBy:      supervision.ListedSupervisor(inst),
			VoiceTarget:       voiceTarget != nil && inst == voiceTarget,
		}
		sj.WaitingSince = core.ListedWaitingSince(sj.Status, inst.ID, stamps, inst.DisplayLastActivityTime())
		if cached[inst] {
			sj.StatusSource = "cached"
		} else if tmuxSess := inst.GetTmuxSession(); tmuxSess != nil && tmuxSess.CaptureSkipped() {
			// #3089: the batched capture timed out before this pane.
			sj.StatusSource = "stale"
		}
		sj.TmuxSocketName, sj.TmuxBinary = tmuxRouteFields(inst)
		if tmuxSess := inst.GetTmuxSession(); tmuxSess != nil {
			sj.TmuxSession = tmuxSess.Name
			if v, known := viewers[tmuxSess.Name]; known {
				sj.Viewers = &v
			}
		}
		if modelInfo := inst.LaunchModelInfo(); modelInfo.ModelID != "" {
			sj.ModelID = modelInfo.ModelID
			sj.Model = modelInfo.ModelID
			sj.ModelVersion = modelInfo.Version
		}
		sessions[i] = sj
	}
	output, err := json.MarshalIndent(sessions, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(output, '\n'), nil
}

// listProfileJSONRows is one profile's `list --json` rows (status pass
// included), split into the array elements so `list --all --json` can join
// the profiles into one array.
func listProfileJSONRows(storage *session.Storage, profileName string, instances, all, profileRows []*session.Instance, voiceState *voicestate.State) ([]json.RawMessage, error) {
	started := time.Now()
	tmuxBefore := tmux.SubprocessStarts()
	session.PrefetchListInventory(instances)
	refresh, cached := session.CLIStatusCandidates(instances)
	session.RefreshInstancesForCLIStatus(refresh)
	output, err := buildListJSONRowsWithVoice(profileName, instances, all, profileRows, cached, core.ReadStatusStamps(storage), voiceState)
	// Recorded like the single-profile pass and the registry's (#2331).
	health.RecordStatusPass(time.Since(started), len(instances), tmux.SubprocessStarts()-tmuxBefore)
	if err != nil {
		return nil, err
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(output, &rows); err != nil {
		return nil, fmt.Errorf("splitting the rows of profile %q: %w", profileName, err)
	}
	return rows, nil
}

// handleListAllProfiles lists sessions from all profiles
func handleListAllProfiles(jsonOutput, includeSuperseded, noArchived bool) {
	profiles, err := session.ListProfiles()
	if err != nil {
		fmt.Printf("Error: failed to list profiles: %v\n", err)
		exitCLI(1)
	}

	if len(profiles) == 0 {
		fmt.Println("No profiles found.")
		return
	}

	if jsonOutput {
		// Every profile's rows come from buildListJSONRows, the builder of
		// `-p <profile> list --json`, so the two shapes and statuses cannot
		// drift. Non-nil so an empty result marshals as [] rather than null.
		allSessions := []json.RawMessage{}
		voiceState := core.CurrentVoiceState()

		type loadedProfile struct {
			storage     *session.Storage
			name        string
			instances   []*session.Instance
			all         []*session.Instance
			profileRows []*session.Instance
		}
		var loaded []loadedProfile
		voiceMatches := 0
		for _, profileName := range profiles {
			storage, err := session.NewStorageWithProfile(profileName)
			if err != nil {
				continue
			}
			instances, _, err := storage.LoadWithGroups()
			if err != nil {
				continue
			}
			profileRows := instances
			if !includeSuperseded {
				instances = defaultListInstances(instances)
			}
			all := instances
			if noArchived {
				instances = session.FilterInstancesByArchive(instances, false)
			}
			if len(instances) == 0 {
				continue
			}
			if voiceState != nil {
				for _, inst := range instances {
					if inst != nil && voiceState.MatchesTarget(inst.ID, profileName, inst.SSHHost, session.DefaultProfile) {
						voiceMatches++
					}
				}
			}
			loaded = append(loaded, loadedProfile{storage: storage, name: profileName, instances: instances, all: all, profileRows: profileRows})
		}
		if voiceMatches != 1 {
			voiceState = nil
		}
		for _, lp := range loaded {
			rows, err := listProfileJSONRows(lp.storage, lp.name, lp.instances, lp.all, lp.profileRows, voiceState)
			if err != nil {
				fmt.Printf("Error: failed to format JSON output: %v\n", err)
				exitCLI(1)
			}
			allSessions = append(allSessions, rows...)
		}

		output, err := json.MarshalIndent(allSessions, "", "  ")
		if err != nil {
			fmt.Printf("Error: failed to format JSON output: %v\n", err)
			exitCLI(1)
		}
		fmt.Println(string(output))
		return
	}

	// Table output grouped by profile
	totalSessions := 0
	for _, profileName := range profiles {
		storage, err := session.NewStorageWithProfile(profileName)
		if err != nil {
			continue
		}
		instances, _, err := storage.LoadWithGroups()
		if err != nil {
			continue
		}
		if !includeSuperseded {
			instances = defaultListInstances(instances)
		}
		if noArchived {
			instances = session.FilterInstancesByArchive(instances, false)
		}

		if len(instances) == 0 {
			continue
		}

		fmt.Printf("\n═══ Profile: %s ═══\n\n", profileName)
		autostartEnabled := autostartEnabledIDsForProfile(profileName)
		showAutostart := false
		for _, inst := range instances {
			if strings.TrimSpace(inst.SSHHost) == "" && autostartEnabled[inst.ID] {
				showAutostart = true
				break
			}
		}
		if showAutostart {
			fmt.Printf("%-*s %-*s %-*s %-*s %-*s %s\n", tableColTitle, "TITLE", tableColGroup, "GROUP", tableColPath, "PATH", tableColIDDisplay, "ID", tableColAccount, "ACCOUNT", "AUTOSTART")
			fmt.Println(strings.Repeat("-", tableColTitle+tableColGroup+tableColPath+tableColIDDisplay+tableColAccount+15))
		} else {
			fmt.Printf("%-*s %-*s %-*s %-*s %s\n", tableColTitle, "TITLE", tableColGroup, "GROUP", tableColPath, "PATH", tableColIDDisplay, "ID", "ACCOUNT")
			fmt.Println(strings.Repeat("-", tableColTitle+tableColGroup+tableColPath+tableColIDDisplay+5))
		}

		for _, inst := range instances {
			title := truncate(inst.Title, tableColTitle)
			group := truncate(inst.GroupPath, tableColGroup)
			path := truncate(inst.ProjectPath, tableColPath)
			idDisplay := inst.ID
			if len(idDisplay) > tableColIDDisplay {
				idDisplay = idDisplay[:tableColIDDisplay]
			}
			if showAutostart {
				autoCol := "off"
				if strings.TrimSpace(inst.SSHHost) == "" && autostartEnabled[inst.ID] {
					autoCol = "on"
				}
				fmt.Printf("%-*s %-*s %-*s %-*s %-*s %s\n", tableColTitle, title, tableColGroup, group, tableColPath, path, tableColIDDisplay, idDisplay, tableColAccount, strconv.Quote(inst.Account), autoCol)
			} else {
				fmt.Printf("%-*s %-*s %-*s %-*s %s\n", tableColTitle, title, tableColGroup, group, tableColPath, path, tableColIDDisplay, idDisplay, strconv.Quote(inst.Account))
			}
		}
		fmt.Printf("(%d sessions)\n", len(instances))
		totalSessions += len(instances)
	}

	fmt.Printf("\n═══════════════════════════════════════\n")
	fmt.Printf("Total: %d sessions across %d profiles\n", totalSessions, len(profiles))
}

// listParentProjectPath reports the parent path represented by the stored
// parent id. Older SQLite rows did not persist the denormalized path field, so
// recover it from the parent row instead of falsely reporting no relationship.
func listParentProjectPath(inst *session.Instance, instances []*session.Instance) string {
	if inst == nil || inst.ParentSessionID == "" {
		return ""
	}
	if inst.ParentProjectPath != "" {
		return inst.ParentProjectPath
	}
	for _, candidate := range instances {
		if candidate.ID == inst.ParentSessionID {
			return candidate.ProjectPath
		}
	}
	return ""
}

// handleRemove removes a session by ID or title
func handleRemove(profile string, args []string) {
	fs := flag.NewFlagSet("remove", flag.ContinueOnError)
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	quiet := fs.Bool("quiet", false, "Minimal output")
	quietShort := fs.Bool("q", false, "Minimal output (short)")
	force := fs.Bool("force", false, "Kill and remove a session whose process is still alive (destructive)")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck remove <id|title> [--force]")
		fmt.Println()
		fmt.Println("Remove a session by ID or title: kills its process, removes its")
		fmt.Println("worktree (unless another session still uses it) and deletes it from")
		fmt.Println("the registry. A session whose process is still alive (and that is not")
		fmt.Println("stopped or errored) is refused (exit 1) unless --force is given, the")
		fmt.Println("same guard as 'session remove'.")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
		fmt.Println()
		fmt.Println("Examples:")
		fmt.Println("  agent-deck remove abc12345")
		fmt.Println("  agent-deck remove \"My Project\" --force   # also when it is running")
		fmt.Println("  agent-deck -p work remove abc12345   # Remove from 'work' profile")
	}

	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}

	quietMode := *quiet || *quietShort
	out := NewCLIOutput(*jsonOutput, quietMode)

	identifier := fs.Arg(0)
	if identifier == "" {
		out.Error("session ID or title is required", ErrCodeNotFound)
		if !*jsonOutput {
			fs.Usage()
		}
		exitCLI(1)
	}
	rejectExtraRemoveArgs(out, fs)

	storage, instances, groups, err := loadSessionData(profile)
	if err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}

	// Use shared ResolveSession for consistent matching (ambiguity detection, min prefix length)
	inst, errMsg, errCode := ResolveSession(identifier, instances)
	if inst == nil {
		out.Error(fmt.Sprintf("%s (profile '%s')", errMsg, storage.Profile()), errCode)
		if errCode == ErrCodeNotFound {
			exitCLI(2)
		}
		exitCLI(1)
	}
	// The guard reads the status list shows, not the stored one.
	refreshLiveStatus([]*session.Instance{inst})
	refuseRunningRemoval(out, inst, *force)

	removedID := inst.ID
	removedTitle := inst.Title

	// Snapshot service-unit ownership BEFORE teardown (issue #1721): the
	// pid of the tmux server generation this session belongs to is only
	// observable while the session is still live, and it is what proves
	// the unit we may stop later is the one we actually retired.
	serviceUnitOwnership := inst.ServiceUnitOwnership()

	// Always attempt to kill the tmux session, even if Exists() returns false.
	// The saved status may be stale (e.g., "error" in DB but tmux session still alive).
	// KillAndWait is safe to call on non-existent sessions (returns error which we handle).
	// Uses the synchronous variant so the SIGTERM→SIGKILL escalation finishes
	// before this short-lived CLI exits — otherwise SIGHUP-immune claude
	// processes survive as orphans (issue #59, v1.7.68).
	saveStoppedBeforeRemoval(storage, inst)
	stopErr := killWithCLINotice(inst, true)
	if stopErr != nil {
		// Only warn if the session actually existed (ignore "not found" errors)
		if inst.Exists() && !*jsonOutput {
			fmt.Printf("Warning: failed to kill tmux session: %v\n", stopErr)
			fmt.Println("Session removed from Agent Deck but may still be running in tmux")
		}
	}

	// v1.7.21+: if this session was spawned via LaunchAs=service, the
	// transient systemd-user service unit survives a plain `tmux
	// kill-server` (Restart=on-failure would respawn it). Best-effort
	// stop + reset-failed the unit here so `agent-deck remove` is truly
	// terminal. No-op on non-service-mode sessions and on non-systemd
	// hosts.
	//
	// Gated on proven exclusive ownership (issue #1721): the unit
	// supervises a tmux SERVER, which on the default socket is shared by
	// every sibling session, so an unconditional stop could kill sessions
	// this removal was never allowed to touch.
	_ = inst.RetireServiceUnit(serviceUnitOwnership)

	// Preserve a worktree when its session may still be running or another
	// profile may still use it (#1449).
	worktreeKept := false
	if inst.IsWorktree() {
		worktreeKept, _ = keepWorktreeAfterStop(inst, instances, newWorktreeRemovalGuard(profile), stopErr, false, *jsonOutput)
	}
	if inst.IsWorktree() && !worktreeKept {
		if backend, err := detectAndCreateBackend(inst.WorktreeRepoRoot); err == nil {
			if err := backend.RemoveWorktree(inst.WorktreePath, false); err != nil {
				if !*jsonOutput {
					fmt.Printf("Warning: failed to remove worktree: %v\n", err)
				}
			}
			_ = backend.PruneWorktrees()
		} else if !*jsonOutput {
			fmt.Printf("Warning: failed to initialize VCS for worktree cleanup: %v\n", err)
		}
	}

	// Rebuild instance list without the deleted session and persist groups.
	// v1.9.1 (#909): the rm path now uses RemoveSessionAndVerify which
	//   1. issues a targeted DELETE (busy-retried in statedb),
	//   2. saves groups WITHOUT rewriting the instances table (SaveGroupsOnly,
	//      not SaveWithGroups — the latter's load-modify-write INSERT OR
	//      REPLACE was the structural source of the silent-loss race), and
	//   3. verifies the row is actually gone, retrying the DELETE on
	//      resurrection by a concurrent SaveInstances rewrite.
	// On persistent failure the CLI exits 1 instead of falsely printing
	// "✓ Removed".
	newInstances := make([]*session.Instance, 0, len(instances)-1)
	for _, s := range instances {
		if s.ID != removedID {
			newInstances = append(newInstances, s)
		}
	}
	groupTree := session.NewGroupTreeWithGroups(newInstances, groups)

	if err := storage.RemoveSessionAndVerify(removedID, newInstances, groupTree); err != nil {
		out.Error(fmt.Sprintf("failed to remove session: %v", err), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	inst.RecordTelemetryEnd(telemetry.EndDelete)

	// Best-effort post-removal cleanup (issue #910 sweep, macapp.session.closed).
	// Failures are warned but do not block the rm — the SQLite removal is the
	// user-visible contract.
	warnRemovedSessionCleanup(session.CleanupRemovedSession(storage.Profile(), removedID), removedID, *jsonOutput)
	recordDeletedSession(storage, inst, *jsonOutput)

	out.Success(
		fmt.Sprintf("Removed session: %s (from profile '%s')", removedTitle, storage.Profile()),
		map[string]interface{}{
			"success":       true,
			"id":            removedID,
			"title":         removedTitle,
			"removed":       true,
			"profile":       storage.Profile(),
			"worktree_kept": worktreeKept, // another session still uses it
		},
	)
}

func handleRename(profile string, args []string) {
	fs := flag.NewFlagSet("rename", flag.ContinueOnError)
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	quiet := fs.Bool("quiet", false, "Minimal output")
	quietShort := fs.Bool("q", false, "Minimal output (short)")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck rename <id|title> <new-title>")
		fmt.Println()
		fmt.Println("Rename a session by ID or title.")
		fmt.Println()
		fmt.Println("Examples:")
		fmt.Println("  agent-deck rename abc12345 \"New Name\"")
		fmt.Println("  agent-deck rename \"Old Name\" \"New Name\"")
		fmt.Println("  agent-deck -p work rename abc12345 \"New Name\"   # Rename in 'work' profile")
	}

	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}

	quietMode := *quiet || *quietShort
	out := NewCLIOutput(*jsonOutput, quietMode)

	identifier := fs.Arg(0)
	newTitle := fs.Arg(1)
	if identifier == "" || newTitle == "" {
		out.Error("session ID/title and new title are required", ErrCodeInvalidOperation)
		if !*jsonOutput {
			fs.Usage()
		}
		exitCLI(1)
	}

	storage, _, _, err := loadSessionData(profile)
	if err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}

	// A rename takes a (title, location) pair, exactly as `add` does, so it runs
	// under the same lock and reads the instance list INSIDE it — otherwise two
	// concurrent renames onto one title both see it free.
	regLock, regLockErr := session.AcquireRegistrationLock(profile)
	if regLockErr != nil {
		out.Error(fmt.Sprintf("failed to acquire session registration lock: %v", regLockErr), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	defer regLock.Release()
	instances, groups, err := reloadForRegistration(storage)
	if err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}

	inst, errMsg, errCode := ResolveSession(identifier, instances)
	if inst == nil {
		out.Error(fmt.Sprintf("%s (profile '%s')", errMsg, storage.Profile()), errCode)
		if errCode == ErrCodeNotFound {
			exitCLI(2)
		}
		exitCLI(1)
	}

	oldTitle := inst.Title

	// Refuse a title another session already holds at the SAME LOCATION (but
	// allow renaming to the title this session already has). checkTitleConflict
	// is shared with `add` and `session set <id> title` so all three answer
	// ALREADY_EXISTS; this call site used to answer INVALID_OPERATION for the
	// identical condition, forcing --json consumers to special-case `rename`.
	if msg, code := checkTitleConflict(instances, inst, newTitle); msg != "" {
		out.Error(msg, code)
		exitCLI(1)
	}

	// Route through SetField so the rename also sets TitleLocked — a direct
	// Title assignment would be reverted by the #572 Claude-name sync on the
	// next hook event.
	if _, _, err := session.SetField(inst, session.FieldTitle, newTitle, nil); err != nil {
		out.Error(fmt.Sprintf("failed to rename: %v", err), ErrCodeInvalidOperation)
		exitCLI(1)
	}

	groupTree := session.NewGroupTreeWithGroups(instances, groups)
	if err := storage.SaveWithGroups(instances, groupTree); err != nil {
		out.Error(fmt.Sprintf("failed to save: %v", err), ErrCodeInvalidOperation)
		exitCLI(1)
	}

	out.Success(
		fmt.Sprintf("Renamed session: %q → %q (profile '%s')", oldTitle, newTitle, storage.Profile()),
		map[string]interface{}{
			"success":   true,
			"id":        inst.ID,
			"old_title": oldTitle,
			"new_title": newTitle,
			"profile":   storage.Profile(),
		},
	)
}

// statusCounts holds session counts by status
type statusCounts struct {
	running int
	waiting int
	idle    int
	err     int
	stopped int
	total   int
}

// statusInstances is the set `status` reports on: sessions that are not
// archived. An archived session can keep a live tmux process (a conductor
// archives finished workers; a superseded cross-harness source keeps its old
// pane), but the operator filed it away, so it must not show up as waiting,
// running or idle. This is stricter than `list --json`, which keeps normal
// archives and flags them with "archived": true.
func statusInstances(instances []*session.Instance) []*session.Instance {
	return session.FilterInstancesByArchive(instances, false)
}

func anyStatus(session.Status) bool { return true }

// countByStatus returns the substate of each session wantSubstate accepts, read before the status it can settle.
func countByStatus(instances []*session.Instance, wantSubstate func(session.Status) bool) (statusCounts, map[*session.Instance]session.Substate) {
	return countSessionStates(instances, wantSubstate, true)
}
func countSessionStates(instances []*session.Instance, wantSubstate func(session.Status) bool, live bool) (statusCounts, map[*session.Instance]session.Substate) {
	instances = statusInstances(instances)
	// Warm tmux pane-title cache + load hook statuses so `status`/`status --json`
	// reports the same counts the TUI header and /api/menu do (issue #610).
	// All three leave archived sessions out.
	if live {
		session.RefreshInstancesForCLIStatus(instances)
	}
	// A count needs live status only; native session discovery belongs to the poller.
	var pass session.StatusUpdatePass
	var counts statusCounts
	var substates map[*session.Instance]session.Substate
	if wantSubstate != nil {
		substates = make(map[*session.Instance]session.Substate, len(instances))
	}
	// Independent per-session checks run on a pool; the counts are summed in
	// order afterwards. Each worker writes only its own slot.
	var read []session.Substate
	var wanted []bool
	if wantSubstate != nil {
		read = make([]session.Substate, len(instances))
		wanted = make([]bool, len(instances))
	}
	session.ForEachInstanceParallel(instances, func(i int, inst *session.Instance) {
		if live {
			_ = pass.UpdateStatusOnly(inst)
		}
		if wantSubstate != nil && wantSubstate(inst.Status) {
			wanted[i] = true
			if live {
				read[i] = inst.Substate()
			}
		}
	})
	for i, inst := range instances {
		if wanted != nil && wanted[i] {
			substates[inst] = read[i]
		}
		switch summaryBucket(inst.Status) {
		case session.StatusRunning:
			counts.running++
		case session.StatusWaiting:
			counts.waiting++
		case session.StatusIdle:
			counts.idle++
		case session.StatusError:
			counts.err++
		case session.StatusStopped:
			counts.stopped++
		}
		counts.total++
	}
	return counts, substates
}

// handleStatus shows session status summary
func handleStatus(profile string, args []string) {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	verbose := fs.Bool("verbose", false, "Show detailed session list")
	verboseShort := fs.Bool("v", false, "Show detailed session list (short)")
	quiet := fs.Bool("quiet", false, "Only output waiting count (for scripts)")
	quietShort := fs.Bool("q", false, "Only output waiting count (short)")
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	// --stale (#1704): read-only lifecycle candidate view. See status_stale.go
	// for the heuristics (never-started / bash-idle / last-activity) and the
	// hard suggest-only constraint — this flag branches out before any of the
	// counting/printing logic below and never mutates a session.
	stale := fs.Bool("stale", false, "Show read-only stale-session candidates (never stops or removes anything)")
	staleThreshold := fs.String("threshold", defaultStaleThreshold.String(), "Staleness age threshold for --stale, e.g. 24h, 48h, 168h (Go duration syntax)")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck status [options]")
		fmt.Println()
		fmt.Println("Show a summary of session statuses.")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
		fmt.Println()
		fmt.Println("Examples:")
		fmt.Println("  agent-deck status              # Quick summary")
		fmt.Println("  agent-deck status -v           # Detailed list")
		fmt.Println("  agent-deck status -q           # Just waiting count")
		fmt.Println("  agent-deck -p work status      # Status for 'work' profile")
		fmt.Println("  agent-deck status --stale                  # Read-only stale-candidate view (never-started/bash-idle/last-activity)")
		fmt.Println("  agent-deck status --stale --threshold 48h  # Widen the staleness window")
		fmt.Println("  agent-deck status --stale --json           # Machine-readable candidates, for agents")
		fmt.Println()
		fmt.Println("--stale --json shape:")
		fmt.Println(`  {"threshold_seconds":86400,"total":5,"stale_count":2,"note":"...",`)
		fmt.Println(`   "candidates":[{"id":"...","title":"...","tool":"...","status":"idle",`)
		fmt.Println(`     "substate":"...","path":"...","group_path":"...","parent_session_id":"...",`)
		fmt.Println(`     "reasons":["never-started"],"never_started":true,"created_at":"...",`)
		fmt.Println(`     "last_started_at":"...","last_activity_at":"...","last_activity_age_seconds":90000}]}`)
		fmt.Println("  --stale is READ-ONLY: it never stops or removes a session. Review candidates,")
		fmt.Println("  then act yourself via `session stop`/`session remove`.")
	}

	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}
	if *stale {
		threshold, err := time.ParseDuration(*staleThreshold)
		if err != nil {
			fmt.Printf("Error: invalid --threshold %q: %v\n", *staleThreshold, err)
			exitCLI(1)
		}
		if threshold < 0 {
			fmt.Printf("Error: --threshold must not be negative, got %q\n", *staleThreshold)
			exitCLI(1)
		}
		ensureTmuxInPathOrExit()
		runStatusStale(profile, threshold, *jsonOutput)
		return
	}
	release, live := beginStatusPoll(profile, false, false)
	defer release()
	if live {
		ensureTmuxInPathOrExit()
	}

	// Load sessions
	storage, err := session.NewStorageWithProfile(profile)
	if err != nil {
		fmt.Printf("Error: failed to initialize storage: %v\n", err)
		exitCLI(1)
	}

	instances, _, err := storage.LoadWithGroups()
	if err != nil {
		fmt.Printf("Error: failed to load sessions: %v\n", err)
		exitCLI(1)
	}
	// Archived sessions are not counted or listed; see statusInstances.
	instances = statusInstances(instances)

	if len(instances) == 0 && (live || !*jsonOutput) {
		if *jsonOutput {
			fmt.Println(`{"waiting": 0, "running": 0, "idle": 0, "error": 0, "stopped": 0, "total": 0}`)
		} else if *quiet || *quietShort {
			fmt.Println("0")
		} else {
			fmt.Printf("No sessions in profile '%s'.\n", storage.Profile())
		}
		return
	}

	type statusSessionJSON struct {
		ID           string `json:"id"`
		Title        string `json:"title"`
		Tool         string `json:"tool"`
		ModelID      string `json:"model_id,omitempty"`
		Model        string `json:"model,omitempty"`
		ModelVersion string `json:"model_version,omitempty"`
		Status       string `json:"status"`
		// Added, never renamed: omitempty keeps existing output byte-stable.
		Substate       string `json:"substate,omitempty"`
		ExitCode       *int   `json:"exit_code,omitempty"`
		SubstateDetail string `json:"substate_detail,omitempty"`
		Path           string `json:"path"`

		// BackgroundWork: see buildListJSONRows (issue #2473).
		BackgroundWork *tmux.BackgroundWork `json:"background_work,omitempty"`
		// InboxDeferred is inbox_deferred_<reason> while the session's last
		// Claude turn edge could not be proven its own (issue #3617); the
		// cure is to restart it through Agent Deck.
		InboxDeferred string `json:"inbox_deferred,omitempty"`
	}
	type statusJSON struct {
		Live     *bool               `json:"live,omitempty"`
		Waiting  int                 `json:"waiting"`
		Running  int                 `json:"running"`
		Idle     int                 `json:"idle"`
		Error    int                 `json:"error"`
		Stopped  int                 `json:"stopped"`
		Total    int                 `json:"total"`
		Sessions []statusSessionJSON `json:"sessions,omitempty"`
	}
	// Quiet text output prints only the waiting count, so it needs no per-row substate.
	showRows := (*verbose || *verboseShort) && (*jsonOutput || !(*quiet || *quietShort))
	var wantSubstate func(session.Status) bool
	if showRows {
		wantSubstate = anyStatus
	}
	counts, substates := countSessionStates(instances, wantSubstate, live)
	var rows []statusSessionJSON
	if *jsonOutput && showRows {
		for _, inst := range instances {
			substate, counted := substates[inst]
			if !counted {
				continue
			}
			sj := statusSessionJSON{
				ID:             inst.ID,
				Title:          inst.Title,
				Tool:           inst.Tool,
				Status:         StatusString(inst.Status),
				Substate:       string(substate),
				ExitCode:       inst.ExitCode(),
				SubstateDetail: inst.SubstateDetail(),
				BackgroundWork: inst.BackgroundWorkJSON(),
				Path:           inst.ProjectPath,
			}
			if d, ok := session.LoadInboxDeferred(inst.ID); ok {
				sj.InboxDeferred = d.Code()
			}
			if modelInfo := inst.LaunchModelInfo(); modelInfo.ModelID != "" {
				sj.ModelID = modelInfo.ModelID
				sj.Model = modelInfo.ModelID
				sj.ModelVersion = modelInfo.Version
			}
			rows = append(rows, sj)
		}
	}

	// Output based on flags
	if *jsonOutput {
		resp := statusJSON{
			Waiting:  counts.waiting,
			Running:  counts.running,
			Idle:     counts.idle,
			Error:    counts.err,
			Stopped:  counts.stopped,
			Total:    counts.total,
			Sessions: rows,
		}
		if !live {
			resp.Live = &live
		}
		output, _ := json.Marshal(resp)
		fmt.Println(string(output))
	} else if *quiet || *quietShort {
		fmt.Println(counts.waiting)
	} else if *verbose || *verboseShort {
		// Detailed output grouped by status
		printStatusGroup := func(label, symbol string, status session.Status) {
			var matching []*session.Instance
			for _, inst := range instances {
				if summaryBucket(inst.Status) == status {
					matching = append(matching, inst)
				}
			}
			if len(matching) == 0 {
				return
			}
			fmt.Printf("%s (%d):\n", label, len(matching))
			for _, inst := range matching {
				path := FormatPath(inst.ProjectPath)
				suffix := ""
				sub := substates[inst]
				if lbl := SubstateLabel(sub); lbl != "" {
					if work := inst.BackgroundWork(); work.InFlight() {
						lbl += ": " + work.Summary() // issue #2473
					} else if isLimitSubstate(sub) {
						// Name what the session is waiting on ("usage limit: weekly
						// limit · resets 12pm"), not just that it waits.
						if detail := inst.SubstateDetail(); detail != "" {
							lbl += ": " + detail
						}
					}
					suffix = "  [" + lbl + "]"
					if exitCode := inst.ExitCode(); exitCode != nil {
						suffix = fmt.Sprintf("  [%s: %d]", lbl, *exitCode)
					}
				}
				if d, ok := session.LoadInboxDeferred(inst.ID); ok {
					suffix += "  [" + d.Code() + ": " + d.Cure() + "]"
				}
				fmt.Printf("  %s %-16s %-10s %-22s %s%s\n", symbol, inst.Title, inst.Tool, truncate(modelStatusDisplay(inst), 22), path, suffix)
			}
			fmt.Println()
		}

		printStatusGroup("WAITING", "◐", session.StatusWaiting)
		printStatusGroup("RUNNING", "●", session.StatusRunning)
		printStatusGroup("IDLE", "○", session.StatusIdle)
		printStatusGroup("STOPPED", "■", session.StatusStopped)
		printStatusGroup("ERROR", "✕", session.StatusError)

		fmt.Printf("Total: %d sessions in profile '%s'\n", counts.total, storage.Profile())
	} else {
		// Compact output
		fmt.Println(compactStatusLine(counts.waiting, counts.running, counts.idle, counts.stopped, counts.err))
	}

	// Show update notice if available (skip for JSON/quiet output)
	if !*jsonOutput && !*quiet && !*quietShort {
		printUpdateNotice()
	}
}

// handleProfile manages profiles (list, create, delete, default)
func handleProfile(args []string) {
	// Extract --json and -q/--quiet flags from anywhere in args
	var jsonMode, quietMode bool
	var filteredArgs []string
	for _, arg := range args {
		switch arg {
		case "--json":
			jsonMode = true
		case "--quiet", "-q":
			quietMode = true
		default:
			filteredArgs = append(filteredArgs, arg)
		}
	}
	out := NewCLIOutput(jsonMode, quietMode)

	if len(filteredArgs) == 0 {
		// Default to list
		handleProfileList(out, jsonMode)
		return
	}

	if filteredArgs[0] == "help" || filteredArgs[0] == "--help" || filteredArgs[0] == "-h" {
		printProfileHelp()
		return
	}

	switch filteredArgs[0] {
	case "list", "ls":
		handleProfileList(out, jsonMode)
	case "create", "new":
		if len(filteredArgs) >= 2 && isHelpArg(filteredArgs[1]) {
			printProfileCreateHelp()
			return
		}
		if len(filteredArgs) < 2 {
			out.Error("profile name is required", ErrCodeInvalidOperation)
			if !jsonMode {
				printProfileCreateHelp()
			}
			exitCLI(1)
		}
		handleProfileCreate(out, filteredArgs[1])
	case "delete", "rm":
		if len(filteredArgs) >= 2 && isHelpArg(filteredArgs[1]) {
			printProfileDeleteHelp()
			return
		}
		if len(filteredArgs) < 2 {
			out.Error("profile name is required", ErrCodeInvalidOperation)
			if !jsonMode {
				printProfileDeleteHelp()
			}
			exitCLI(1)
		}
		handleProfileDelete(out, jsonMode, filteredArgs[1:])
	case "default":
		if len(filteredArgs) >= 2 && isHelpArg(filteredArgs[1]) {
			printProfileDefaultHelp()
			return
		}
		if len(filteredArgs) < 2 {
			// Show current default
			config, err := session.LoadConfig()
			if err != nil {
				out.Error(fmt.Sprintf("failed to load config: %v", err), ErrCodeInvalidOperation)
				exitCLI(1)
			}
			out.Success(fmt.Sprintf("Default profile: %s", config.DefaultProfile), map[string]interface{}{
				"success":         true,
				"default_profile": config.DefaultProfile,
			})
			return
		}
		handleProfileSetDefault(out, filteredArgs[1])
	default:
		out.Error(fmt.Sprintf("unknown profile command: %s", filteredArgs[0]), ErrCodeInvalidOperation)
		if !jsonMode {
			fmt.Println()
			printProfileHelp()
		}
		exitCLI(1)
	}
}

func printProfileHelp() {
	fmt.Println("Usage: agent-deck profile <command>")
	fmt.Println()
	fmt.Println("Manage named Agent Deck profiles.")
	fmt.Println()
	fmt.Println("Commands:")
	fmt.Println("  list              List all profiles")
	fmt.Println("  create <name>     Create a new profile")
	fmt.Println("  delete <name>     Delete a profile")
	fmt.Println("  default [name]    Show or set default profile")
}

func printProfileCreateHelp() {
	fmt.Println("Usage: agent-deck profile create <name>")
}

func printProfileDeleteHelp() {
	fmt.Println("Usage: agent-deck profile delete <name> [--yes] [--json]")
	fmt.Println()
	fmt.Println("Delete a profile and all its sessions. Refuses while any of its sessions")
	fmt.Println("is running (stop them first). Asks for confirmation unless --yes is given;")
	fmt.Println("with --json and no --yes it returns an error instead of asking.")
}

func printProfileDefaultHelp() {
	fmt.Println("Usage: agent-deck profile default [name]")
}

func isHelpArg(arg string) bool {
	return arg == "help" || arg == "--help" || arg == "-h"
}

func handleProfileList(out *CLIOutput, jsonMode bool) {
	profiles, err := session.ListProfiles()
	if err != nil {
		out.Error(fmt.Sprintf("failed to list profiles: %v", err), ErrCodeInvalidOperation)
		exitCLI(1)
	}

	config, _ := session.LoadConfig()
	defaultProfile := session.DefaultProfile
	if config != nil {
		defaultProfile = config.DefaultProfile
	}

	if jsonMode {
		var profileList []map[string]interface{}
		for _, p := range profiles {
			profileList = append(profileList, map[string]interface{}{
				"name":       p,
				"is_default": p == defaultProfile,
				// #1926: let tooling filter the underscore-prefixed profiles
				// (test fixtures, scratch) without re-deriving the convention.
				// Additive — nothing is removed from the payload.
				"internal": isInternalProfileName(p),
			})
		}
		out.Success("", map[string]interface{}{
			"success":         true,
			"profiles":        profileList,
			"default_profile": defaultProfile,
			"total":           len(profiles),
		})
		return
	}

	if len(profiles) == 0 {
		fmt.Println("No profiles found.")
		fmt.Println("Run 'agent-deck' to create the default profile automatically.")
		return
	}

	// #1926: underscore-prefixed profiles are test fixtures and scratch state.
	// Listed flat they bury the real ones — the report had seven of them ahead
	// of the profiles the user actually cared about. Separated, not hidden:
	// hiding by default would make a profile someone deliberately named with a
	// leading underscore vanish with no way to notice.
	var normal, internal []string
	for _, p := range profiles {
		if isInternalProfileName(p) {
			internal = append(internal, p)
			continue
		}
		normal = append(normal, p)
	}

	printProfile := func(p string) {
		if p == defaultProfile {
			fmt.Printf("  * %s (default)\n", p)
			return
		}
		fmt.Printf("    %s\n", p)
	}

	fmt.Println("Profiles:")
	for _, p := range normal {
		printProfile(p)
	}
	if len(normal) == 0 {
		fmt.Println("    (none)")
	}

	if len(internal) > 0 {
		fmt.Printf("\nInternal (test fixtures and scratch, '_' prefix): %d\n", len(internal))
		for _, p := range internal {
			printProfile(p)
		}
	}

	fmt.Printf("\nTotal: %d profiles\n", len(profiles))
}

// isInternalProfileName reports whether a profile name follows the project's
// underscore convention for test fixtures and scratch state (_test, _baseline,
// …). Purely a display concern: nothing about the profile behaves differently,
// and the listing separates rather than hides so an unexpected one is still
// visible (#1926).
func isInternalProfileName(name string) bool {
	return strings.HasPrefix(name, "_")
}

func handleProfileCreate(out *CLIOutput, name string) {
	if err := session.CreateProfile(name); err != nil {
		out.Error(fmt.Sprintf("%v", err), ErrCodeAlreadyExists)
		exitCLI(1)
	}
	out.Success(fmt.Sprintf("Created profile: %s", name), map[string]interface{}{
		"success": true,
		"name":    name,
		"created": true,
	})
}

func handleProfileDelete(out *CLIOutput, jsonMode bool, args []string) {
	var name string
	yes := false
	for _, a := range args {
		switch a {
		case "--yes", "-y", "--force", "-f":
			yes = true
		default:
			if strings.HasPrefix(a, "-") {
				out.Error(fmt.Sprintf("unknown flag %q for profile delete", a), ErrCodeInvalidOperation)
				exitCLI(1)
			}
			if name != "" {
				out.Error(fmt.Sprintf("profile delete takes one profile name, got %q and %q", name, a), ErrCodeInvalidOperation)
				exitCLI(1)
			}
			name = a
		}
	}
	if name == "" {
		out.Error("profile name is required", ErrCodeInvalidOperation)
		exitCLI(1)
	}

	// Existence and the last-profile guard come before any question.
	if err := session.CheckProfileDeletable(name); err != nil {
		out.Error(fmt.Sprintf("%v", err), ErrCodeNotFound)
		exitCLI(1)
	}

	total, running, err := profileSessionCounts(name)
	if err != nil {
		out.Error(fmt.Sprintf("failed to read sessions of profile '%s': %v", name, err), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	// Deleting the directory would leave running agents untracked. Refuse
	// rather than kill them: stopping is a separate, visible decision.
	if len(running) > 0 {
		out.Error(fmt.Sprintf(
			"profile '%s' has %d running session(s): %s; stop them first (agent-deck -p %s session stop <id>), then delete the profile",
			name, len(running), strings.Join(running, ", "), name,
		), ErrCodeInvalidOperation)
		exitCLI(1)
	}

	if !yes {
		if jsonMode {
			out.Error(fmt.Sprintf("deleting profile '%s' needs confirmation: pass --yes to delete it and its %s", name, pluralSessions(total)), ErrCodeInvalidOperation)
			exitCLI(1)
		}
		fmt.Printf(
			"Delete profile '%s' and its %s? This cannot be undone. [y/N] ",
			name, pluralSessions(total),
		)
		var response string
		_, _ = fmt.Scanln(&response)
		if response != "y" && response != "Y" {
			fmt.Println("Cancelled.")
			return
		}
	}

	if err := session.DeleteProfile(name); err != nil {
		out.Error(fmt.Sprintf("%v", err), ErrCodeNotFound)
		exitCLI(1)
	}
	out.Success(fmt.Sprintf("Deleted profile: %s (%s)", name, pluralSessions(total)), map[string]interface{}{
		"success":  true,
		"name":     name,
		"deleted":  true,
		"sessions": total,
	})
}

// profileSessionCounts returns how many sessions profile holds and the titles
// of those whose tmux session is alive.
func profileSessionCounts(profile string) (int, []string, error) {
	storage, instances, _, err := loadSessionData(profile)
	if err != nil {
		return 0, nil, err
	}
	defer storage.Close()
	var running []string
	for _, inst := range instances {
		if inst.Exists() {
			running = append(running, inst.Title)
		}
	}
	return len(instances), running, nil
}

func handleProfileSetDefault(out *CLIOutput, name string) {
	if err := session.SetDefaultProfile(name); err != nil {
		out.Error(fmt.Sprintf("%v", err), ErrCodeNotFound)
		exitCLI(1)
	}
	out.Success(fmt.Sprintf("Default profile set to: %s", name), map[string]interface{}{
		"success":         true,
		"name":            name,
		"default_profile": name,
	})
}

// handleUpdate checks for and performs updates
func handleUpdate(args []string) {
	// Private SSH request. Keep the audit log and any diagnostics local.
	if len(args) == 2 && args[0] == "--nudge-outcome" {
		path, err := effectiveCachePath(update.AuditLogFileName)
		if err != nil || session.ExportNudgeOutcome(os.Stdout, path, args[1]) != nil {
			exitCLI(1)
		}
		return
	}
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	checkOnly := fs.Bool("check", false, "Only check for updates, don't install")
	jsonOut := fs.Bool("json", false, "With --check: print the result as JSON (current, latest, available, publishing, auto_install, auto_restart, timer, on_disk, running_tuis, pending_launch_agents, remote_nudges, shadowed_by); with --timer-status/--install-timer/--ensure-timer: the timer state or what was done")
	targetVersion := fs.String("version", "", "Install a specific released version (e.g. 1.7.3); may be a downgrade")
	unattended := fs.Bool("unattended", false, "Install without prompts (no changelog, no stdin); honours [updates] auto_install; exit 2 on Homebrew installs")
	checkNow := fs.Bool("check-now", false, "Same as --unattended, but for a controller's nudge: checks GitHub right away and never nudges this host's own remotes")
	trigger := fs.String("trigger", "", "Who started this run, for the debug log: tui, timer or manual (default: $AGENTDECK_UPDATE_TRIGGER or manual)")
	installTimer := fs.Bool("install-timer", false, "Install the daily unattended update timer (launchd on macOS, systemd --user on Linux), rewrite a stale one, migrate a legacy agentdeck-autoupdate unit; an active current timer is left alone")
	ensureTimer := fs.Bool("ensure-timer", false, "Install or heal the update timer only where none is active (what unattended runs, the daemon and remote update do); honours [updates] check_enabled and manage_timer")
	uninstallTimer := fs.Bool("uninstall-timer", false, "Remove the daily unattended update timer")
	timerStatus := fs.Bool("timer-status", false, "Show whether the daily update timer is installed and loaded (kinds: launchd, systemd, systemd-legacy, none)")
	dryRun := fs.Bool("dry-run", false, "With --install-timer/--ensure-timer/--uninstall-timer: print the files and commands, execute nothing")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck update [options]")
		fmt.Println()
		fmt.Println("Check for and install updates (always checks GitHub for latest).")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
		fmt.Println()
		fmt.Println("Examples:")
		fmt.Println("  agent-deck update                     # Check and install latest if available")
		fmt.Println("  agent-deck update --check             # Only check, don't install")
		fmt.Println("  agent-deck update --check --json      # Machine-readable check incl. timer state, running TUIs, pending launch agents")
		fmt.Println("  agent-deck update --version 1.7.3     # Install a specific version (may downgrade)")
		fmt.Println("  agent-deck update --unattended        # No prompts; what the timer and the TUI run")
		fmt.Println("  agent-deck update --check-now          # What a controller's nudge runs on this host")
		fmt.Println("  agent-deck update --install-timer     # Daily unattended update at 07:MM (random minute)")
		fmt.Println("  agent-deck update --install-timer --dry-run")
		fmt.Println("  agent-deck update --ensure-timer      # Install/heal only where no timer is active")
		fmt.Println("  agent-deck update --uninstall-timer")
		fmt.Println("  agent-deck update --timer-status [--json]")
		fmt.Println()
		fmt.Println("On macOS every install re-registers com.agentdeck.* launchd agents that run")
		fmt.Println("this binary (bootout + bootstrap), otherwise they crash-loop with EX_CONFIG.")
	}

	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}

	shutdownLog := initUpdateCommandLogging()
	exit := func(code int) {
		shutdownLog()
		exitCLI(code)
	}

	timerOpts := timerCommandOptions{DryRun: *dryRun, JSON: *jsonOut, ManageTimer: session.GetUpdateSettings().GetManageTimer()}
	switch {
	case *installTimer:
		exit(runTimerCommand("install", timerOpts, os.Stdout))
	case *ensureTimer:
		exit(runTimerCommand("ensure", timerOpts, os.Stdout))
	case *uninstallTimer:
		exit(runTimerCommand("uninstall", timerOpts, os.Stdout))
	case *timerStatus:
		timerOpts.DryRun = false
		exit(runTimerCommand("status", timerOpts, os.Stdout))
	}

	if *unattended || *checkNow {
		// The TUI runs this child with its stdout on a pipe. Should the TUI
		// go away mid-run (a quit, or a restart that slipped past the
		// in-flight guard), the next progress line would otherwise kill
		// this process with SIGPIPE half way through the remote sweep and
		// leave its sweep marker and update.lock behind. Everything that
		// matters is in the debug log; a lost stdout is just EPIPE here.
		signal.Ignore(syscall.SIGPIPE)
		effectiveTrigger := updateTrigger(*trigger)
		if *checkNow && strings.TrimSpace(*trigger) == "" {
			effectiveTrigger = "nudge"
		}
		deps, closeAudit := realUnattendedDeps(effectiveTrigger)
		code := runUnattendedUpdate(deps)
		closeAudit()
		exit(code)
	}

	if strings.TrimSpace(*targetVersion) != "" {
		handleUpdateToSpecificVersion(*targetVersion, *checkOnly)
		return
	}

	if *checkOnly && *jsonOut {
		info, err := update.CheckForUpdate(Version, true)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error checking for updates: %v\n", err)
			exit(1)
		}
		var timer update.TimerStatus
		if cfg, err := update.DefaultTimerConfig(); err == nil {
			timer = update.QueryTimerStatus(cfg, update.ExecRunner{})
		}
		onDisk := onDiskVersion()
		doc := buildUpdateCheckJSON(info, session.GetUpdateSettings(), timer, onDisk, runningTUIReports(onDisk), pendingLaunchAgentsForCheck(), session.LoadRemoteNudges()...)
		doc.ShadowedBy = shadowedBy(onDisk)
		if err := printUpdateCheckJSON(os.Stdout, doc); err != nil {
			exit(1)
		}
		exit(0)
	}

	fmt.Printf("Agent Deck v%s\n", Version)
	fmt.Println("Checking for updates...")

	// Always force check when user explicitly runs 'update' command
	// Cache is only useful for background checks (TUI startup), not explicit requests
	info, err := update.CheckForUpdate(Version, true)
	if err != nil {
		fmt.Printf("Error checking for updates: %v\n", err)
		exitCLI(1)
	}

	// #1759: a release is visible on GitHub before its binaries finish
	// uploading. CheckForUpdate degrades to the newest installable release and
	// reports the in-flight one here, so say that plainly instead of either
	// erroring out or implying the user is already current.
	if info.PublishingVersion != "" {
		fmt.Printf("\nℹ v%s was just released but its binaries are not attached yet.\n", info.PublishingVersion)
		fmt.Println("  Re-run `agent-deck update` in a few minutes to get it.")
	}

	if !info.Available {
		if info.PublishingVersion == "" {
			fmt.Println("✓ You're running the latest version!")
		}
		if *checkOnly {
			onDisk := onDiskVersion()
			printOutdatedTUIs(onDisk)
			printPendingLaunchAgents()
			printFailedRemoteNudges(os.Stdout, session.LoadRemoteNudges())
			printPathShadowing(os.Stdout, update.FindShadowingCopies(onDisk), updateCLILog)
			return
		}
		// Nothing to install, but a launch agent an earlier run left
		// pending is retried here too, loudly when it still fails.
		if err := drainPendingLaunchAgents(updateCLILog); err != nil {
			fmt.Printf("\nLaunch agent still not re-registered: %v\n", err)
			exitCLI(1)
		}
		return
	}

	fmt.Printf("\n⬆ Update available: v%s → v%s\n", info.CurrentVersion, info.LatestVersion)
	fmt.Printf("  Release: %s\n", info.ReleaseURL)

	// Fetch and display changelog
	displayChangelog(info.CurrentVersion, info.LatestVersion)

	installPath, homebrewUpgradeCmd, homebrewManaged, hbErr := update.DetectHomebrewManagedInstall()
	if hbErr != nil {
		// Non-fatal: fall back to direct updater flow.
		homebrewManaged = false
	}
	homebrewInstallCmd := homebrewUpgradeCmd
	if homebrewManaged {
		homebrewInstallCmd = fmt.Sprintf("brew update && %s", homebrewUpgradeCmd)
	}

	if *checkOnly {
		if homebrewManaged {
			fmt.Printf("\nHomebrew-managed install detected at %s\n", installPath)
			fmt.Printf("Run `%s` to install.\n", homebrewInstallCmd)
		} else {
			fmt.Println("\nRun 'agent-deck update' to install.")
		}
		onDisk := onDiskVersion()
		printOutdatedTUIs(onDisk)
		printPendingLaunchAgents()
		printFailedRemoteNudges(os.Stdout, session.LoadRemoteNudges())
		printPathShadowing(os.Stdout, update.FindShadowingCopies(onDisk), updateCLILog)
		return
	}

	if homebrewManaged {
		fmt.Printf("\nHomebrew-managed install detected at %s\n", installPath)
		fmt.Printf("Will run: %s\n", homebrewInstallCmd)
	}

	// Confirm update - drain any buffered input first to avoid garbage
	drainStdin()
	if homebrewManaged {
		fmt.Print("\nInstall update via Homebrew now? [Y/n] ")
	} else {
		fmt.Print("\nInstall update? [Y/n] ")
	}
	reader := bufio.NewReader(os.Stdin)
	response, _ := reader.ReadString('\n')
	response = strings.TrimSpace(response)
	if response != "" && response != "y" && response != "Y" {
		fmt.Println("Update cancelled.")
		return
	}

	// Perform update (direct binary replacement or Homebrew upgrade)
	fmt.Println()
	warnIfLaunchctlUnavailable()
	if err := recordUpdateAttempt(info.CurrentVersion, info.LatestVersion, telemetry.UpdateManual, "manual", func(rec *update.FlipRecorder) error {
		if homebrewManaged {
			if err := runHomebrewUpgradeWithRefresh(homebrewUpgradeCmd); err != nil {
				fmt.Printf("Error installing update via Homebrew: %v\n", err)
				return err
			}
			return nil
		}
		release, err := update.FetchReleaseByTag(info.LatestVersion)
		if err != nil {
			fmt.Printf("Error installing update: failed to fetch release info: %v\n", err)
			return err
		}
		if err := update.PerformVerifiedUpdate(release, runtime.GOOS, runtime.GOARCH, rec); err != nil {
			fmt.Printf("Error installing update: %v\n", err)
			return err
		}
		return nil
	}); err != nil {
		exitCLI(1)
	}

	// Update bridge.py if conductor is installed
	if err := update.UpdateBridgePy(); err != nil {
		fmt.Printf("Warning: Failed to update bridge.py: %v\n", err)
		fmt.Println("  You can manually refresh it with: agent-deck conductor setup <name>")
	}

	if !finishInstallHygiene(info.LatestVersion) {
		exit(1)
	}

	fmt.Printf("\n✓ Updated to v%s\n", info.LatestVersion)
	fmt.Println("  Restart agent-deck to use the new version.")
	printPathShadowing(os.Stdout, update.FindShadowingCopies(info.LatestVersion), updateCLILog)
	printWhatsNewAfterUpdate(context.Background(), os.Stdout, info.CurrentVersion, info.LatestVersion, true)

	// Offer to update remotes
	updateRemotesAfterLocalUpdate(info.LatestVersion)
	shutdownLog()
}

// handleUpdateToSpecificVersion installs a user-specified release version.
// Unlike the default update flow, this bypasses the "is this newer?" check so
// callers can reinstall or downgrade to a prior release on purpose.
func handleUpdateToSpecificVersion(requested string, checkOnly bool) {
	fmt.Printf("Agent Deck v%s\n", Version)

	normalized := update.NormalizeReleaseTag(requested)
	if normalized == "" {
		fmt.Println("Error: --version requires a non-empty version (e.g. 1.7.3)")
		exitCLI(1)
	}
	targetVersion := strings.TrimPrefix(normalized, "v")

	installPath, homebrewUpgradeCmd, homebrewManaged, hbErr := update.DetectHomebrewManagedInstall()
	if hbErr != nil {
		homebrewManaged = false
	}
	if homebrewManaged {
		fmt.Printf("\nHomebrew-managed install detected at %s\n", installPath)
		fmt.Printf("Pinning to a specific version is not supported via this command.\n")
		fmt.Printf("Use Homebrew directly, or run `%s` for the latest.\n", homebrewUpgradeCmd)
		exitCLI(1)
	}

	fmt.Printf("Fetching release %s...\n", normalized)
	release, err := update.FetchReleaseByTag(normalized)
	if err != nil {
		fmt.Printf("Error: %v\n", err)
		exitCLI(1)
	}

	downloadURL := update.GetAssetURLForPlatform(release, runtime.GOOS, runtime.GOARCH)
	if downloadURL == "" {
		fmt.Printf("Error: release %s has no binary for %s/%s\n", normalized, runtime.GOOS, runtime.GOARCH)
		exitCLI(1)
	}

	cmp := update.CompareVersions(Version, targetVersion)
	switch {
	case cmp == 0:
		fmt.Printf("\n↻ Reinstalling v%s (current = requested)\n", targetVersion)
	case cmp < 0:
		fmt.Printf("\n⬆ Installing v%s → v%s\n", Version, targetVersion)
	default:
		fmt.Printf("\n⬇ Downgrading v%s → v%s\n", Version, targetVersion)
	}
	fmt.Printf("  Release: %s\n", release.HTMLURL)

	if checkOnly {
		fmt.Println("\nRun without --check to install.")
		return
	}

	drainStdin()
	defaultYes := cmp <= 0
	prompt := fmt.Sprintf("\nInstall v%s now? [Y/n] ", targetVersion)
	if !defaultYes {
		prompt = fmt.Sprintf("\nDowngrade to v%s now? [y/N] ", targetVersion)
	}
	fmt.Print(prompt)
	reader := bufio.NewReader(os.Stdin)
	response, _ := reader.ReadString('\n')
	response = strings.TrimSpace(strings.ToLower(response))

	confirmed := response == "y" || response == "yes" || (defaultYes && response == "")
	if !confirmed {
		fmt.Println("Update cancelled.")
		return
	}

	fmt.Println()
	warnIfLaunchctlUnavailable()
	if err := recordUpdateAttempt(Version, targetVersion, telemetry.UpdateManual, "manual-version", func(rec *update.FlipRecorder) error {
		return update.PerformVerifiedUpdate(release, runtime.GOOS, runtime.GOARCH, rec)
	}); err != nil {
		fmt.Printf("Error installing v%s: %v\n", targetVersion, err)
		exitCLI(1)
	}

	if err := update.UpdateBridgePy(); err != nil {
		fmt.Printf("Warning: Failed to update bridge.py: %v\n", err)
		fmt.Println("  You can manually refresh it with: agent-deck conductor setup <name>")
	}

	if !finishInstallHygiene(targetVersion) {
		exitCLI(1)
	}

	fmt.Printf("\n✓ Installed v%s\n", targetVersion)
	fmt.Println("  Restart agent-deck to use this version.")
	printPathShadowing(os.Stdout, update.FindShadowingCopies(targetVersion), updateCLILog)
	if update.CompareVersions(Version, targetVersion) < 0 {
		printWhatsNewAfterUpdate(context.Background(), os.Stdout, Version, targetVersion, true)
	}
}

// brewRunner abstracts `brew <args...>` so tests can inject canned output
// without touching the real binary. The contract: return the combined
// stdout+stderr captured from the invocation, plus the process exit error
// (nil on exit 0). Implementations may also tee output to the terminal so
// the user still sees brew's live progress.
type brewRunner interface {
	Run(args ...string) ([]byte, error)
}

// execBrewRunner is the production runner: it invokes the real `brew` binary
// and tees its output to the user's terminal while capturing a copy for the
// post-run inspection that #954 requires.
type execBrewRunner struct{ bin string }

func (e *execBrewRunner) Run(args ...string) ([]byte, error) {
	// #nosec G204 -- e.bin is an internal path (typically "brew") chosen by
	// the install path resolver; args are constructed by the brew_cmd.go
	// runner, not from external input.
	cmd := exec.Command(e.bin, args...)
	cmd.Stdin = os.Stdin
	var buf bytes.Buffer
	cmd.Stdout = io.MultiWriter(os.Stdout, &buf)
	cmd.Stderr = io.MultiWriter(os.Stderr, &buf)
	err := cmd.Run()
	return buf.Bytes(), err
}

func runHomebrewUpgradeWithRefresh(homebrewUpgradeCmd string) error {
	cmdParts := strings.Fields(homebrewUpgradeCmd)
	if len(cmdParts) == 0 {
		return fmt.Errorf("empty Homebrew upgrade command")
	}
	return runHomebrewUpgradeWith(&execBrewRunner{bin: cmdParts[0]}, homebrewUpgradeCmd)
}

// runHomebrewUpgradeWith executes `brew update` then `brew <upgrade args>` via
// the supplied runner. It fails loudly when brew exits 0 but its output shows
// the formula was refused (e.g. "Warning: agent-deck X.Y.Z already installed")
// — see #954, reported by @alexandergharibian.
func runHomebrewUpgradeWith(r brewRunner, homebrewUpgradeCmd string) error {
	cmdParts := strings.Fields(homebrewUpgradeCmd)
	if len(cmdParts) == 0 {
		return fmt.Errorf("empty Homebrew upgrade command")
	}

	if _, err := r.Run("update"); err != nil {
		return fmt.Errorf("failed to refresh Homebrew metadata: %w", err)
	}

	out, err := r.Run(cmdParts[1:]...)
	if err != nil {
		return fmt.Errorf("failed to run `%s`: %w", homebrewUpgradeCmd, err)
	}

	if brewRefusedUpgrade(string(out)) {
		return fmt.Errorf(
			"brew did not upgrade agent-deck; the tap formula may be stale (#954). "+
				"Try `brew untap asheshgoplani/tap && brew tap asheshgoplani/tap && %s`, "+
				"or download the latest release directly from GitHub. brew output: %s",
			homebrewUpgradeCmd,
			strings.TrimSpace(string(out)),
		)
	}

	return nil
}

// brewRefusedUpgrade reports whether `brew upgrade` output indicates brew
// declined to install a new version. Brew prints "Warning: <formula> X.Y.Z
// already installed" and exits 0 in that case — exactly the lying-success
// path that #954 surfaced.
func brewRefusedUpgrade(output string) bool {
	return strings.Contains(strings.ToLower(output), "already installed")
}

// displayChangelog fetches and displays changelog between versions
func displayChangelog(currentVersion, latestVersion string) {
	changelog, err := update.FetchChangelog()
	if err != nil {
		fmt.Println("\n  (Could not fetch changelog. See release notes at the URL above.)")
		return
	}

	entries := update.ParseChangelog(changelog)
	changes := update.GetChangesBetweenVersions(entries, currentVersion, latestVersion)

	if len(changes) > 0 {
		fmt.Print(update.FormatChangelogForDisplay(changes))
	}
}

// drainStdin discards any pending input in stdin to prevent garbage from being read
// This is needed before prompts because ANSI escape sequences or user keypresses
// may have buffered during the changelog display
func drainStdin() {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return
	}

	// Use TCIFLUSH via ioctl to flush the terminal input queue
	// This is the proper Unix way to discard pending input
	// TCIFLUSH = 0 (flush input), TCIOFLUSH = 2 (flush both)
	// The syscall is: ioctl(fd, TCFLSH, TCIFLUSH)
	// On macOS/Darwin, TCFLSH = 0x80047410 (from termios.h)
	// On Linux, TCFLSH = 0x540B
	const (
		tcflshDarwin = 0x80047410
		tcflshLinux  = 0x540B
		tciflush     = 0 // flush input queue
	)

	// Try Darwin first, then Linux
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), tcflshDarwin, tciflush)
	if errno != 0 {
		_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), tcflshLinux, tciflush)
	}
}

func printHelp() {
	fmt.Printf("Agent Deck v%s\n", Version)
	fmt.Println("Terminal session manager for AI coding agents")
	fmt.Println()
	fmt.Println("Usage: agent-deck [-p profile] [-g group] [--select id|title] [command]")
	fmt.Println()
	fmt.Println("Global Options:")
	fmt.Println("  -p, --profile <name>   Select a profile (overrides AGENTDECK_PROFILE)")
	fmt.Println("    Commands that open the profile's sessions reject an unknown profile.")
	fmt.Println("    The TUI, web, add, launch, try, conductor setup, group create and")
	fmt.Println("    watcher create make a missing profile and report it on stderr.")
	fmt.Println("    To create one explicitly, run agent-deck profile create <name>.")
	fmt.Println("    When -p differs from a nonempty AGENTDECK_PROFILE, inherited")
	fmt.Println("    AGENTDECK_ACCOUNT, CLAUDE_CONFIG_DIR and CLAUDE_SECURESTORAGE_CONFIG_DIR")
	fmt.Println("    are ignored. Explicit --account still overrides the selected profile.")
	fmt.Println("  -g, --group <name>     Launch TUI scoped to a specific group")
	fmt.Println("  --select <id|title>    Launch TUI with cursor on a specific session (all groups stay visible)")
	fmt.Println()
	fmt.Println("Commands:")
	fmt.Println("  (none)           Start the TUI")
	fmt.Println("  add <path>       Add a new session")
	fmt.Println("  launch [path]    Add, start, and optionally send a message in one step")
	fmt.Println("  accounts         List configured named account slots")
	fmt.Println("  harness          Installed harnesses, login and hook state: harness list|status <name> [--json]")
	fmt.Println("  limits           Claude 5h/7d and Codex weekly usage per account [--json] ([macapp] plugins)")
	fmt.Println("  doctor           Check accounts and runtime health")
	fmt.Println("  health           Runtime health snapshots and budgets [--json] [--since 1h]")
	fmt.Println("  perf             Operation timings vs targets (record with AGENTDECK_TIMINGS=1) [--json] [--since 24h]")
	fmt.Println("  try <name>       Quick experiment (create/find dated folder + session)")
	fmt.Println("  list, ls         List all sessions")
	fmt.Println("  remove, rm       Remove a session")
	fmt.Println("  rename, mv       Rename a session")
	fmt.Println("  status           Show session status summary")
	fmt.Println("  session          Manage session lifecycle")
	fmt.Println("  switch <query>   Show a session in the Mac app (or attach here) by id, title or part of one [--json]")
	fmt.Println("  todo <op>        The owner's to-do list: add, list, done, undo, remove [--json] (docs/todos.md)")
	fmt.Println("  open <file|url>  Show a page in the Mac app Browser panel [--session <id|title>]")
	fmt.Println("  ask <kind>       Ask the owner for a secret, choice or text in a dialog (docs/ask.md)")
	fmt.Println("  browser <op>     Drive the session's Mac app Browser: open, tabs, close, click, type, read, shot")
	fmt.Println("  file bundle      Export a page folder as a size-capped tar [--session <id>]")
	fmt.Println("  file read        Print a file under [web] file_link_roots [--json]")
	fmt.Println("  file roots       List [web] file_link_roots [--json]")
	fmt.Println("  fleet            Detect and recover from a fleet-wide session death")
	fmt.Println("  autostart        Manage opt-in, once-per-boot session autostart")
	fmt.Println("  mcp              Manage MCP servers")
	fmt.Println("  skill            Manage project skills")
	fmt.Println("  secret           Store API keys for sessions (env = { KEY = \"secret:NAME\" })")
	fmt.Println("  codex-hooks      Manage Codex notify hook integration")
	fmt.Println("  gemini-hooks     Manage Gemini hook integration")
	fmt.Println("  hermes-hooks     Manage Hermes Agent hook integration")
	fmt.Println("  cursor-hooks     Manage Cursor Agent CLI hook integration")
	fmt.Println("  tmux-hooks       Manage the window policy hook on the tmux server")
	fmt.Println("  pi-hooks         Manage pi (pi-coding-agent) hook integration")
	fmt.Println("  deepseek         Inspect the DeepSeek Harness (dsh) integration")
	fmt.Println("  kimi-hooks       Manage Kimi Code hook integration")
	fmt.Println("  group            Manage groups")
	fmt.Println("  worktree, wt     Manage git worktrees")
	fmt.Println("  usage            Show remaining provider subscription quota")
	fmt.Println("  recall           Search every Claude conversation on this machine (docs/recall.md)")
	fmt.Println("  web              Start TUI with web UI server running alongside")
	fmt.Println("  connect          Connect an assistant bot (Hermes, Claude, ChatGPT, Telegram...) with a scoped token")
	fmt.Println("  needs-me         Sessions waiting for you, all profiles + remotes [--json] (docs/voice.md)")
	fmt.Println("  voice            Voice desk: voice do \"<sentence>\" [--json], voice state [--json] (docs/voice-desk.md)")
	fmt.Println("  remote           Manage remote agent-deck instances")
	fmt.Println("  provider         List and test sandbox providers (remote add --provider)")
	fmt.Println("  conductor        Manage conductor meta-agent orchestration")
	fmt.Println("  triggers         What wakes each session: jobs, heartbeats, channels (docs/triggers.md)")
	fmt.Println("  orders           Standing orders: cheap checks that wake a conductor only on change (docs/orders.md)")
	fmt.Println("  agents           List adopted agents, grouped by machine")
	fmt.Println("  agent            Adopt and inspect agent definitions")
	fmt.Println("  telegram-doctor  Audit channel-owning sessions for telegram drops (#1138)")
	fmt.Println("  profile          Manage profiles")
	fmt.Println("  update           Check for and install updates")
	fmt.Println("  inbox            Read completion records: inbox [drain|peek|stats|export] [<id>|self] [--json]")
	fmt.Println("  msg              Read the comms ledger: msg read|peek|ack|export|stats [--json]")
	fmt.Println("  events           Follow, publish and count events: events follow|stats|publish [--jsonl]")
	fmt.Println("  feedback         File a bug or idea, rate this version, see your reports: feedback bug|idea|mine|fixed")
	fmt.Println("  costs            Spend per session and day: costs summary [--json]")
	fmt.Println("  discover         Untracked tmux sessions and recent Claude/Codex/... conversations to import (read-only) [--json]")
	fmt.Println("  stats            Every session at a glance: status, tokens, cost, limits, security, errors [<view>] [--json]")
	fmt.Println("  hooks            Manage Claude Code hook integration: hooks install|uninstall|status [--json]")
	fmt.Println("  whats-new        What changed since the version you last saw, your fixed reports first")
	fmt.Println("  telemetry        Opt-in anonymous usage reports: status|enable|disable|preview|show-last|reset-id (see TELEMETRY.md)")
	fmt.Println("  debug-dump       Dump debug ring buffer to file for sharing")
	fmt.Println("  migrate-paths    Copy legacy ~/.agent-deck files into XDG paths and pin the XDG data root")
	fmt.Println("  uninstall        Uninstall Agent Deck")
	fmt.Println("  version          Show version")
	fmt.Println("  help             Show this help")
	fmt.Println("  completion       Print a shell completion script (bash, zsh, fish)")
	fmt.Println()
	fmt.Println("Session Commands:")
	fmt.Println("  session send <id> <msg>   Send a message to a session (--wait, --no-wait, --json, --queue)")
	fmt.Println("  session start <id>        Start a session's tmux process")
	fmt.Println("  session stop <id>         Stop session process")
	fmt.Println("  session restart <id>      Restart session (reload MCPs)")
	fmt.Println("  session fork <id>         Fork Claude or Pi session with context")
	fmt.Println("  session attach <id>       Attach to session interactively")
	fmt.Println("  session show [id]         Show session details")
	fmt.Println("  session viewers [id]      Who is viewing a session (attached terminals)")
	fmt.Println("  session context [id]      Show what is loaded into every turn, and what you can remove")
	fmt.Println()
	fmt.Println("Fleet Recovery Commands:")
	fmt.Println("  fleet status              Report sessions whose panes are gone (read-only)")
	fmt.Println("  fleet recover             Plan a sequential recovery sweep (add --yes to run it)")
	fmt.Println()
	fmt.Println("MCP Commands:")
	fmt.Println("  mcp list                  List available MCPs from config.toml")
	fmt.Println("  mcp attached [id]         Show MCPs attached to a session")
	fmt.Println("  mcp attach <id> <mcp>     Attach MCP to session")
	fmt.Println("  mcp detach <id> <mcp>     Detach MCP from session")
	fmt.Println()
	fmt.Println("Skill Commands:")
	fmt.Println("  skill list                List discoverable skills")
	fmt.Println("  skill attached [id]       Show skills attached to a session")
	fmt.Println("  skill attach <id> <name>  Attach skill to session project")
	fmt.Println("  skill detach <id> <name>  Detach skill from session project")
	fmt.Println("  skill source list         List global skill sources")
	fmt.Println()
	fmt.Println("Codex Hook Commands:")
	fmt.Println("  codex-hooks install       Install or upgrade Codex notify hook")
	fmt.Println("  codex-hooks uninstall     Remove Codex notify hook")
	fmt.Println("  codex-hooks status        Show Codex hook install status")
	fmt.Println("  gemini-hooks install      Install Gemini hooks")
	fmt.Println("  gemini-hooks uninstall    Remove Gemini hooks")
	fmt.Println("  gemini-hooks status       Show Gemini hooks install status")
	fmt.Println("  hermes-hooks install      Install Hermes Agent hooks")
	fmt.Println("  hermes-hooks uninstall    Remove Hermes Agent hooks")
	fmt.Println("  hermes-hooks status       Show Hermes hooks install status")
	fmt.Println("  cursor-hooks install      Install Cursor hooks")
	fmt.Println("  cursor-hooks uninstall    Remove Cursor hooks")
	fmt.Println("  cursor-hooks status       Show Cursor hooks install status")
	fmt.Println("  tmux-hooks install        Install or refresh the tmux window policy hook")
	fmt.Println("  tmux-hooks uninstall      Remove the tmux window policy hook (only if agent-deck's)")
	fmt.Println("  tmux-hooks status         Show whether the tmux hook slot is agent-deck's")
	fmt.Println("  pi-hooks install          Install or upgrade the pi extension")
	fmt.Println("  pi-hooks uninstall        Remove the pi extension")
	fmt.Println("  pi-hooks status           Show pi extension, pi version and wake socket status")
	fmt.Println("  deepseek status           Show resolved dsh binary, DSH_HOME, profile")
	fmt.Println("  deepseek profiles         List profiles under $DSH_HOME/profiles")
	fmt.Println("  deepseek sessions [path]  List dsh sessions recorded for a workspace")
	fmt.Println("  kimi-hooks install        Install Kimi Code hooks")
	fmt.Println("  kimi-hooks uninstall      Remove Kimi Code hooks")
	fmt.Println("  kimi-hooks status         Show Kimi Code hooks install status")
	fmt.Println()
	fmt.Println("Group Commands:")
	fmt.Println("  group list                List all groups")
	fmt.Println("  group create <name>       Create a new group")
	fmt.Println("  group delete <name>       Delete a group")
	fmt.Println("  group move <id> <group>   Move session to group")
	fmt.Println()
	fmt.Println("Conductor Commands:")
	fmt.Println("  conductor setup           Set up conductor (Telegram bridge + sessions)")
	fmt.Println("  conductor teardown        Stop conductor and remove bridge daemon")
	fmt.Println("  conductor status          Show conductor health across profiles")
	fmt.Println("  conductor list            List configured conductors")
	fmt.Println()
	fmt.Println("Remote Commands:")
	fmt.Println("  remote add <name> <user@host>             Register a remote agent-deck instance")
	fmt.Println("    --agent-deck-path <path>                Path to agent-deck binary on remote (default: agent-deck)")
	fmt.Println("    --profile <name>                        Remote profile to use (default: default)")
	fmt.Println("  remote add --provider <name> [--name x]   Create a provider sandbox and register it")
	fmt.Println("  remote remove, rm <name>                  Remove a remote")
	fmt.Println("  remote pause <name>                       Pause remote polling and automatic updates")
	fmt.Println("  remote resume <name>                      Resume remote polling and automatic updates")
	fmt.Println("  remote destroy <name> [--yes] [--force]   Stop a sandbox remote's sessions and destroy it")
	fmt.Println("  remote list, ls [--json]                  List configured remotes")
	fmt.Println("  remote sessions [name] [--json]           Show sessions on remote(s)")
	fmt.Println("  remote attach <name> <session>            Attach to a remote session")
	fmt.Println("  remote rename <name> <session> <title>    Rename a remote session")
	fmt.Println("  remote update [name]                      Install/upgrade agent-deck on remote(s)")
	fmt.Println("  provider list [--json]                    List sandbox providers and whether they answer")
	fmt.Println("  provider test <name> [--create]           Check a provider (create round trip with --create)")
	fmt.Println("  launch --provider <name> [--name x] <path> [flags]  Create a sandbox remote and launch there")
	fmt.Println()
	fmt.Println("Worktree Commands:")
	fmt.Println("  worktree list             List worktrees with session associations")
	fmt.Println("  worktree info <session>   Show worktree info for a session")
	fmt.Println("  worktree cleanup          Find and remove orphaned worktrees/sessions")
	fmt.Println()
	fmt.Println("Config Commands:")
	fmt.Println("  config show --effective [path] [--json]   Show merged [worktree] settings and their source")
	fmt.Println("                                             (built-in default / global / dir-local file)")
	fmt.Println()
	fmt.Println("Profile Commands:")
	fmt.Println("  profile list              List all profiles")
	fmt.Println("  profile create <name>     Create a new profile")
	fmt.Println("  profile delete <name>     Delete a profile (--yes skips the prompt)")
	fmt.Println("  profile default [name]    Show or set default profile")
	fmt.Println()
	fmt.Println("Examples:")
	fmt.Println("  agent-deck                            # Start TUI with default profile")
	fmt.Println("  agent-deck -p work                    # Start TUI with 'work' profile")
	fmt.Println("  agent-deck add .                      # Add current directory")
	fmt.Println("  agent-deck add -t \"My App\" -g dev .   # With title and group")
	fmt.Println("  agent-deck session start my-project   # Start a session")
	fmt.Println("  agent-deck session show               # Show current session (in tmux)")
	fmt.Println("  agent-deck session context my-project # What is loaded into every turn, ranked by cost")
	fmt.Println("  agent-deck mcp list --json            # List MCPs as JSON")
	fmt.Println("  agent-deck mcp attach my-app exa      # Attach MCP to session")
	fmt.Println("  agent-deck skill attach my-app react  # Attach skill to project")
	fmt.Println("  agent-deck group move my-app work     # Move session to group")
	fmt.Println("  agent-deck web                        # TUI + web server on 127.0.0.1:8420")
	fmt.Println("  agent-deck web --listen 127.0.0.1:9000  # TUI + web on a custom loopback port")
	fmt.Println("  agent-deck web --read-only            # TUI + web in read-only mode")
	fmt.Println("  agent-deck web --token-file FILE      # auth token (REQUIRED to bind a non-loopback address)")
	fmt.Println("  agent-deck web --help                 # Show web command flags")
	fmt.Println()
	fmt.Println("Shell Completion:")
	fmt.Println("  agent-deck completion bash             # Print bash completion script")
	fmt.Println("  agent-deck completion zsh              # Print zsh completion script")
	fmt.Println("  agent-deck completion fish             # Print fish completion script")
	fmt.Println()
	fmt.Println("Environment Variables:")
	fmt.Println("  AGENTDECK_PROFILE    Default profile to use")
	fmt.Println("  AGENTDECK_COLOR      Color mode: truecolor, 256, 16, none")
	fmt.Println()
	fmt.Println("Configuration:")
	if configPath, err := session.GetUserConfigPath(); err == nil {
		fmt.Printf("  Config file: %s\n", configPath)
	} else {
		fmt.Println("  Config file: $XDG_CONFIG_HOME/agent-deck/config.toml (default ~/.config/agent-deck/config.toml)")
	}
	fmt.Println("  Since v1.9.49 config lives under the XDG base dirs, not ~/.agent-deck.")
	fmt.Println("  Run 'agent-deck migrate-paths' to copy legacy ~/.agent-deck files across.")
	fmt.Println()
	fmt.Println("Keyboard shortcuts (in TUI):")
	fmt.Println("  n          New session")
	fmt.Println("  g          New group")
	fmt.Println("  Enter      Attach to session (with [ui].embedded_terminal = true: focus the embedded terminal pane)")
	fmt.Println("  m          MCP Manager")
	fmt.Println("  s          Skills Manager")
	fmt.Println("  C          Inspect context (what is loaded into every turn)")
	fmt.Println("  M          Move session to group")
	fmt.Println("  r          Rename session/group")
	fmt.Println("  R          Restart session")
	fmt.Println("  d          Delete session/group")
	fmt.Println("  S          Settings")
	fmt.Println("  /          Search")
	fmt.Println("  Ctrl+Q     Detach from session")
	fmt.Println("  q          Quit")
}

// suggestCommand maps a plausible-but-wrong first word onto the command that
// does what the user was reaching for. It exists because the names people guess
// are not always the names a command tree grew: everything below was an actual
// first guess at `session context`.
func suggestCommand(arg string) string {
	switch strings.ToLower(strings.TrimSpace(arg)) {
	case "context", "ctx", "inspect", "tokens", "usage":
		return "agent-deck session context [id]"
	case "sessions":
		return "agent-deck list"
	case "start", "stop", "restart", "fork", "attach", "show":
		return "agent-deck session " + strings.ToLower(arg) + " <id>"
	case "mcps":
		return "agent-deck mcp list"
	case "skills":
		return "agent-deck skill list"
	case "groups":
		return "agent-deck group list"
	default:
		return ""
	}
}

// mergeFlags returns the non-empty value, preferring the first
func mergeFlags(long, short string) string {
	if long != "" {
		return long
	}
	return short
}

// truncate shortens a string to max display columns with ellipsis
func truncate(s string, max int) string {
	return truncateWidth(s, max)
}

// detectTool determines the tool type from a command string.
//
// Thin wrapper over the unified tool registry (issue #1258). The detection
// heuristics that used to live in the switch below — including the "open-code"
// alias for opencode and the whitespace-token match for short names like "pi" —
// now live as per-entry data in internal/session/builtins.go and are applied by
// Registry.Match(). Kept as a one-liner so existing callers don't churn.
func detectTool(cmd string) string {
	return session.MatchTool(cmd)
}

// handleUninstall removes agent-deck from the system
func handleDebugDump() {
	cacheDir, err := ensureEffectiveCacheDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: cannot determine agent-deck cache dir: %v\n", err)
		exitCLI(1)
	}

	// Initialize logging just enough to populate the ring buffer from the log file
	logging.Init(logging.Config{
		Debug:  true,
		LogDir: cacheDir,
		Level:  "debug",
	})
	defer logging.Shutdown()

	dumpPath := filepath.Join(cacheDir, fmt.Sprintf("debug-dump-%d.jsonl", time.Now().Unix()))
	if err := logging.DumpRingBuffer(dumpPath); err != nil {
		fmt.Fprintf(os.Stderr, "Error: failed to dump ring buffer: %v\n", err)
		exitCLI(1)
	}

	// Also check if the debug.log file exists and report its path
	debugLogPath := filepath.Join(cacheDir, "debug.log")
	if info, statErr := os.Stat(debugLogPath); statErr == nil {
		fmt.Printf("Debug log: %s (%.1f MB)\n", debugLogPath, float64(info.Size())/(1024*1024))
	}
	fmt.Printf("Ring buffer dumped to: %s\n", dumpPath)
	fmt.Println("Share this file when reporting lag or stuck issues.")
}

func handleUninstall(args []string) {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	keepData := fs.Bool("keep-data", false, "Keep XDG config/data/cache locations and legacy ~/.agent-deck/")
	keepTmuxConfig := fs.Bool("keep-tmux-config", false, "Keep tmux configuration")
	dryRun := fs.Bool("dry-run", false, "Show what would be removed without removing")
	yes := fs.Bool("y", false, "Skip confirmation prompts")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck uninstall [options]")
		fmt.Println()
		fmt.Println("Uninstall Agent Deck from your system.")
		fmt.Println()
		fmt.Println("Options:")
		fmt.Println("  --dry-run           Show what would be removed without removing")
		fmt.Println("  --keep-data         Keep XDG config/data/cache locations and legacy ~/.agent-deck/")
		fmt.Println("  --keep-tmux-config  Keep tmux configuration")
		fmt.Println("  -y                  Skip confirmation prompts")
		fmt.Println()
		fmt.Println("Examples:")
		fmt.Println("  agent-deck uninstall              # Interactive uninstall")
		fmt.Println("  agent-deck uninstall --dry-run    # Preview what would be removed")
		fmt.Println("  agent-deck uninstall --keep-data  # Remove binary only, keep sessions")
		fmt.Println("  agent-deck uninstall -y           # Uninstall without prompts")
	}

	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}

	fmt.Println("╔════════════════════════════════════════╗")
	fmt.Println("║       Agent Deck Uninstaller           ║")
	fmt.Println("╚════════════════════════════════════════╝")
	fmt.Println()

	if *dryRun {
		fmt.Println("DRY RUN MODE - Nothing will be removed")
		fmt.Println()
	}

	// Resolve the home directory up front. Every path the uninstaller collects,
	// backs up, and removes (binaries, tmux config, legacy data dir) is rooted
	// here. If resolution fails or yields an empty string, those paths degrade
	// to cwd-relative junk (e.g. ".tmux.conf") and we could back up / delete the
	// wrong files. Abort before touching anything.
	homeDir, err := os.UserHomeDir()
	if err != nil || homeDir == "" {
		fmt.Fprintln(os.Stderr, "Error: cannot resolve home directory; refusing to uninstall with invalid paths")
		if err != nil {
			fmt.Fprintf(os.Stderr, "       %v\n", err)
		}
		exitCLI(1)
	}

	var foundItems []uninstallFoundItem

	// Check for Homebrew installation
	homebrewInstalled := false
	if _, err := exec.LookPath("brew"); err == nil {
		cmd := exec.Command("brew", "list", "agent-deck")
		if cmd.Run() == nil {
			homebrewInstalled = true
			foundItems = append(foundItems, uninstallFoundItem{"homebrew", "", "Homebrew package: agent-deck"})
			fmt.Println("Found: Homebrew installation")
		}
	}

	// Check common binary locations
	binaryLocations := []string{
		filepath.Join(homeDir, ".local", "bin", "agent-deck"),
		"/usr/local/bin/agent-deck",
		filepath.Join(homeDir, "bin", "agent-deck"),
	}

	for _, loc := range binaryLocations {
		info, err := os.Lstat(loc)
		if err != nil {
			continue
		}

		if info.Mode()&os.ModeSymlink != 0 {
			target, _ := os.Readlink(loc)
			foundItems = append(
				foundItems,
				uninstallFoundItem{"binary-symlink", loc, fmt.Sprintf("Binary (symlink) → %s", target)},
			)
			fmt.Printf("Found: Binary (symlink) at %s\n", loc)
			fmt.Printf("       → %s\n", target)
		} else {
			foundItems = append(foundItems, uninstallFoundItem{"binary", loc, "Binary"})
			fmt.Printf("Found: Binary at %s\n", loc)
		}
	}

	foundItems = append(foundItems, collectUninstallDataLocations()...)

	// Check for tmux config
	tmuxConf := filepath.Join(homeDir, ".tmux.conf")
	if data, err := os.ReadFile(tmuxConf); err == nil {
		if strings.Contains(string(data), "# agent-deck configuration") {
			foundItems = append(foundItems, uninstallFoundItem{"tmux", tmuxConf, "tmux configuration block"})
			fmt.Println("Found: tmux configuration in ~/.tmux.conf")
		}
	}

	fmt.Println()

	// Nothing found?
	if len(foundItems) == 0 {
		fmt.Println("Agent Deck does not appear to be installed.")
		fmt.Println()
		fmt.Println("Checked locations:")
		for _, loc := range binaryLocations {
			fmt.Printf("  - %s\n", loc)
		}
		// List every data-location an uninstall would remove (XDG
		// config/data/cache + legacy), resolved from the same source as the
		// real removal so XDG-only installs are accurately represented. Dedupe
		// in case XDG resolution falls back onto the legacy dir.
		seenChecked := make(map[string]struct{})
		for _, c := range uninstallDataCandidates() {
			cleanPath := filepath.Clean(c.path)
			if _, ok := seenChecked[cleanPath]; ok {
				continue
			}
			seenChecked[cleanPath] = struct{}{}
			fmt.Printf("  - %s (%s)\n", cleanPath, strings.ToLower(c.label))
		}
		fmt.Printf("  - %s (for agent-deck config)\n", tmuxConf)
		return
	}

	// Summary of what will be removed
	fmt.Println("The following will be removed:")
	fmt.Println()

	for _, item := range foundItems {
		switch item.itemType {
		case "homebrew":
			fmt.Println("  • Homebrew package: agent-deck")
		case "binary", "binary-symlink":
			fmt.Printf("  • Binary: %s\n", item.path)
		case "config":
			if *keepData {
				fmt.Printf("  ○ Config directory: %s (keeping)\n", item.path)
			} else {
				fmt.Printf("  • Config directory: %s\n", item.path)
			}
		case "data":
			if *keepData {
				fmt.Printf("  ○ Data directory: %s (keeping)\n", item.path)
			} else {
				fmt.Printf("  • Data directory: %s\n", item.path)
				fmt.Println("    Including: sessions, logs, runtime state")
			}
		case "cache":
			if *keepData {
				fmt.Printf("  ○ Cache directory: %s (keeping)\n", item.path)
			} else {
				fmt.Printf("  • Cache directory: %s\n", item.path)
			}
		case "legacy":
			if *keepData {
				fmt.Printf("  ○ Legacy directory: %s (keeping)\n", item.path)
			} else {
				fmt.Printf("  • Legacy directory: %s\n", item.path)
				fmt.Println("    Including: pre-XDG sessions, config, logs, cache")
			}
		case "tmux":
			if *keepTmuxConfig {
				fmt.Println("  ○ tmux config: ~/.tmux.conf (keeping)")
			} else {
				fmt.Println("  • tmux config block in ~/.tmux.conf")
			}
		}
	}

	fmt.Println()

	// Confirm unless -y flag
	if !*yes && !*dryRun {
		fmt.Print("Proceed with uninstall? [y/N] ")
		var response string
		_, _ = fmt.Scanln(&response)
		if strings.ToLower(response) != "y" {
			fmt.Println("Uninstall cancelled.")
			return
		}
		fmt.Println()
	}

	// Dry run stops here
	if *dryRun {
		fmt.Println("Dry run complete. No changes made.")
		return
	}

	// Record this invocation now: recording after the data locations are
	// removed below would recreate the telemetry dir.
	finishCLITelemetry(0)

	// Opt-in telemetry: the one synchronous send, only with consent.
	maybeSendUninstallTelemetry(os.Stdin, os.Stdout, !*yes)

	fmt.Println("Uninstalling...")
	fmt.Println()

	// Track the current binary path for self-deletion at the end
	currentBinary, _ := os.Executable()
	currentBinary, _ = filepath.EvalSymlinks(currentBinary)

	// 1. Homebrew
	if homebrewInstalled {
		fmt.Println("Removing Homebrew package...")
		cmd := exec.Command("brew", "uninstall", "agent-deck")
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			fmt.Printf("Warning: failed to uninstall via Homebrew: %v\n", err)
		} else {
			fmt.Println("✓ Homebrew package removed")
		}
	}

	// 2. Binary files
	for _, item := range foundItems {
		if item.itemType != "binary" && item.itemType != "binary-symlink" {
			continue
		}

		fmt.Printf("Removing binary at %s...\n", item.path)

		// Resolve symlink to check if it points to current binary
		realPath, _ := filepath.EvalSymlinks(item.path)

		// Check if we need sudo
		dir := filepath.Dir(item.path)
		testFile := filepath.Join(dir, ".agent-deck-write-test")
		if f, err := os.Create(testFile); err != nil {
			// Need elevated permissions
			fmt.Printf("Requires sudo to remove %s\n", item.path)
			// #nosec G204 -- item.path comes from the local uninstall scan
			// (binary install paths), not external input. Fixed "sudo rm -f"
			// args are hardcoded.
			cmd := exec.Command("sudo", "rm", "-f", item.path)
			cmd.Stdout = os.Stdout
			cmd.Stderr = os.Stderr
			if err := cmd.Run(); err != nil {
				fmt.Printf("Warning: failed to remove %s: %v\n", item.path, err)
			} else {
				fmt.Printf("✓ Binary removed: %s\n", item.path)
			}
		} else {
			f.Close()
			os.Remove(testFile)

			// Skip if this is our own binary (delete last)
			if realPath == currentBinary {
				continue
			}

			if err := os.Remove(item.path); err != nil {
				fmt.Printf("Warning: failed to remove %s: %v\n", item.path, err)
			} else {
				fmt.Printf("✓ Binary removed: %s\n", item.path)
			}
		}
	}

	// 3. tmux config
	if !*keepTmuxConfig {
		for _, item := range foundItems {
			if item.itemType != "tmux" {
				continue
			}

			fmt.Println("Removing tmux configuration...")

			data, err := os.ReadFile(tmuxConf)
			if err != nil {
				fmt.Printf("Warning: failed to read tmux config: %v\n", err)
				continue
			}

			// Create backup
			backupPath := tmuxConf + ".bak.agentdeck-uninstall"
			if err := os.WriteFile(backupPath, data, 0o644); err != nil {
				fmt.Printf("Warning: failed to create backup: %v\n", err)
			}

			// Remove the agent-deck config block
			content := string(data)
			startMarker := "# agent-deck configuration"
			endMarker := "# End agent-deck configuration"

			startIdx := strings.Index(content, startMarker)
			endIdx := strings.Index(content, endMarker)

			if startIdx != -1 && endIdx != -1 {
				// Include the end marker line in removal
				endIdx += len(endMarker)
				// Also remove trailing newline
				if endIdx < len(content) && content[endIdx] == '\n' {
					endIdx++
				}

				newContent := content[:startIdx] + content[endIdx:]
				// Clean up multiple blank lines
				for strings.Contains(newContent, "\n\n\n") {
					newContent = strings.ReplaceAll(newContent, "\n\n\n", "\n\n")
				}
				newContent = strings.TrimRight(newContent, "\n") + "\n"

				if err := os.WriteFile(tmuxConf, []byte(newContent), 0o644); err != nil {
					fmt.Printf("Warning: failed to update tmux config: %v\n", err)
				} else {
					fmt.Printf("✓ tmux configuration removed (backup: %s)\n", backupPath)
				}
			}
		}
	}

	// 4. XDG and legacy data locations
	if !*keepData {
		// Data-safety (Blocker 1, 2026-06-04 incident): back up EVERY data
		// location that will be deleted (XDG config + data + cache + legacy),
		// not just legacy ~/.agent-deck. Refuse to delete an un-backed-up XDG
		// location.
		backupCreated := false
		if !*yes {
			fmt.Print("Create a backup of ALL data locations (XDG config/data/cache + legacy) before removing them? [Y/n] ")
			var response string
			_, _ = fmt.Scanln(&response)
			if strings.ToLower(response) != "n" {
				fmt.Println("Creating backup of all data locations...")
				backupFile, err := backupUninstallDataLocations(foundItems, homeDir)
				if err != nil {
					// Backup failed: do NOT delete data we couldn't archive.
					fmt.Printf("✗ Backup failed: %v\n", err)
					fmt.Println("Refusing to delete data locations without a backup.")
					fmt.Println("Re-run with --keep-data to preserve data, or -y to skip backup and delete anyway.")
					return
				}
				if backupFile != "" {
					fmt.Printf("✓ Backup created: %s\n", backupFile)
					backupCreated = true
				} else {
					fmt.Println("No real data found to back up (only symlinks/empty locations).")
				}
			} else {
				// User explicitly declined the backup. Confirm they accept the
				// irreversible deletion of every listed data location.
				fmt.Print("Skip backup and permanently delete all listed data locations? [y/N] ")
				var confirm string
				_, _ = fmt.Scanln(&confirm)
				if strings.ToLower(confirm) != "y" {
					fmt.Println("Aborted. Data locations preserved.")
					return
				}
			}
		}
		_ = backupCreated

		for _, item := range foundItems {
			if !isUninstallDataLocation(item.itemType) {
				continue
			}

			fmt.Printf("Removing %s...\n", item.path)
			if err := removeUninstallLocation(item.path); err != nil {
				fmt.Printf("Warning: failed to remove %s: %v\n", item.path, err)
			} else {
				fmt.Printf("✓ Removed: %s\n", item.path)
			}
		}
	}

	fmt.Println()
	fmt.Println("╔════════════════════════════════════════╗")
	fmt.Println("║     Uninstall complete!                ║")
	fmt.Println("╚════════════════════════════════════════╝")
	fmt.Println()

	if *keepData {
		fmt.Println("Note: XDG config/data/cache locations and legacy ~/.agent-deck/ were preserved.")
		fmt.Println("      Remove them manually with trash after reviewing their contents.")
	}

	if *keepTmuxConfig {
		fmt.Println("Note: tmux config preserved in ~/.tmux.conf")
		fmt.Println("      Remove the '# agent-deck configuration' block manually if desired")
	}

	fmt.Println()
	fmt.Println("Thank you for using Agent Deck!")
	fmt.Println("Feedback: https://github.com/asheshgoplani/agent-deck/issues")
}

// isNestedSession returns true if we're running inside an agent-deck managed tmux session.
// Uses GetCurrentSessionID() which checks if the current tmux session name matches agentdeck_*.
func isNestedSession() bool {
	return GetCurrentSessionID() != ""
}

// isOuterTmuxWithoutOptIn reports true when the user is launching the
// interactive TUI from inside a NON-agentdeck tmux session without the
// AGENT_DECK_ALLOW_OUTER_TMUX=1 opt-in. See issue #560: nesting the TUI
// inside an outer tmux leads to confusing detach semantics (Ctrl+Q returns
// to the outer tmux, not a clean shell). The guard fires only on the TUI
// path — CLI subcommands remain usable inside tmux.
func isOuterTmuxWithoutOptIn() bool {
	if os.Getenv("TMUX") == "" {
		return false
	}
	if isNestedSession() {
		return false
	}
	if os.Getenv("AGENT_DECK_ALLOW_OUTER_TMUX") == "1" {
		return false
	}
	return true
}

// ensureTmuxInPathOrExitTUI is ensureTmuxInPathOrExit for the TUI: the same
// exit, printed as the quick check page (check_text.go) a new user would
// otherwise see inside the TUI. CLI subcommands keep the short error.
func ensureTmuxInPathOrExitTUI() {
	if err := ensureTmuxInPath(); err != nil {
		telemetry.ErrorOccurred(telemetry.AreaTmux, telemetry.KindTmuxMissing, "")
		fmt.Fprint(os.Stderr, tmuxMissingCheckText(runtime.GOOS, Version, os.Getenv("PATH")))
		exitCLI(1)
	}
}

func ensureTmuxInPathOrExit() {
	if err := ensureTmuxInPath(); err != nil {
		telemetry.ErrorOccurred(telemetry.AreaTmux, telemetry.KindTmuxMissing, "")
		fmt.Fprintln(os.Stderr, "Error: tmux not found")
		fmt.Fprintln(os.Stderr, "")
		fmt.Fprintln(os.Stderr, "Agent Deck requires tmux. Install with:")
		switch runtime.GOOS {
		case "darwin":
			fmt.Fprintln(os.Stderr, "  brew install tmux")
		case "linux":
			fmt.Fprintln(os.Stderr, "  sudo apt install tmux    # Debian/Ubuntu")
			fmt.Fprintln(os.Stderr, "  sudo dnf install tmux    # Fedora/RHEL")
			fmt.Fprintln(os.Stderr, "  sudo pacman -S tmux      # Arch")
		default:
			fmt.Fprintln(os.Stderr, "  See: https://github.com/tmux/tmux/wiki/Installing")
		}
		fmt.Fprintf(os.Stderr, "\nSearched PATH: %s\n", os.Getenv("PATH"))
		exitCLI(1)
	}
}

// ensureTmuxInPath checks that tmux is reachable. If exec.LookPath fails
// (common when the Go binary inherits a minimal PATH from a desktop launcher,
// systemd unit, or non-login shell), it probes well-known installation
// directories. When tmux is found via fallback, the containing directory is
// appended to PATH so every subsequent exec.Command("tmux", …) succeeds
// without reordering resolution for anything that already resolved — see
// resolveTmuxPATH for why the direction matters.
func ensureTmuxInPath() error {
	ensureTmuxOnPath()
	if _, err := exec.LookPath("tmux"); err != nil {
		return fmt.Errorf("tmux not found in PATH or common locations")
	}
	return nil
}

// formatSize formats bytes into human-readable size
func formatSize(bytes int64) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	div, exp := int64(unit), 0
	for n := bytes / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(bytes)/float64(div), "KMGTPE"[exp])
}
