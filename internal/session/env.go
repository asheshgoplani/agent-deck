package session

import (
	"fmt"
	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/childenv"
	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// buildEnvSourceCommand builds shell commands to source .env files before the main command.
// Returns empty string if no env files or theme vars are configured.
// Order of sourcing (later overrides earlier):
//  1. Theme environment (COLORFGBG) for terminal-aware tools
//     1b. Conductor channel state dir (<PLUGIN>_STATE_DIR) when unconfigured
//  2. Global [shell].env_files (in order)
//  3. [shell].init_script (for direnv, nvm, etc.)
//  4. Tool-specific env_file ([claude].env_file, [gemini].env_file, [tools.X].env_file)
//  5. Per-group / per-conductor inline env ([groups.X.claude].env, [conductors.X.claude].env)
//  6. Inline env vars from [tools.X].env
//  7. Conductor-specific env from meta.json (highest priority, overrides tool env)
//  8. One-shot restart overrides (`session restart --env`)
//  9. Strip TELEGRAM_STATE_DIR (v1.7.40, S8)
//  10. AGENTDECK_IDENTITY_FILE export (identity injection)
//
// Note: This does NOT handle [shell].launch_shell wrapping — that happens at the
// prepareCommand layer (instance.go) after env sourcing, so the shell startup
// files run first and THEN the env files/init_script are sourced inline.
//
// The result is one && chain: when a step fails, nothing after it runs. That
// is right only for a builder whose own command is joined to it (a failing
// setup step then stops the launch). A builder that goes on after a ";" uses
// buildUngatedEnvSourceCommand.
func (i *Instance) buildEnvSourceCommand() string {
	return i.envSourceCommandFor(i.preludeShell(false))
}

// buildUngatedEnvSourceCommand is buildEnvSourceCommand for a builder whose
// command starts the agent even when the prelude stopped early (Claude,
// Antigravity, crush and a custom tool with session capture). There a
// failing user step (env file, init_script) must not take agent-deck's own
// steps down with it, or the agent runs with whatever the tmux server's
// environment holds: every step after the user's own runs regardless. Without
// a user step the text is the same as buildEnvSourceCommand's.
func (i *Instance) buildUngatedEnvSourceCommand() string {
	return i.envSourceCommandFor(i.preludeShell(true))
}

// envSourceCommandFor records its result in i.envPrelude, so wrapExitToShell can
// tell an exec in init_script from the agent's launcher (issue #3767).
func (i *Instance) envSourceCommandFor(sh preludeShell) string {
	i.envPrelude = i.envSourcePrelude(sh)
	return i.envPrelude
}

func (i *Instance) envSourcePrelude(sh preludeShell) string {
	// sources is everything up to and including the user's own steps; own is
	// what agent-deck applies after them.
	var sources, own []string
	// userSteps is set once a step runs the user's own code, which can fail.
	userSteps := false

	// 1. Theme environment (COLORFGBG) so tools like Codex detect light/dark theme.
	// Set early so env files or init scripts can override if needed.
	// For sandboxed sessions, COLORFGBG is injected via docker exec environment
	// forwarding (collectDockerEnvVars) instead of inline shell export. Inline
	// export uses a semicolon-containing value (e.g. "15;0") that becomes fragile
	// under nested bash -c quoting chains used by sandbox command wrappers.
	if !i.IsSandboxed() {
		if themeExport := themeEnvExport(); themeExport != "" {
			sources = append(sources, themeExport)
		}
	}

	config, cfgErr := LoadUserConfig()
	if cfgErr != nil {
		// A broken config.toml degrades EVERY per-group / per-conductor /
		// global tool override to defaults, and the parse error is
		// discarded at most call sites — historically "my env_file stopped
		// injecting" with zero diagnostics. Surface it in the pane (the
		// spawn still proceeds on defaults) and in the debug log.
		sessionLog.Warn("user config load failed at spawn; config.toml overrides inactive",
			slog.String("session", i.Title),
			slog.String("error", cfgErr.Error()))
		sources = append(sources, paneWarning("config.toml error — overrides inactive: "+cfgErr.Error()))
	}
	secrets := &secretResolver{}
	// Loaders of secret env layers (offloadEnvExportsSplit). They go in
	// front of every other source, so a secret launch env file is read and
	// deleted before any layer can stop the && chain or end the shell.
	var secretLoads []string
	addEnvLayer := func(kind string, e envExports) {
		userSteps = userSteps || e.file != ""
		load, apply := i.offloadEnvExportsSplit(kind, e.render(sh), sh)
		if load != "" {
			secretLoads = append(secretLoads, load)
		}
		if apply != "" {
			own = append(own, apply)
		}
	}
	if config == nil {
		if restartEnv := buildEnvMapExports("restart env", i.restartEnv, secrets); !restartEnv.empty() {
			addEnvLayer(launchEnvKindRestart, restartEnv)
		} else {
			pruneLaunchEnvKind(i.ID, launchEnvKindRestart)
		}
		own = append(own, i.ownEnvSteps(sh)...)
		return sh.join(secretLoads, sources, own, userSteps)
	}

	ignoreMissing := config.Shell.GetIgnoreMissingEnvFiles()

	// 1b. Conductor channel state (conductor_channel_state.go): point a
	//     conductor's channel plugin at conductor/<name>/<plugin> when no
	//     state-dir variable is configured, so the bot token follows the
	//     conductor across accounts. First, so any configured source below
	//     still overrides it, and an inherited value does not.
	if channelEnv := i.conductorChannelStateEnv(config); channelEnv != "" {
		sources = append(sources, channelEnv)
	}

	// 2. Global env_files from [shell] section
	for _, envFile := range config.Shell.EnvFiles {
		resolved := resolvePath(envFile, i.ProjectPath)
		if warning := i.untrustedProjectEnvFile(envFile, resolved); warning != "" {
			sources = append(sources, warning)
			continue
		}
		userSteps = true
		sources = append(sources, sh.sourceFile(resolved, ignoreMissing, true))
	}

	// 3. Shell init script (direnv, nvm, pyenv, etc.)
	if config.Shell.InitScript != "" {
		userSteps = true
		script := config.Shell.InitScript
		if isFilePath(script) {
			resolved := ExpandPath(script)
			sources = append(sources, sh.sourceFile(resolved, ignoreMissing, true))
		} else {
			// Inline command (e.g., 'eval "$(direnv hook bash)"')
			sources = append(sources, script)
		}
	}

	// 4. Tool-specific env_file
	toolEnvFile := i.getToolEnvFile()
	if warning := i.untrustedProjectEnvFile(toolEnvFile, resolvePath(toolEnvFile, i.ProjectPath)); toolEnvFile != "" && warning != "" {
		sources = append(sources, warning)
		toolEnvFile = ""
	}
	if toolEnvFile != "" {
		resolved := resolvePath(toolEnvFile, i.ProjectPath)
		// CodeQL go/path-injection (uncontrolled data in path expression):
		// env_file is operator config and an env-var value can flow through
		// os.ExpandEnv (resolvePath → ExpandPath) into the os.Stat path sink.
		// statEnvFileProbe owns the stat behind a fail-closed, boundary-aware
		// guard with a canonical traversal barrier colocated at the sink, so
		// the taint flow is broken before any stat runs. The probe is purely a
		// proactive "configured-but-missing" diagnostic; the file is sourced
		// regardless via buildSourceCmd below (whose `[ -f ]` guard covers a
		// genuinely missing file), so an env_file the operator deliberately
		// placed outside the probe roots skips the probe but is still sourced —
		// no feature is lost.
		toolEnvFileWarned := false
		if probedPath, exists, probed := statEnvFileProbe(resolved, i.ProjectPath); probed && !exists {
			// An explicitly configured env_file that is absent at spawn is a
			// misconfiguration, not a soft default — a quiet skip is exactly
			// how a typo'd env_file stanza goes unnoticed. Warn in the pane
			// and the debug log (the source step below then does not warn
			// a second time); the
			// ignore_missing_env_files=false hard-fail path is unchanged.
			sessionLog.Warn("configured env_file missing at spawn",
				slog.String("session", i.Title),
				slog.String("tool", i.Tool),
				slog.String("env_file", probedPath))
			if ignoreMissing {
				sources = append(sources, paneWarning("env_file not found: "+probedPath))
				toolEnvFileWarned = true
			}
		}
		userSteps = true
		sources = append(sources, sh.sourceFile(resolved, ignoreMissing, !toolEnvFileWarned))
	}

	// 5. Per-group / per-conductor inline env for claude sessions
	//    ([groups.X.claude].env / [conductors.X.claude].env). Exported AFTER
	//    the env_file source (step 4) so an inline key deterministically
	//    wins over the same key from the file; the conductor map is applied
	//    over the group map (CFG-08 precedence: conductor > group). Same
	//    tool gate as the claude branch of getToolEnvFile. Uses
	//    instInvokesClaudeBinary (not a bare i.Tool == "claude" check) so a
	//    Tool=="shell" claude-subcommand-passthrough instance (#1800/#1821)
	//    gets the same group/conductor claude env a direct claude session
	//    would.
	if instInvokesClaudeBinary(i) {
		if claudeEnv := i.claudeInlineEnvExports(config, secrets); !claudeEnv.empty() {
			addEnvLayer(launchEnvKindClaude, claudeEnv)
		}
	}

	// 6. Inline env vars from [tools.X].env
	if inlineEnv := i.toolInlineEnvExports(secrets); !inlineEnv.empty() {
		addEnvLayer(launchEnvKindTool, inlineEnv)
	}

	// 7. Conductor-specific env (highest priority, overrides tool env)
	if conductorEnv := i.conductorEnvExportsFor(sh, ignoreMissing, secrets); !conductorEnv.empty() {
		addEnvLayer(launchEnvKindConductor, conductorEnv)
	}

	// 8. Explicit restart overrides are applied after every configured source,
	//    so the command-line value wins for this replacement process.
	if restartEnv := buildEnvMapExports("restart env", i.restartEnv, secrets); !restartEnv.empty() {
		addEnvLayer(launchEnvKindRestart, restartEnv)
	} else {
		pruneLaunchEnvKind(i.ID, launchEnvKindRestart)
	}

	own = append(own, i.ownEnvSteps(sh)...)
	return sh.join(secretLoads, sources, own, userSteps)
}

// ownEnvSteps returns the last steps of the env prelude: the strips and the
// identity export, which no configured source may undo.
func (i *Instance) ownEnvSteps(sh preludeShell) []string {
	var steps []string
	// 9. S8 (v1.7.40) — strip TELEGRAM_STATE_DIR on every non-channel-owning
	// claude spawn. Fires AFTER all sources and inline env so it wins
	// over any env_file / inline export that set the variable, and
	// runs even when no env_file is in play (covers `agent-deck
	// launch` children outside the conductor's group triangle).
	// Subsumes the narrower issue #680 predicate.
	for _, step := range i.telegramStripSources() {
		steps = append(steps, sh.unset(step))
	}
	// 9b. #2683: never let a pane inherit CLAUDE_JOB_DIR (see
	// claudeJobDirStripExpr).
	if stripExpr := claudeJobDirStripExpr(i); stripExpr != "" {
		steps = append(steps, sh.unset(stripExpr))
	}
	// 10. Identity injection (identity_injection.go): every tool, including
	//     custom commands, gets AGENTDECK_IDENTITY_FILE pointing at the
	//     model-readable session block written for this spawn. Last so no
	//     env_file / inline env can shadow it.
	identityExport := i.identityEnvExport()
	i.remoteIdentityMode = ""
	if i.identityRunsElsewhere() && IsCodexCompatible(i.Tool) && identityExport != "" {
		if identityExport == i.remoteCodexExport() {
			i.remoteIdentityMode = "private"
		} else {
			i.remoteIdentityMode = "inline"
		}
	}
	if identityExport != "" {
		steps = append(steps, identityExport)
	}
	// Keep the deck selected even if a configured env file overrides it.
	if home, ok := agentpaths.HomeOverride(); ok && !i.IsSSH() && !i.IsSandboxed() {
		if sh.fish {
			steps = append(steps, "set -gx AGENT_DECK_HOME "+fishQuote(home))
		} else {
			steps = append(steps, "export AGENT_DECK_HOME="+shellQuote(home))
		}
	}
	return steps
}

// themeEnvExport returns a shell export command for COLORFGBG based on the
// resolved agent-deck theme. This allows terminal-aware tools (Codex, vim, etc.)
// running inside tmux to detect the correct light/dark background.
// Returns empty string if the parent terminal already has COLORFGBG set and
// it matches the resolved theme (avoid unnecessary override).
func themeEnvExport() string {
	theme := ResolveTheme()

	// Determine the COLORFGBG value for the resolved theme.
	// Format: "foreground;background" using terminal color indices.
	// Background >= 8 signals a light terminal to most tools.
	var colorfgbg string
	switch theme {
	case "light":
		colorfgbg = "0;15" // black on white
	default:
		colorfgbg = "15;0" // white on black
	}

	// If the parent terminal already has the matching COLORFGBG, propagate
	// its exact value (it may encode more nuance than our synthetic value).
	if existing := os.Getenv("COLORFGBG"); existing != "" {
		if matchesTheme, ok := colorfgbgMatchesTheme(existing, theme); ok && matchesTheme {
			colorfgbg = existing
		}
	}

	// Quoted: an inherited COLORFGBG is propagated verbatim.
	return "export COLORFGBG=" + shellQuote(colorfgbg)
}

// ThemeColorFGBG returns the COLORFGBG value for the current resolved theme.
// Used by tmux session setup to persist the value via set-environment.
func ThemeColorFGBG() string {
	theme := ResolveTheme()
	if existing := os.Getenv("COLORFGBG"); existing != "" {
		if matchesTheme, ok := colorfgbgMatchesTheme(existing, theme); ok && matchesTheme {
			return existing
		}
	}
	if theme == "light" {
		return "0;15"
	}
	return "15;0"
}

// colorfgbgMatchesTheme checks if a COLORFGBG value matches the given theme.
// Returns (matches, parsedOK). Background index >= 8 is considered light.
func colorfgbgMatchesTheme(colorfgbg, theme string) (bool, bool) {
	idx := strings.LastIndex(colorfgbg, ";")
	if idx < 0 {
		return false, false
	}
	bgStr := colorfgbg[idx+1:]
	var bg int
	if _, err := fmt.Sscanf(bgStr, "%d", &bg); err != nil {
		return false, false
	}
	isLight := bg >= 8
	return (theme == "light") == isLight, true
}

// untrustedProjectEnvFile is the FX-8 env_file rule (LOC-5 part 2): an
// env_file is sourced as shell, so a relative one, which resolves into the
// session's project folder, is only sourced when that folder is trusted under
// folderTrustAllowed (on an existing install auto_trust_folders keeps that
// true). For a skipped file it returns the pane warning to emit instead; ""
// means source it. Absolute and ~ paths are the user's own and unchanged.
func (i *Instance) untrustedProjectEnvFile(configured, resolved string) string {
	if configured == "" || filepath.IsAbs(ExpandPath(configured)) {
		return ""
	}
	if folderTrustAllowed(i, i.ProjectPath) != "" {
		return ""
	}
	folderTrustSkipped("env_file", i, i.ProjectPath)
	return paneWarning(fmt.Sprintf("env_file %s not sourced: it is inside %s, which agent-deck does not trust; add the folder to [security] trusted_folders in config.toml to source it", resolved, i.ProjectPath))
}

// paneWarning returns a shell command that prints an agent-deck warning to
// the pane's stderr. It always exits 0 so it can sit in the `&&` source
// chain without blocking the spawn — loud, not fatal. Newlines are
// flattened so a multi-line TOML parse error stays one pane line.
func paneWarning(msg string) string {
	msg = strings.ReplaceAll(msg, "\n", " ")
	escaped := strings.ReplaceAll("agent-deck: warning: "+msg, "'", "'\\''")
	return fmt.Sprintf("echo '%s' >&2", escaped)
}

// buildSourceCmd creates a shell command to source a file.
// If ignoreMissing is true, a missing file is skipped with a one-line
// warning in the pane (see sourceEnvFileCmd).
// The path is single-quoted so $(...), backticks or quotes in it (from
// config, env expansion or the project dir) stay literal.
func buildSourceCmd(path string, ignoreMissing bool) string {
	return sourceEnvFileCmd(path, ignoreMissing, true)
}

// sourceEnvFileCmd is buildSourceCmd. With ignoreMissing a missing file
// never stops the && chain of the env prelude: it is skipped, and every later
// layer (env files, inline env, the unsets, the identity export) is still
// applied. It prints a one-line warning unless warnMissing is false (the
// caller already warned). A file that exists keeps its exit status, as
// before: a sourced env file or init_script that fails still stops the
// chain, so a setup step that is meant to gate the launch still does.
//
// Without ignoreMissing (ignore_missing_env_files = false) it is a plain
// `source`, so a missing file is an error as documented.
func sourceEnvFileCmd(path string, ignoreMissing, warnMissing bool) string {
	return posixSourceFile("source", path, ignoreMissing, warnMissing)
}

// posixSourceFile is sourceEnvFileCmd with the word that sources a file:
// "source", or "." for a shell that has no "source" (preludeShell.dot).
func posixSourceFile(word, path string, ignoreMissing, warnMissing bool) string {
	quoted := shellQuote(path)
	if !ignoreMissing {
		if word == "." {
			// In a POSIX sh "." is a special builtin: a missing file would
			// end the shell instead of failing this step.
			return `{ if [ -f ` + quoted + ` ]; then . ` + quoted + `; else printf 'agent-deck: env file not found: %s\n' ` + quoted + ` >&2; false; fi; }`
		}
		return word + " " + quoted
	}
	missing := ":"
	if warnMissing {
		missing = `printf 'agent-deck: warning: env file not found, skipped: %s\n' ` + quoted + ` >&2`
	}
	return fmt.Sprintf(`{ if [ -f %s ]; then %s %s; else %s; fi; }`, quoted, word, quoted, missing)
}

// resolvePath resolves a user-specified config file path:
//   - Expands environment variables ($HOME, ${VAR}, etc.)
//   - Expands ~ prefix to home directory
//   - Absolute paths are returned as-is
//   - Relative paths are resolved relative to workDir
func resolvePath(path, workDir string) string {
	expanded := ExpandPath(path)
	if filepath.IsAbs(expanded) {
		return filepath.Clean(expanded)
	}
	return filepath.Clean(filepath.Join(workDir, expanded))
}

// statEnvFileProbe is the single os.Stat sink for the "configured-but-missing"
// env_file diagnostic, shared by buildEnvSourceCommand and the `group show
// --resolved` view. It returns:
//
//	probed == false → the path failed validation and was NOT statted; callers
//	                  must not treat the absent stat as "missing" (it was never
//	                  probed). exists is false.
//	probed == true  → the path was validated and statted; exists reports
//	                  whether os.Stat succeeded.
//
// CodeQL go/path-injection (uncontrolled data in path expression): an env-var
// value can flow through os.ExpandEnv (resolvePath → ExpandPath) into a path
// that reaches os.Stat. validateEnvFileForProbe does the genuine, fail-closed
// safety work (absolute-only, home/project containment, symlink-resolved
// re-check), but its containment guard is interprocedural and runtime-rooted —
// not a shape the taint tracker treats as a sanitizer, which is why the prior
// guard-in-a-separate-function fix did not clear the alert. The fix is to
// colocate the canonical traversal barrier (`strings.Contains(clean, "..")`,
// the form CodeQL recognizes) with the os.Stat call in THIS function, so the
// barrier dominates the exact value reaching the sink and breaks the flow.
// filepath.Clean already neutralizes traversal on the absolute paths
// validateEnvFileForProbe admits, so this barrier rejects nothing legitimate;
// it re-states the invariant in a sink-local, tracker-legible form.
func statEnvFileProbe(resolved, projectPath string) (probedPath string, exists, probed bool) {
	clean, ok := validateEnvFileForProbe(resolved, projectPath)
	if !ok {
		return "", false, false
	}
	// Canonical traversal barrier, colocated with the os.Stat sink below.
	if strings.Contains(clean, "..") {
		return "", false, false
	}
	_, statErr := os.Stat(clean)
	return clean, statErr == nil, true
}

// validateEnvFileForProbe is the boundary guard for the os.Stat sink in
// statEnvFileProbe (CodeQL go/path-injection). It returns the cleaned path together
// with ok=true ONLY when the resolved env_file is an absolute path containing no
// traversal segment AND both its lexical string AND its symlink-resolved real
// location sit under a root agent-deck legitimately probes: the operator's home
// directory or the session's own project tree. Any other path (relative,
// traversal-bearing, outside every known root, OR a lexically-contained path
// whose real target escapes via a symlink) returns ok=false so the caller fails
// closed and never stats it.
//
// The two-stage check is deliberate: os.Stat FOLLOWS symlinks, so a lexical-only
// guard is escapable — `env_file = "~/link"` where ~/link → /etc/passwd is
// lexically under $HOME yet probes outside it (this is the exact lexical-vs-
// filesystem containment class caught on the #1429 migrate-dir arc). The second
// stage resolves symlinks as far as the path exists (resolveProbeTarget) and
// re-checks the REAL location against symlink-resolved roots, so a symlinked
// file — or a missing leaf under a symlinked parent dir — is rejected before any
// stat touches it.
//
// This intentionally guards only the proactive existence probe, NOT the sourcing
// of the file — the spawned shell sources whatever path the operator configured
// (buildSourceCmd), so containing the probe costs no functionality while keeping
// uncontrolled config data from reaching the filesystem sink unvalidated. The
// shape (Clean → reject ".." → HasPrefix(root) containment, EvalSymlinks-resolve,
// fail-closed) mirrors ValidateTranscriptPath and resolveCanonical/pathContains
// in conductor_migrate_dir.go.
func validateEnvFileForProbe(resolved, projectPath string) (string, bool) {
	clean := filepath.Clean(resolved)
	// Only fully-resolved absolute paths are eligible; a relative or
	// traversal-bearing path cannot be proven contained, so fail closed.
	if !filepath.IsAbs(clean) {
		return "", false
	}
	if clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) ||
		strings.Contains(clean, string(os.PathSeparator)+".."+string(os.PathSeparator)) ||
		strings.HasSuffix(clean, string(os.PathSeparator)+"..") {
		return "", false
	}

	roots := probeRoots(projectPath)
	if len(roots) == 0 {
		return "", false
	}

	// Stage 1 — lexical containment: the configured path string must sit under
	// a probe root. Cheap reject for the common out-of-root case.
	if !containedUnderAny(clean, roots) {
		return "", false
	}

	// Stage 2 — filesystem containment (the symlink-escape close): resolve
	// symlinks as far as the path exists and verify the REAL target is still
	// under a symlink-resolved root. A lexically-contained path whose real
	// location escapes (symlinked file, or any path component a symlink) is
	// rejected so os.Stat never follows the link outside the root.
	realTarget := resolveProbeTarget(clean)
	realRoots := make([]string, 0, len(roots))
	for _, r := range roots {
		realRoots = append(realRoots, resolveCanonical(r))
	}
	if !containedUnderAny(realTarget, realRoots) {
		return "", false
	}

	return clean, true
}

