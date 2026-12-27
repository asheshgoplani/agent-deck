package tmux

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/logging"
)

type envCacheEntry struct {
	value string
	// found distinguishes a cached value from a cached miss. Issue #1728: the
	// cache stored only successes, so every Claude-compatible session WITHOUT
	// the variable in its tmux env forked `tmux show-environment` on every
	// metadata sync — down to a 500ms cadence while the session ID is unbound,
	// which is exactly the always-miss case. With ~60 sessions that was the
	// larger half of a sustained 150-350% CPU subprocess storm.
	found bool
	time  time.Time
	// young marks an entry stored in the first envYoungWindow after this
	// Session first cached anything (a fresh Session after a storage reload).
	// A value read that soon can predate another process's SetField, which
	// commits the db first and writes the pane env after, so it keeps the
	// short TTL instead of the 5 min host-owned one.
	young bool
}

// ReconnectSession creates a Session object for an existing tmux session
// This is used when loading sessions from storage - it properly initializes
// all fields needed for status detection to work correctly
//
// Note: This runs immediate configuration (ConfigureStatusBar).
// For lazy loading during TUI startup, use ReconnectSessionLazy instead.
func ReconnectSession(tmuxName, displayName, workDir, command string) *Session {
	sess := &Session{
		Name:                  tmuxName,
		DisplayName:           displayName,
		WorkDir:               workDir,
		Command:               command,
		Created:               time.Now(), // Approximate - we don't persist this
		startupAt:             time.Time{},
		lastStableStatus:      "waiting",
		toolDetectExpiry:      30 * time.Second,
		injectStatusLine:      true,  // Default: inject status bar
		mouse:                 true,  // Default: mouse on (#730 opt-out)
		terminalChromeEnabled: false, // Default: opt-in (set true via [terminal].iterm_badge)
		configured:            false, // Will be set to true after configuration
		// stateTracker and promptDetector will be created lazily on first status check
	}

	// Configure existing sessions
	if sess.Exists() {
		sess.ConfigureStatusBar()
		sess.ConfigureTerminalTitle()
		sess.configured = true
	}

	return sess
}

// ReconnectSessionLazy creates a Session object without running any tmux configuration.
// PERFORMANCE: This is used during TUI startup to avoid subprocess overhead.
// Non-essential configuration (EnableMouseMode, ConfigureStatusBar)
// is deferred until first user interaction via EnsureConfigured().
//
// Use this for bulk session loading where immediate configuration is not needed.
// For sessions that need immediate configuration, use ReconnectSession.
func ReconnectSessionLazy(tmuxName, displayName, workDir, command string, previousStatus string) *Session {
	sess := &Session{
		Name:                  tmuxName,
		DisplayName:           displayName,
		WorkDir:               workDir,
		Command:               command,
		Created:               time.Now(), // Approximate - we don't persist this
		startupAt:             time.Time{},
		lastStableStatus:      "waiting",
		toolDetectExpiry:      30 * time.Second,
		injectStatusLine:      true,  // Default: inject status bar
		mouse:                 true,  // Default: mouse on (#730 opt-out)
		terminalChromeEnabled: false, // Default: opt-in (set true via [terminal].iterm_badge)
		configured:            false, // Explicitly mark as not configured
	}

	// Restore state tracker based on previous status (without running tmux commands)
	switch previousStatus {
	case "error":
		// Generic persisted errors must remain recoverable from the pane's
		// current content.
		sess.lastStableStatus = "error"

	case "idle":
		sess.stateTracker = &StateTracker{
			lastHash:       "",
			lastChangeTime: time.Now().Add(-10 * time.Second),
			acknowledged:   true,
		}
		sess.lastStableStatus = "idle"

	case "waiting", "active":
		sess.stateTracker = &StateTracker{
			lastHash:       "",
			lastChangeTime: time.Now().Add(-10 * time.Second),
			acknowledged:   false,
		}
		sess.lastStableStatus = "waiting"

	default:
		sess.lastStableStatus = "waiting"
	}

	return sess
}