// probeRoots returns the absolute, cleaned roots agent-deck legitimately probes
// for a configured env_file: the operator's home directory and (when set) the
// session's project tree.
func probeRoots(projectPath string) []string {
	var roots []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if h := filepath.Clean(home); filepath.IsAbs(h) {
			roots = append(roots, h)
		}
	}
	if projectPath != "" {
		if p := filepath.Clean(projectPath); filepath.IsAbs(p) {
			roots = append(roots, p)
		}
	}
	return roots
}

// containedUnderAny reports whether path equals or is nested under any of roots.
// Boundary-aware: uses root+separator so a sibling whose string prefix matches a
// root (e.g. "<home>-sibling") is NOT treated as contained.
func containedUnderAny(path string, roots []string) bool {
	for _, root := range roots {
		if path == root || strings.HasPrefix(path, root+string(os.PathSeparator)) {
			return true
		}
	}
	return false
}

// resolveProbeTarget returns the symlink-resolved real location of an absolute
// path, resolving symlinks on the DEEPEST EXISTING ancestor and re-appending the
// not-yet-existing tail. This is stronger than resolveCanonical (which falls back
// to the wholly-lexical path when the full path does not exist): it catches a
// symlinked parent directory with a missing leaf (e.g. env_file
// "$project/evil/missing.env" where $project/evil → /outside), which a missing
// final component would otherwise leave unresolved and lexically-contained.
func resolveProbeTarget(clean string) string {
	remainder := ""
	cur := clean
	for {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			if remainder == "" {
				return real
			}
			return filepath.Join(real, remainder)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			// Reached the filesystem root with nothing resolvable; the
			// lexical path is the best available real location.
			return clean
		}
		remainder = filepath.Join(filepath.Base(cur), remainder)
		cur = parent
	}
}

// ExpandPath expands environment variables and ~ prefix in a path.
// Use resolvePath when relative paths also need to be resolved against a working directory.
func ExpandPath(path string) string {
	// Step 1: Expand environment variables first.
	// This ensures $HOME/.env becomes /home/user/.env before the tilde
	// check, and handles ${VAR} in any position (including after ~/).
	path = os.ExpandEnv(path)

	// Step 2: Expand tilde prefix to home directory.
	// After env var expansion, any remaining ~ is a genuine tilde.
	if strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return path
		}
		return filepath.Join(home, path[2:])
	}
	if path == "~" {
		home, err := os.UserHomeDir()
		if err != nil {
			return path
		}
		return home
	}

	return path
}

// isFilePath checks if a string looks like a file path (vs inline command).
func isFilePath(s string) bool {
	return strings.HasPrefix(s, "/") ||
		strings.HasPrefix(s, "~/") ||
		strings.HasPrefix(s, "./") ||
		strings.HasPrefix(s, "../") ||
		strings.HasPrefix(s, "~")
}

// toolInlineEnvExports returns the export statements for the inline env vars
// of [tools.X].env. "secret:NAME" entries resolve through res and only ever go
// into a launch file (offloadEnvExports). Empty when the tool has no inline
// env. Keys are sorted; invalid env names are skipped and single quotes in
// values are escaped.
func (i *Instance) toolInlineEnvExports(res *secretResolver) envExports {
	def := GetToolDef(i.Tool)
	if def == nil || len(def.Env) == 0 {
		return envExports{}
	}
	return buildEnvMapExports("tools."+i.Tool+".env", def.Env, res)
}