// EnsureConfigured runs deferred tmux configuration if not already done.
// PERFORMANCE: This should be called before attaching to a session or when
// the session needs full functionality (e.g., status bar, mouse mode).
//
// Safe to call multiple times: the deferred configuration runs once; every
// call then brings the theme options in line with the current config
// (RefreshTheme), so a theme key removed or changed by hand reaches a live
// session on its next use instead of only after a restart (QA-1). Does nothing
// if the session doesn't exist yet.
// Thread-safe via mutex protection.
func (s *Session) EnsureConfigured() {
	configured, setup := s.ensureConfiguredOnce()
	if !configured {
		return
	}
	// Outside s.mu: IsConfigured (UI tick) must not wait on a theme write.
	if err := s.RefreshTheme(); err != nil {
		statusLog.Warn("theme_refresh_failed",
			slog.String("session", s.DisplayName),
			slog.String("error", err.Error()),
		)
	} else if setup != nil {
		s.themeMu.Lock()
		if s.themeApplied {
			setup.themeKey = s.appliedThemeKey
			setup.live = s.liveSetup()
		}
		s.themeMu.Unlock()
		if setup.live != "" {
			s.mu.Lock()
			s.setup = setup
			s.mu.Unlock()
		}
	}
}

// A snapshot describes a successful lazy setup, including the desired inputs
// that can change even when the live tmux options have not.
type setupSnapshot struct {
	live, themeKey                 string
	title                          []string
	overrides                      map[string]string
	mouse, status, indic, indicSet bool
}

// InheritSetup carries only a candidate, even across consecutive reloads.
// Never trust a stored name alone: tmux can reuse it for another session.
func (s *Session) InheritSetup(prev *Session) {
	if prev == nil || prev == s || prev.SocketName != s.SocketName {
		return
	}
	prev.mu.Lock()
	setup := prev.setup
	prev.mu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.configured {
		s.setup = setup
	}
}

// liveSetup reads the exact active target and the options touched by lazy
// setup in one bounded client. Compare tmux's own serialization, including
// array indices and unset options. Leave unrelated options like status-left out.
func (s *Session) liveSetup() string {
	name := s.TmuxName()
	target := "=" + name + ":"
	args := []string{"display-message", "-p", "-t", target, tmuxFmt("#{pid}", "#{start_time}",
		"#{session_id}", "#{window_id}", "#{pane_id}", "#{pane_pid}", "#{session_name}")}
	for _, key := range []string{"status", "status-style", "status-left-length", "status-right", "status-right-length",
		"@agentdeck_project_name", "@agentdeck_display_name", "@agentdeck_group_path", "set-titles", "set-titles-string",
		"mouse", "allow-passthrough", "window-style", "window-active-style"} {
		args = append(args, ";", "show-options", "-Aq", "-t", target, key)
	}
	for _, key := range []string{"set-clipboard", "escape-time", "extended-keys", "extended-keys-format", "terminal-features", "codepoint-widths"} {
		args = append(args, ";", "show-options", "-sq", key)
	}
	probe := beginServerProbe(s.SocketName)
	out, err := s.runBoundedOutput(args...)
	live := string(out)
	identity, options, ok := strings.Cut(live, "\n")
	if err != nil || !ok || options == "" || !strings.HasSuffix(options, "\n") {
		return ""
	}
	fields := strings.SplitN(identity, tmuxFieldSep, 7)
	if len(fields) != 7 || fields[6] != name || slices.Contains(fields[:6], "") {
		return ""
	}
	probe.recordServerPIDFromFrameKeys(fields[:1]) // server_pid_record.go
	return live
}

// Called under mu. Restore the theme record only after both the requested
// setup and the live target match, so RefreshTheme keeps its normal fast path.
func (s *Session) reuseSetup() bool {
	old := s.setup
	if old == nil || old.mouse != s.mouse || old.status != s.injectStatusLine ||
		old.indic != s.indicZeroWidthMarks || old.indicSet != s.indicZeroWidthMarksSet ||
		!maps.Equal(old.overrides, s.OptionOverrides) || !slices.Equal(old.title, s.buildTerminalTitleArgs()) {
		return false
	}
	s.themeMu.Lock()
	defer s.themeMu.Unlock()
	if old.themeKey != strings.Join(s.themeArgs(s.resolveTheme(), true), "\x00") || old.live != s.liveSetup() {
		return false
	}
	s.appliedThemeKey, s.themeApplied = old.themeKey, true
	return true
}

// ensureConfiguredOnce reports whether the session exists and returns a new
// snapshot to complete after the theme write, only for a successful full setup.
func (s *Session) ensureConfiguredOnce() (bool, *setupSnapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.configured || s.reuseSetup() {
		s.configured = true
		return true, nil
	}
	s.setup = nil
	if !s.Exists() {
		return false, nil
	}

	barErr := s.configureStatusBar()
	title, titleErr := s.configureTerminalTitle()
	complete, _ := s.enableMouseMode()

	s.configured = true
	statusLog.Debug("lazy_config_completed", slog.String("session", s.DisplayName))
	if barErr != nil || titleErr != nil || !complete {
		return true, nil
	}
	return true, &setupSnapshot{
		title: title, overrides: maps.Clone(s.OptionOverrides),
		mouse: s.mouse, status: s.injectStatusLine,
		indic: s.indicZeroWidthMarks, indicSet: s.indicZeroWidthMarksSet,
	}
}