func (i *Instance) buildRestartEnvPrefix() string {
	exports := buildEnvMapExports("restart env", i.restartEnv, nil)
	if exports.empty() {
		return ""
	}
	return i.offloadEnvExports(launchEnvKindRestart, exports, i.preludeShell(false)) + " && "
}

// claudeInlineEnvExports returns the export statements for the merged
// per-group / per-conductor inline env map ([groups.X.claude].env,
// [conductors.X.claude].env). Merge order (later wins per key): ancestor
// groups root-first → exact group → conductor block. Keys are sorted for
// deterministic output; invalid env names are skipped and single quotes in
// values are escaped — same rules as the conductor meta.json env
// (conductorEnvExports) and [tools.X].env (toolInlineEnvExports).
func (i *Instance) claudeInlineEnvExports(config *UserConfig, res *secretResolver) envExports {
	if config == nil {
		return envExports{}
	}
	merged := config.GetGroupClaudeEnv(i.GroupPath) // freshly allocated; safe to overlay
	if name := conductorNameFromInstance(i); name != "" {
		if conductorEnv := config.GetConductorClaudeEnv(name); len(conductorEnv) > 0 {
			if merged == nil {
				merged = make(map[string]string, len(conductorEnv))
			}
			for k, v := range conductorEnv {
				merged[k] = v
			}
		}
	}
	return buildEnvMapExports("groups/conductors claude env", merged, res)
}

// getToolEnvFile returns the env_file setting for the current tool.
// For Claude sessions, group-specific env_file takes priority over global [claude].env_file.
func (i *Instance) getToolEnvFile() string {
	config, _ := LoadUserConfig()
	if config == nil {
		return ""
	}

	// #1800/#1821: resolve a Tool=="shell" claude/codex subcommand-passthrough
	// instance to its real binary before the switch, so it gets the same
	// env_file resolution a direct claude/codex session gets instead of
	// silently falling through to the "unknown tool" default case below.
	effectiveTool := i.Tool
	switch {
	case instInvokesClaudeBinary(i):
		effectiveTool = "claude"
	case instInvokesCodexBinary(i):
		effectiveTool = "codex"
	}

	switch effectiveTool {
	case "claude":
		// Conductor block wins over group (CFG-08 precedence chain).
		// NOTE: This is separate from conductorEnvExports below which sources
		// conductor meta.json env_file. Both can be set; the TOML path
		// sources here (via buildEnvSourceCommand step 4) and meta.json
		// sources later (step 6 — overrides). CFG-08 layer, not a
		// replacement for the meta.json layer.
		if name := conductorNameFromInstance(i); name != "" {
			if conductorEnv := config.GetConductorClaudeEnvFile(name); conductorEnv != "" {
				return conductorEnv
			}
		}
		if groupEnv := config.GetGroupClaudeEnvFile(i.GroupPath); groupEnv != "" {
			return groupEnv
		}
		return config.Claude.EnvFile
	case "gemini":
		return config.Gemini.EnvFile
	case "opencode":
		return config.OpenCode.EnvFile
	case "codex":
		return config.Codex.EnvFile
	case "copilot":
		return config.Copilot.EnvFile
	case "crush":
		return config.Crush.EnvFile
	case "muse":
		return config.Muse.EnvFile
	case "omp":
		return config.OMP.EnvFile
	case "cursor":
		return config.Cursor.EnvFile
	case "kimi":
		return config.Kimi.EnvFile
	case "hermes":
		if name := conductorNameFromInstance(i); name != "" {
			if conductorEnv := config.GetConductorHermesEnvFile(name); conductorEnv != "" {
				return conductorEnv
			}
		}
		if groupEnv := config.GetGroupHermesEnvFile(i.GroupPath); groupEnv != "" {
			return groupEnv
		}
		return config.Hermes.EnvFile
	case "deepseek":
		if name := conductorNameFromInstance(i); name != "" {
			if conductorEnv := config.GetConductorDeepSeekEnvFile(name); conductorEnv != "" {
				return conductorEnv
			}
		}
		if groupEnv := config.GetGroupDeepSeekEnvFile(i.GroupPath); groupEnv != "" {
			return groupEnv
		}
		return config.DeepSeek.EnvFile
	default:
		// Check custom tools
		if def := GetToolDef(i.Tool); def != nil {
			return def.EnvFile
		}
	}
	return ""
}