// IsConfigured returns whether the session has been fully configured.
// Used for debugging and testing.
func (s *Session) IsConfigured() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.configured
}

// KillSessionsWithEnvValue kills agentdeck tmux sessions that have the given
// environment variable set to the given value, excluding the session named
// `excludeName`. This prevents duplicate tmux sessions running the same Claude
// conversation (#596).
//
// Profiles can share one tmux server, so a session stamped with a different
// AGENTDECK_PROFILE than the kept session is never killed, whatever id it
// carries (#3270). An unstamped (legacy) duplicate is still killed.
func KillSessionsWithEnvValue(envKey, envValue, excludeName string) {
	if envValue == "" {
		return
	}

	socket := DefaultSocketName()
	keeperProfile := ""
	if excludeName != "" {
		// Reading the whole table tells a missing key from a failed probe.
		if v, err := runBoundedOutput(socket, "show-environment", "-t", "="+excludeName); err == nil {
			keeperProfile = sessionEnvironmentValue(string(v), "AGENTDECK_PROFILE")
		}
	}
	// Bounded — see tmuxPollTimeout.
	out, err := runBoundedOutput(socket, "list-sessions", "-F", "#{session_name}")
	if err != nil {
		return
	}

	killed := false
	defer func() {
		if killed {
			noteSessionStateChanged(socket)
		}
	}()
	for _, name := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if name == "" || name == excludeName {
			continue
		}
		if !strings.HasPrefix(name, SessionPrefix) {
			continue
		}
		val, err := runBoundedOutput(socket, "show-environment", "-t", name, envKey)
		if err != nil {
			continue
		}
		// Output format: "KEY=value\n"
		line := strings.TrimSpace(string(val))
		if idx := strings.IndexByte(line, '='); idx >= 0 {
			if line[idx+1:] == envValue {
				if owner := candidateProfile(socket, name); owner != "" && owner != keeperProfile {
					continue
				}
				statusLog.Warn("killing_duplicate_session",
					slog.String("session", logging.SanitizeValue(name)),
					slog.String("env_key", logging.SanitizeValue(envKey)),
					slog.String("env_value", logging.SanitizeValue(envValue)),
					slog.String("kept", logging.SanitizeValue(excludeName)))
				// Bounded — see tmuxMutationTimeout. Best-effort already (error
				// discarded), so a timeout changes nothing but the wait.
				if runBoundedMutation(socket, "kill-session", "-t", name) == nil {
					forgetKilledSession(socket, name)
				}
				killed = true
			}
		}
	}
}

// candidateProfile returns the AGENTDECK_PROFILE stamped on a session, or ""
// when it has none. A failed read returns a sentinel no profile can equal, so
// an unverifiable session is kept rather than killed.
func candidateProfile(socket, name string) string {
	out, err := runBoundedOutput(socket, "show-environment", "-t", "="+name)
	if err != nil {
		return "\x00unverified"
	}
	return sessionEnvironmentValue(string(out), "AGENTDECK_PROFILE")
}

// SetEnvironment sets an environment variable for this tmux session
func (s *Session) SetEnvironment(key, value string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := s.tmuxCmdContext(ctx, "set-environment", "-t", s.Name, key, value)
	// CombinedOutput (not Run) so tmux stderr is folded into the error. A bare
	// "exit status 1" is useless for diagnosing a wedged server (#1579): the
	// real cause ("no server running on ...", "can't find session") lives on
	// stderr, which Run() discards.
	out, err := commandCombinedOutput(cmd)
	if err == nil {
		// Invalidate cache entry so next GetEnvironment sees the new value
		s.envCacheMu.Lock()
		if s.envCache != nil {
			delete(s.envCache, key)
		}
		s.envCacheMu.Unlock()
		return nil
	}
	if trimmed := strings.TrimSpace(string(out)); trimmed != "" {
		return fmt.Errorf("%w: %s", err, trimmed)
	}
	return err
}