// conductorEnvExports returns the export statements for conductor-specific env
// vars. It checks whether this session is a conductor (ResolveConductorName:
// stored name, or a possibly decorated "conductor-<name>" title) and loads env
// and env_file from the conductor's meta.json.
func (i *Instance) conductorEnvExports(ignoreMissing bool, res *secretResolver) envExports {
	sh := preludeShell{}
	return i.conductorEnvExportsFor(sh, ignoreMissing, res).render(sh)
}

func (i *Instance) conductorEnvExportsFor(sh preludeShell, ignoreMissing bool, res *secretResolver) envExports {
	name := i.ResolveConductorName()
	if name == "" {
		return envExports{} // not a conductor session
	}
	meta, err := LoadConductorMeta(name)
	if err != nil {
		sessionLog.Warn("conductor_env_load_failed",
			slog.String("conductor", logging.SanitizeValue(name)),
			slog.String("error", logging.SanitizeValue(err.Error())))
		return envExports{}
	}

	// Conductor env_file, sourced before the inline env.
	var fileSource string
	if meta.EnvFile != "" {
		resolved := resolvePath(meta.EnvFile, i.ProjectPath)
		if warning := i.untrustedProjectEnvFile(meta.EnvFile, resolved); warning != "" {
			fileSource = warning
		} else {
			fileSource = sh.sourceFile(resolved, ignoreMissing, true)
		}
	}

	out := buildEnvMapExports("conductor "+name+" meta.json env", meta.Env, res)
	out.file = fileSource
	return out
}

func joinShell(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + " && " + b
}

// IsValidEnvKey reports whether key is a valid POSIX-style environment
// variable name.
func IsValidEnvKey(key string) bool {
	if key == "" {
		return false
	}
	for i, c := range key {
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c == '_' {
			continue
		}
		if i > 0 && c >= '0' && c <= '9' {
			continue
		}
		return false
	}
	return true
}

// EnvKeyRejectReason says why key is not a valid env name, without quoting
// any part of it, or returns "" for a valid name. A rejected "name" is often a
// whole entry typed or parsed wrongly, or a bare token ('ghp_…', 'AKIA…',
// 'API_KEY sk-…'), and such tokens are made of exactly the identifier
// characters, so no prefix of a rejected name is ever safe to show. Log lines
// and errors about a rejected name carry this reason and the name's length
// only.
func EnvKeyRejectReason(key string) string {
	if key == "" {
		return "empty name"
	}
	if IsValidEnvKey(key) {
		return ""
	}
	if key[0] >= '0' && key[0] <= '9' {
		return "starts with a digit"
	}
	switch {
	case strings.ContainsAny(key, " \t\r\n"):
		return "contains whitespace"
	case strings.Contains(key, "="):
		return "contains '='"
	case strings.Contains(key, "-"):
		return "contains '-'"
	case strings.Contains(key, "."):
		return "contains '.'"
	}
	return "contains a character outside [A-Za-z0-9_]"
}

// telegramEnvVarsToStrip lists every TELEGRAM_* env var that the
// Claude Code telegram plugin reads. #680 / #955 / S8 only stripped
// TELEGRAM_STATE_DIR; #1133 broadens this to include TELEGRAM_BOT_TOKEN
// (and any future plugin var) so a child whose conductor exports the
// token can't re-derive plugin state and spawn a duplicate `bun
// telegram` poller. Order is deterministic for stable shell output.
// The names come from the one list of channel variables, childenv.Channels.
var telegramEnvVarsToStrip = telegramChannel.Known

var telegramChannel, _ = childenv.ChannelOf("TELEGRAM_")

// telegramStateDirStripExpr returns an `unset TELEGRAM_STATE_DIR ...`
// clause for any claude spawn that is NOT a channel-owning telegram
// session. S8 (v1.7.40) broadens issue #680's narrow conductor-pairing
// predicate: every `agent-deck launch` child that doesn't own the
// telegram bot must lose TELEGRAM_*, otherwise it inherits the
// conductor's env, the telegram plugin (enabled globally per the v3
// topology) reads the conductor's .env, and a duplicate bun poller
// races the conductor on the same bot token → Telegram returns 409
// Conflict and messages drop for everyone.
//
// #1133 broadens further: TELEGRAM_BOT_TOKEN is now stripped too (the
// plugin re-derives state from the token alone). An explicit opt-in
// (Instance.InheritTelegramEnv, CLI `--inherit-telegram-env`) preserves
// the full env for the rare case of debugging the poller from a fork.
//
// Fires when ALL hold:
//  1. The spawn actually execs the claude binary — TELEGRAM_* are Claude
//     Code plugin env vars; don't mutate codex / gemini spawns. This is
//     Tool=="claude", OR (#1800/#1821) a Tool=="shell"
//     subcommand-passthrough instance (resolveSessionCommand routes
//     "claude <subcommand> ..." through Tool="shell" to skip agent-deck's
//     own flag injection, but the spawned binary is still claude) — see
//     instInvokesClaudeBinary.
//  2. The instance does not resolve to a conductor (ResolveConductorName).
//     Conductors are the legitimate bot owners even before `Channels` is set.
//  3. No entry in `Channels` carries the `plugin:telegram@` prefix.
//     Explicit per-session telegram opt-in keeps the variables.
//  4. InheritTelegramEnv is false. The #1133 escape hatch.
//
// Returned string is empty when no strip is needed, so callers can
// append it unconditionally to the sources slice. The function name
// retains "StateDir" for backward compatibility with callers in
// instance.go and the existing test surface; the body covers all
// telegram vars.
func telegramStateDirStripExpr(inst *Instance) string {
	if inst == nil {
		return ""
	}
	if !instInvokesClaudeBinary(inst) {
		return ""
	}
	if inst.InheritTelegramEnv {
		return "" // #1133 opt-in — keep the conductor's telegram env
	}
	if conductorNameFromInstance(inst) != "" {
		return "" // conductor session — owns the bot token
	}
	for _, ch := range inst.Channels {
		if strings.HasPrefix(ch, telegramChannelPrefix) {
			return "" // explicit telegram channel owner
		}
	}
	return "unset " + strings.Join(telegramEnvVarsToStrip, " ")
}

// telegramStripSources returns the prelude clauses for step 9: the
// TELEGRAM_* unset (when telegramStateDirStripExpr fires) preceded by a pane
// warning when the session wrapper itself assigns TELEGRAM_STATE_DIR.
//
// The wrapper is deliberately NOT treated as a bot-ownership opt-in: forks
// copy Wrapper (but not Channels), so honouring it would hand every fork of
// such a session a second `bun telegram` poller on the same token — the 409
// race S8/#1133 exists to prevent. Instead the strip still wins, but the
// operator is told why the wrapper's value never reaches the agent rather
// than it vanishing silently. Conductors, telegram channel owners and
// --inherit-telegram-env sessions get no strip and therefore no warning.
func (i *Instance) telegramStripSources() []string {
	stripExpr := telegramStateDirStripExpr(i)
	if stripExpr == "" {
		return nil
	}
	if !i.wrapperSetsTelegramStateDir() {
		return []string{stripExpr}
	}
	sessionLog.Warn("session wrapper TELEGRAM_STATE_DIR stripped for non-owning claude session",
		// The inline ReplaceAll calls are no-ops after SanitizeValue; they are
		// the newline barrier CodeQL go/log-injection recognises at the sink.
		slog.String("session", strings.ReplaceAll(strings.ReplaceAll(logging.SanitizeValue(i.Title), "\n", ""), "\r", "")))
	return []string{
		paneWarning("wrapper TELEGRAM_STATE_DIR is unset for this session (not a conductor or telegram channel owner); use --channel plugin:telegram@... or --inherit-telegram-env"),
		stripExpr,
	}
}

// wrapperSetsTelegramStateDir reports whether the effective session wrapper
// (instance or tool-level) assigns TELEGRAM_STATE_DIR. Same substring test
// as the WRAPPER_DEPRECATED check in telegram_validator.go.
func (i *Instance) wrapperSetsTelegramStateDir() bool {
	wrapper := i.Wrapper
	if wrapper == "" {
		if toolDef := GetToolDef(i.Tool); toolDef != nil {
			wrapper = toolDef.Wrapper
		}
	}
	return strings.Contains(wrapper, "TELEGRAM_STATE_DIR=")
}

// claudeJobDirStripExpr returns `unset CLAUDE_JOB_DIR` for every spawn whose
// hooks go through agent-deck's hook handler (#2683). CLAUDE_JOB_DIR marks a
// Claude Code background job; the hook handler drops hooks that carry it. A
// tmux server started (by an older agent-deck, or by anything else) from
// inside such a job keeps it in its global environment and hands it to every
// pane, which would silently drop every hook on that server. The process-level
// scrub at agent-deck startup and the tmux spawn env (childenv.
// WithoutClaudeJobDir) stop new servers from inheriting it; this clause covers
// a server that already has it.
func claudeJobDirStripExpr(inst *Instance) string {
	if inst == nil {
		return ""
	}
	if !HookStatusTool(inst.Tool) && !instInvokesClaudeBinary(inst) {
		return ""
	}
	return "unset CLAUDE_JOB_DIR"
}