// UnsetEnvironment removes an environment variable from this tmux session's
// environment table (`set-environment -u`), so it is no longer inherited by
// panes/processes tmux spawns afterward. Used to clear a stale value set by
// a previous SetEnvironment call once the condition that set it no longer
// applies (#1822 F7) — e.g. CLAUDE_CONFIG_DIR after a session's tool changes
// away from Claude or its account override is removed. Without this, a
// stale value would survive in the tmux session env and be inherited by any
// later respawn, silently pointing a differently-configured pane at the
// wrong account.
func (s *Session) UnsetEnvironment(key string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := s.tmuxCmdContext(ctx, "set-environment", "-u", "-t", s.Name, key)
	out, err := commandCombinedOutput(cmd)
	if err == nil {
		s.envCacheMu.Lock()
		if s.envCache != nil {
			delete(s.envCache, key)
		}
		s.envCacheMu.Unlock()
		return nil
	}
	if trimmed := strings.TrimSpace(string(out)); trimmed != "" {
		return fmt.Errorf("%w: %s", err, trimmed)
	}
	return err
}

// ReadEnvironment reads a fresh session environment without the per-session
// cache. Reading the whole environment distinguishes a missing key (empty,
// nil) from a failed probe; ownership discovery must not guess after failure.
func (s *Session) ReadEnvironment(key string) (string, error) {
	output, err := s.readSessionEnvironment(s.TmuxName())
	return sessionEnvironmentValue(output, key), err
}

// ReadAgentDeckIdentity reads the owner and instance ID from one live tmux
// environment snapshot.
func (s *Session) ReadAgentDeckIdentity() (profile, id string, err error) {
	output, err := s.readSessionEnvironment("=" + s.TmuxName())
	return sessionEnvironmentValue(output, "AGENTDECK_PROFILE"), sessionEnvironmentValue(output, "AGENTDECK_INSTANCE_ID"), err
}

func (s *Session) readSessionEnvironment(target string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	output, err := commandOutput(s.tmuxCmdContext(ctx, "show-environment", "-t", target))
	if err != nil {
		return "", err
	}
	return string(output), nil
}

func sessionEnvironmentValue(output, key string) string {
	prefix := key + "="
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(line, prefix) {
			return strings.TrimPrefix(line, prefix)
		}
	}
	return ""
}

// GetEnvironment gets an environment variable from this tmux session.
// Uses a cache (30s for hits, 5 min for hits of hostOwnedEnvKeys, 5s for
// misses — issues #1728, #3657) to avoid spawning
// tmux show-environment subprocesses on every poll cycle. Call
// InvalidateEnvCache() after SetEnvironment to clear.
func (s *Session) GetEnvironment(key string) (string, error) {
	// Check cache first. Misses are cached too: an absent variable is the
	// steady state for every session whose ID never binds via tmux env, and
	// un-cached misses re-fork show-environment on every status pass (#1728).
	s.envCacheMu.RLock()
	if s.envCache != nil {
		if entry, ok := s.envCache[key]; ok {
			if time.Since(entry.time) < envEntryTTL(key, entry) {
				s.envCacheMu.RUnlock()
				if !entry.found {
					return "", fmt.Errorf("variable not found: %s", key)
				}
				return entry.value, nil
			}
		}
	}
	s.envCacheMu.RUnlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := s.tmuxCmdContext(ctx, "show-environment", "-t", s.TmuxName(), key)
	output, err := commandOutput(cmd)
	if err != nil {
		s.storeEnvCacheEntry(key, envCacheEntry{time: time.Now()})
		return "", fmt.Errorf("variable not found or session doesn't exist: %s", key)
	}
	// Output format: "KEY=value\n"
	line := strings.TrimSpace(string(output))
	prefix := key + "="
	if strings.HasPrefix(line, prefix) {
		value := strings.TrimPrefix(line, prefix)
		s.storeEnvCacheEntry(key, envCacheEntry{value: value, found: true, time: time.Now()})
		return value, nil
	}
	s.storeEnvCacheEntry(key, envCacheEntry{time: time.Now()})
	return "", fmt.Errorf("variable not found: %s", key)
}

func (s *Session) storeEnvCacheEntry(key string, entry envCacheEntry) {
	s.envCacheMu.Lock()
	if s.envCache == nil {
		s.envCache = make(map[string]envCacheEntry)
	}
	if s.envCacheSince.IsZero() {
		s.envCacheSince = entry.time
	}
	entry.young = entry.time.Sub(s.envCacheSince) < envYoungWindow
	s.envCache[key] = entry
	s.envCacheMu.Unlock()
}

// InvalidateEnvCache clears the environment variable cache for this session.
// Should be called after SetEnvironment to ensure fresh reads.
func (s *Session) InvalidateEnvCache() {
	s.envCacheMu.Lock()
	s.envCache = nil
	s.envCacheSince = time.Time{}
	s.envCacheMu.Unlock()
}