// claudeExecEnvPrefix returns the `env -u VAR ... ` words that go directly in
// front of the Claude binary, or "". It repeats the TELEGRAM_* and
// CLAUDE_JOB_DIR strips of the env prelude at the exec itself, with the same
// predicates and variable lists, so they hold whatever the shell did with the
// prelude. Every builder that starts Claude uses it: fresh start, resume,
// fork, worktree resume and subcommand passthrough. (A custom command is
// arbitrary shell text, so only the prelude covers it.)
func claudeExecEnvPrefix(inst *Instance) string {
	if !instInvokesClaudeBinary(inst) && (inst == nil || !IsClaudeCompatible(inst.Tool)) {
		return ""
	}
	flags := ""
	if telegramStateDirStripExpr(inst) != "" {
		for _, v := range telegramEnvVarsToStrip {
			flags += "-u " + v + " "
		}
	}
	if claudeJobDirStripExpr(inst) != "" {
		flags += "-u CLAUDE_JOB_DIR "
	}
	if flags == "" {
		return ""
	}
	return "env " + flags
}

// instInvokesClaudeBinary reports whether inst spawns the real claude
// binary — either directly (Tool == "claude") or as a Tool=="shell"
// SubcommandPassthrough instance (#1800/#1821: resolveSessionCommand
// routes "claude <subcommand> ..." to Tool="shell", Command=raw,
// SubcommandPassthrough=true, specifically to skip agent-deck's own flag
// injection, but the spawned process is still claude). Those still need the
// TELEGRAM_* strip (#1133/S8) and the same CLAUDE_CONFIG_DIR/account
// routing every other claude spawn gets — see buildShellPassthroughCommand.
//
// Gated on inst.SubcommandPassthrough, not a bare MatchTool(inst.Command)
// re-match against the whole command line: the latter is a substring match
// (toolregistry.go Match()), so it would also fire — and wrongly extend the
// TELEGRAM strip / env_file resolution — for an ordinary, never-#1821-routed
// Tool=="shell" session whose command merely CONTAINS "claude" somewhere in
// the line, e.g. `tail -f ~/.claude/logs/x` (Claude review, PR #1821
// MEDIUM #3, same root cause as HIGH #1). fields[0] (not the whole line) is
// still checked against MatchTool to tell claude-shaped from codex-shaped
// passthrough instances; SubcommandPassthrough alone doesn't distinguish
// the two.
func instInvokesClaudeBinary(inst *Instance) bool {
	if inst == nil {
		return false
	}
	if inst.Tool == "claude" {
		return true
	}
	if inst.Tool != "shell" || !inst.SubcommandPassthrough {
		return false
	}
	fields := strings.Fields(inst.Command)
	return len(fields) > 0 && MatchTool(fields[0]) == "claude"
}

// instInvokesCodexBinary is instInvokesClaudeBinary's codex counterpart:
// reports whether inst spawns the real codex binary, either directly
// (Tool == "codex") or as a Tool=="shell" SubcommandPassthrough instance
// (#1800/#1821, e.g. `-c "codex mcp list"`). Used to extend codex's own
// group/conductor env-file resolution (getToolEnvFile) to a shell-routed
// codex subcommand the same way instInvokesClaudeBinary extends claude's.
// See instInvokesClaudeBinary's doc for why this gates on
// inst.SubcommandPassthrough rather than re-matching the whole command line.
func instInvokesCodexBinary(inst *Instance) bool {
	if inst == nil {
		return false
	}
	if inst.Tool == "codex" {
		return true
	}
	if inst.Tool != "shell" || !inst.SubcommandPassthrough {
		return false
	}
	fields := strings.Fields(inst.Command)
	return len(fields) > 0 && MatchTool(fields[0]) == "codex"
}

// ScrubProcessEnvForChildLaunch removes TELEGRAM_* vars from the
// CURRENT process environment when the given instance represents a
// non-channel-owning claude child. Issue #955: `agent-deck launch`
// invoked from a conductor session inherits the conductor's
// TELEGRAM_STATE_DIR; without this strip the var propagates into the
// tmux server (which inherits the launching process env on first
// `new-session`) and from there into every subprocess in the new
// pane — Bash-tool spawns, fork claudes, restart respawn — even when
// the S8 exec-layer protects the immediate claude binary. Any of
// those descendants can load the Claude Code telegram plugin and
// start a second `bun telegram` poller against the conductor's bot,
// racing the conductor for the Bot API lock (HTTP 409) and silently
// dropping inbound messages.
//
// #1133 broadens the scrub: TELEGRAM_STATE_DIR alone left a hole —
// conductors that also exported TELEGRAM_BOT_TOKEN (the plugin
// re-derives state from the token) still leaked the duplicate poller.
// We now unset every var named in telegramEnvVarsToStrip *and* any
// other TELEGRAM_-prefixed var present in os.Environ. The prefix
// sweep means a future plugin env addition (TELEGRAM_API_HASH etc.)
// is covered without code change here.
//
// Reuses telegramStateDirStripExpr as the single source of truth for
// the strip predicate so this layer can never disagree with the
// shell-level and exec-level layers about which sessions own the
// telegram bot. No-op for conductors, explicit telegram channel
// owners, --inherit-telegram-env opt-ins, and non-claude tools.
func ScrubProcessEnvForChildLaunch(inst *Instance) {
	if !instInvokesClaudeBinary(inst) {
		return
	}
	// Prefix sweep: catch any other TELEGRAM_* var the conductor
	// might have exported but the plugin doesn't strictly require.
	// Keeps the child env minimal so a plugin update can't surprise
	// us with a new poller-spawning var. Another channel's variables go
	// only when one of our sessions or services handed them down: otherwise
	// they are the user's.
	own := childenv.Current()
	leftover := tmux.StartedByAgentDeck()
	for key := range own {
		if c, ok := childenv.ChannelOf(key); ok && !inst.ownsChannel(c) && (c.Name == telegramChannel.Name || leftover && !childenv.SetForThisRun(key)) {
			_ = os.Unsetenv(key)
		}
	}
}
