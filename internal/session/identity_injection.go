// Harness identity injection.
//
// Every session agent-deck spawns already carries its identity in the
// environment (AGENTDECK_INSTANCE_ID, AGENTDECK_TITLE, AGENTDECK_TOOL,
// AGENTDECK_PROFILE, AGENTDECK_ACCOUNT, ...) and can resolve the full
// database record with `agent-deck session current --json`. Those are the
// machine-readable layer. Nothing, however, told the *model* inside the
// harness that it runs under agent-deck, what it is called, who its parent
// is, or that the CLI is available — a codex/pi/gemini session asked "what
// session are you in?" answered UNKNOWN, and a claude session only knew if
// the agent-deck plugin skill happened to be installed.
//
// This file adds the model-readable layer over the existing env/CLI source
// of truth. At every start/restart the session record is rendered into a
// short instruction block (well under 40 lines) and written to an
// agent-deck-owned file under the runtime data dir; the launch command then
// hands that file to the harness through the harness's OWN non-invasive
// mechanism:
//
//	claude  --append-system-prompt-file <file>
//	codex   -c developer_instructions="<block as a TOML basic string>"
//	        (an operator's configured developer_instructions is merged in
//	        first; model_instructions_file would REPLACE the base prompt and
//	        is deliberately not used). Locally, identity_append_file and
//	        instruction-file text stay off the command line by default: the
//	        value carries a line pointing at the 0600 file instead
//	        ([launch] codex_identity_append, codexPointerBlock)
//	pi      --append-system-prompt <file>
//	gemini  --include-directories <dir>   (the dir holds GEMINI.md; loaded
//	        as hierarchical project memory alongside the project's own)
//	opencode OPENCODE_CONFIG_CONTENT={"instructions":["<file>"]} (merged
//	        into the user's config; skipped when the user already sets it)
//	copilot COPILOT_CUSTOM_INSTRUCTIONS_DIRS += <dir holding AGENTS.md>
//	other   AGENTDECK_IDENTITY_FILE=<file> in the environment only (hermes,
//	        cursor, crush: their only knobs replace user config, see
//	        identityToolEnvExports)
//
// Nothing is ever written into the user's project directory (no AGENTS.md /
// CLAUDE.md / GEMINI.md creation or edits). The block is regenerated from
// the Instance on every spawn, so a rename, re-parent or account switch is
// reflected at the next start/restart, never stale.
//
// Opt-out: `[launch] inject_identity = false` in config.toml (global) or
// `agent-deck add|launch --no-identity` (per session, persisted).
//
// SSH and sandboxed (docker) sessions run the harness where the controller's
// file is not visible, so their launch command carries the block itself
// (identityRunsElsewhere): its env prefix decodes the block into a shell
// variable where the harness runs, writes the file there (under the
// remote/container user's $XDG_RUNTIME_DIR, else ~/.local/share) and
// exports AGENTDECK_IDENTITY_FILE to it, so env-only tools get it there too;
// claude and pi/omp get the variable as inline --append-system-prompt text,
// codex today's inline -c override.
// gemini on a remote stays env-only: its folder-trust state there is unknown
// and an untrusted --include-directories dialog would eat the first message.
package session

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unicode/utf8"

	"al.essio.dev/pkg/shellescape"
	"github.com/BurntSushi/toml"
)

// IdentityFileEnv is the environment variable that carries the path of the
// identity file into every spawned session (all tools, including custom
// commands, which have no instruction mechanism of their own).
const IdentityFileEnv = "AGENTDECK_IDENTITY_FILE"

// FanoutHint is the one-line working-style instruction every launched
// session receives in its identity block (primer and full) unless
// `[launch] fanout_hint = false`. The same line is in the agent-deck skill's
// worker prompt conventions and in scripts/launch-subagent.sh, so a worker
// gets it whichever way it was started.
const FanoutHint = "Use a dynamic Workflow (fan-out agents) for every set of independent steps; serial only what must be ordered."

// fanoutHintEnabled reports whether [launch] fanout_hint is on (default).
func fanoutHintEnabled() bool {
	cfg, _ := LoadUserConfig()
	if cfg == nil {
		return true
	}
	return cfg.Launch.GetFanoutHint()
}

// fanoutHintApplies reports whether this session's identity block carries
// FanoutHint: only Claude-family tools (claude and custom tools wrapping it),
// because "dynamic Workflow" is a Claude Code tool. Other harnesses have no
// such tool and could read "fan-out agents" as "launch an agent-deck child
// per step", which compounds at every level.
func (i *Instance) fanoutHintApplies() bool {
	return i != nil && IsClaudeCompatible(i.Tool) && fanoutHintEnabled()
}

const (
	// identityAppendMaxBytes caps [launch] identity_append_file content read
	// into the identity block. Larger files are truncated cleanly at a UTF-8
	// boundary with identityAppendTruncatedNote appended.
	identityAppendMaxBytes      = 8 << 10
	identityAppendTruncatedNote = "[truncated: identity_append_file exceeded 8 KiB limit]\n"
)

var (
	identityAppendWarnedMu sync.Mutex
	identityAppendWarned   = map[string]struct{}{}
)

func identityAppendConfigured() bool {
	cfg, _ := LoadUserConfig()
	return cfg != nil && strings.TrimSpace(cfg.Launch.IdentityAppendFile) != ""
}

func warnIdentityAppendOnce(path, reason string) {
	identityAppendWarnedMu.Lock()
	if _, already := identityAppendWarned[path]; already {
		identityAppendWarnedMu.Unlock()
		return
	}
	identityAppendWarned[path] = struct{}{}
	identityAppendWarnedMu.Unlock()
	sessionLog.Warn("identity_append_file_unreadable",
		slog.String("path", path),
		slog.String("error", reason))
}

func clearIdentityAppendWarned(path string) {
	identityAppendWarnedMu.Lock()
	delete(identityAppendWarned, path)
	identityAppendWarnedMu.Unlock()
}

// trimIncompleteTrailingUTF8 trims an incomplete UTF-8 rune split by a fixed
// byte cap, without hiding genuine invalid UTF-8 bytes earlier in b.
func trimIncompleteTrailingUTF8(b []byte) []byte {
	n := len(b)
	if n == 0 {
		return b
	}
	// Walk back at most utf8.UTFMax-1 continuation bytes (10xxxxxx) to find
	// the leading byte of the trailing sequence.
	start := n - 1
	for start > 0 && n-start < utf8.UTFMax && (b[start]&0xc0) == 0x80 {
		start--
	}
	if !utf8.FullRune(b[start:]) {
		return b[:start]
	}
	return b
}

// expandIdentityAppendPath expands a leading "~" / "~/" prefix and verifies
// that the resulting path is absolute and free of control characters. Relative
// paths and environment-variable references are rejected so the file read never
// depends on the launching process's working directory or ambient environment.
func expandIdentityAppendPath(raw string) (string, error) {
	if strings.ContainsFunc(raw, isInstructionsControlRune) {
		return "", fmt.Errorf("path contains control characters")
	}
	p := raw
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("cannot resolve home directory")
		}
		if p == "~" {
			p = home
		} else {
			p = filepath.Join(home, p[2:])
		}
	}
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("path must be absolute (or start with ~/)")
	}
	return filepath.Clean(p), nil
}

// readIdentityAppendFile reads [launch] identity_append_file from the local
// host (absolute path or ~/... only), enforcing the 8 KiB cap and plain-text
// sanitization. Missing, relative, non-regular, or unreadable files warn once
// per path and return ok=false so launches never fail.
func readIdentityAppendFile() (text, path string, ok bool) {
	cfg, _ := LoadUserConfig()
	if cfg == nil {
		return "", "", false
	}
	raw := strings.TrimSpace(cfg.Launch.IdentityAppendFile)
	if raw == "" {
		return "", "", false
	}
	expanded, err := expandIdentityAppendPath(raw)
	if err != nil {
		warnIdentityAppendOnce(raw, err.Error())
		return "", "", false
	}
	path = expanded
	st, err := os.Stat(path)
	if err != nil {
		warnIdentityAppendOnce(path, instructionsOpenReason(err))
		return "", "", false
	}
	if !st.Mode().IsRegular() {
		warnIdentityAppendOnce(path, "not a regular file")
		return "", "", false
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) // #nosec G304 -- operator-configured absolute local path, read only
	if err != nil {
		warnIdentityAppendOnce(path, instructionsOpenReason(err))
		return "", "", false
	}
	defer f.Close()
	if st, err = f.Stat(); err != nil {
		warnIdentityAppendOnce(path, "cannot stat the file")
		return "", "", false
	}
	if !st.Mode().IsRegular() {
		warnIdentityAppendOnce(path, "not a regular file")
		return "", "", false
	}
	data, err := io.ReadAll(io.LimitReader(f, identityAppendMaxBytes+1))
	if err != nil {
		warnIdentityAppendOnce(path, "read failed")
		return "", "", false
	}
	truncated := len(data) > identityAppendMaxBytes
	if truncated {
		data = trimIncompleteTrailingUTF8(data[:identityAppendMaxBytes])
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		warnIdentityAppendOnce(path, "not UTF-8 text")
		return "", "", false
	}
	clearIdentityAppendWarned(path)
	text = sanitizeInstructionsText(string(data))
	if strings.TrimSpace(text) == "" && !truncated {
		return "", path, false
	}
	if truncated {
		text += identityAppendTruncatedNote
	}
	return text, path, true
}

func identityAppendText() string {
	text, _, ok := readIdentityAppendFile()
	if !ok {
		return ""
	}
	return text
}

// fitIdentityAppendForBudget appends identity_append_file content onto base
// while respecting inline launch budgets (SSH, sandbox, local Codex). When the
// full file would push base + append over the inline cap, the appended text is
// trimmed cleanly at a UTF-8 boundary (or replaced with a one-line omission
// note) and logged as a warning, so the base identity block is never silently
// dropped.
func fitIdentityAppendForBudget(base, appendText, path string, budget identityBudget, existing, instanceID string) string {
	full := base + "\n" + appendText
	if budget == budgetFile || budget.fits(full, existing) {
		return full
	}
	note := fmt.Sprintf("[truncated: identity_append_file trimmed to fit inline launch budget; full file on controller host: %s]\n", identityField(path))
	// Binary search for the longest UTF-8-safe prefix of appendText that fits
	// alongside base and the inline truncation note.
	lo, hi := 0, len(appendText)
	best := ""
	for lo <= hi {
		mid := (lo + hi) / 2
		prefix := string(trimIncompleteTrailingUTF8([]byte(appendText[:mid])))
		trimmed := strings.TrimRight(prefix, "\n")
		var candidate string
		if trimmed == "" {
			candidate = base + "\n" + note
		} else {
			candidate = base + "\n" + trimmed + "\n" + note
		}
		if budget.fits(candidate, existing) {
			best = candidate
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if best != "" {
		sessionLog.Warn("identity_append_file_inline_truncated",
			slog.String("instance_id", instanceID),
			slog.String("path", path),
			slog.Int("original_bytes", len(appendText)))
		return best
	}
	omitted := fmt.Sprintf("[omitted: identity_append_file exceeded inline launch budget; read %s on controller host]\n", identityField(path))
	sessionLog.Warn("identity_append_file_inline_omitted",
		slog.String("instance_id", instanceID),
		slog.String("path", path),
		slog.Int("original_bytes", len(appendText)))
	if budget.fits(base+"\n"+omitted, existing) {
		return base + "\n" + omitted
	}
	return base
}

// identityPrecedenceNote ends every identity block that carries guidance
// (the full block always, the primer when it carries FanoutHint).
const identityPrecedenceNote = "This block only adds context. Instructions from your operator, from project or conductor files (CLAUDE.md, AGENTS.md, GEMINI.md) and from the task you were given take precedence over it.\n"

// Context-level values (issue #2260). "none" disables injection entirely
// (equivalent to the legacy --no-identity / inject_identity=false opt-out).
// "primer" injects BuildPrimerPrompt's short session-identity block.
// "full" injects BuildIdentityPrompt's block (the only behaviour that
// existed before this issue) and is the fallback for anything unset or
// unrecognized.
const (
	ContextLevelNone   = "none"
	ContextLevelPrimer = "primer"
	ContextLevelFull   = "full"
)

// NormalizeContextLevel validates and canonicalizes a context-level value
// (case-insensitive, surrounding whitespace trimmed). Callers that treat an
// empty string as "unset / inherit" must check that before calling this —
// it rejects "" like any other unrecognized value.
func NormalizeContextLevel(s string) (string, error) {
	switch level := strings.ToLower(strings.TrimSpace(s)); level {
	case ContextLevelNone, ContextLevelPrimer, ContextLevelFull:
		return level, nil
	default:
		return "", fmt.Errorf("invalid context level %q: expected one of none, primer, full", s)
	}
}

// EffectiveContextLevel resolves the context-level for this session with
// global < group < session precedence (issue #2260) and reports which layer
// decided it, for `session primer`'s inspection output:
//
//	"session"                        - i.ContextLevel explicit override
//	"session (--no-identity)"        - the legacy per-session opt-out
//	"group:<path>"                   - nearest ancestor group override
//	"global"                         - [launch].context_level
//	"global (inject_identity=false)" - legacy global opt-out
//	"default"                        - nothing configured anywhere
//
// A malformed value at any layer (hand-edited config) is treated as unset
// and falls through to the next layer, rather than failing the spawn.
func (i *Instance) EffectiveContextLevel() (level, source string) {
	if i == nil {
		return ContextLevelFull, "default"
	}
	// The legacy per-session opt-out keeps winning over a positive override
	// at any other layer for backward compatibility: an operator who set
	// --no-identity before this issue existed must not have it silently
	// reversed by an unrelated group/global context_level.
	if i.IdentityInjectionDisabled {
		return ContextLevelNone, "session (--no-identity)"
	}
	if lvl, err := NormalizeContextLevel(i.ContextLevel); err == nil {
		return lvl, "session"
	}
	cfg, _ := LoadUserConfig()
	if cfg != nil {
		if raw, group := cfg.GetGroupContextLevel(i.GroupPath); raw != "" {
			if lvl, err := NormalizeContextLevel(raw); err == nil {
				return lvl, "group:" + group
			}
		}
		if lvl, err := NormalizeContextLevel(cfg.Launch.ContextLevel); err == nil {
			return lvl, "global"
		}
		if cfg.Launch.InjectIdentity != nil && !*cfg.Launch.InjectIdentity {
			return ContextLevelNone, "global (inject_identity=false)"
		}
	}
	return ContextLevelFull, "default"
}

// identityFileName is the canonical identity file inside the per-session
// directory. geminiIdentityFileName is the same content under the name
// gemini discovers as context when the directory is added to its workspace.
// copilotIdentitySubdir/copilotIdentityFileName is where copilot finds the
// block: COPILOT_CUSTOM_INSTRUCTIONS_DIRS names directories and copilot reads
// AGENTS.md from each. It is a subdirectory so gemini, which may be configured
// to read AGENTS.md too, never sees the block twice in the session dir.
const (
	identityFileName        = "identity.md"
	geminiIdentityFileName  = "GEMINI.md"
	copilotIdentitySubdir   = "copilot"
	copilotIdentityFileName = "AGENTS.md"
)

// identityInjectionEnabled reports whether this spawn should carry the
// model-readable identity block. Global config and the per-session opt-out
// gate here so every call site agrees; local, SSH and sandboxed sessions all
// inject (identityRunsElsewhere picks how).
func (i *Instance) identityInjectionEnabled() bool {
	if i == nil {
		return false
	}
	level, _ := i.EffectiveContextLevel()
	return level != ContextLevelNone
}

// ContextInjectionActive is the exported form of identityInjectionEnabled,
// for `session primer`'s inspection output: whether a spawn carries the
// identity/primer block at all.
func (i *Instance) ContextInjectionActive() bool {
	return i.identityInjectionEnabled()
}

// IdentityRunsElsewhere is the exported form of identityRunsElsewhere, for
// `session primer`: the block travels inline in the launch command and the
// file is written where the harness runs, not at IdentityFilePath.
func (i *Instance) IdentityRunsElsewhere() bool {
	return i.identityRunsElsewhere()
}

// identityRunsElsewhere reports whether the harness runs where files on the
// controller host are not visible: on an SSH remote or inside a docker
// sandbox. Those spawns never reference a controller path; the block rides
// inline in the launch command instead.
func (i *Instance) identityRunsElsewhere() bool {
	return i != nil && (i.IsSSH() || i.IsSandboxed())
}

// identityInlineMaxBytes caps the identity payload an SSH/sandboxed launch
// command carries (the encoded block, plus codex's TOML override). tmux
// refuses a pane command over ~16 KB, and the rest of a remote launch (env
// exports, PATH prelude, quoting layers, the title in --name and
// AGENTDECK_TITLE) needs room too. Over the cap the spawn degrades instead of
// failing: codex drops its -c override first (the file stays), and a block
// too big to carry at all is not injected on that spawn (as before ASK-105).
const identityInlineMaxBytes = 8 << 10

// identityRemoteText renders the block an SSH/sandboxed spawn carries, or
// ok=false when injection is off or the encoded block alone exceeds
// identityInlineMaxBytes. It writes nothing.
func (i *Instance) identityRemoteText() (string, bool) {
	if !i.identityInjectionEnabled() || i.RemoteCodexIdentityFile() {
		return "", false
	}
	// Instruction files (#3206) are fitted into the inline budget here, file
	// by file; without them this is BuildContextPromptForLevel(level).
	level, _ := i.EffectiveContextLevel()
	var text string
	if i.identityRunsElsewhere() && IsCodexCompatible(i.Tool) && !i.inlineSSHIdentity() {
		// In private mode never re-read operator files here. An unreadable
		// append file could become readable between the check and render.
		text = i.buildBaseContextPromptForLevel(level)
	} else {
		text, _ = i.contextBlock(level, i.spawnBudget(), i.codexBudgetExisting())
	}
	if n := len(identityPrintfArg(text)); n > identityInlineMaxBytes {
		sessionLog.Warn("identity_remote_block_too_large",
			slog.String("instance_id", i.ID),
			slog.Int("bytes", n),
			slog.Int("max", identityInlineMaxBytes))
		return "", false
	}
	return text, true
}

// identityPrintfArg encodes s as one shell-quoted, single-line argument for
// `printf '%b'` that reproduces s byte for byte: every backslash is doubled
// first, then each newline becomes \n. The block's fields are already free of
// other control characters (identityOneLine), so the launch command never
// carries a raw newline and titles with quotes, backticks, $() or unicode
// stay literal. identityLaunchSafe then keeps single quotes and "exec " out
// of the encoded text.
func identityPrintfArg(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	// A tab can only come from an instruction file (#3206); the block itself
	// never has one, so its encoding is unchanged.
	s = strings.ReplaceAll(s, "\t", `\t`)
	return shellescape.Quote(identityLaunchSafe(s, `\0047`, `exec\0040`))
}

// identityLaunchSafe replaces, in an already escaped payload, the two
// sequences that are costly or unsafe in a launch command, with the given
// escapes (printf %b octal or TOML \u):
//   - a single quote is re-escaped by every quoting layer of an SSH or
//     sandboxed launch (bash -c, ssh, docker exec), growing ~20x per layer
//     stack; a quote-heavy title then pushed the command past tmux's ~16 KB
//     limit;
//   - "exec " is what wrapExitToShell strips as the harness launcher; inside
//     the block (a title such as "run exec tests") it would be stripped
//     there instead, mangling the block and leaving the real launcher.
func identityLaunchSafe(s, quote, execSpace string) string {
	s = strings.ReplaceAll(s, "'", quote)
	return strings.ReplaceAll(s, "exec ", execSpace)
}

// identityShellVar holds the decoded block in the shell that runs an SSH or
// sandboxed harness. identityRemoteFileExport (in the env prefix) sets it once
// and the harness flags expand it, so the block is in the launch command only
// once: tmux refuses a pane command over ~16 KB ("command too long"), and the
// quoting layers of a remote launch multiply every quote. Not exported, so it
// never reaches the harness environment.
const identityShellVar = "agentdeck_identity"

// identityInlineText is the block as one shell word for a harness flag of an
// SSH/sandboxed spawn. Unset (no env prefix) it expands to "", which leaves
// the harness's own prompt as it was.
func identityInlineText() string {
	return `"$` + identityShellVar + `"`
}

// identityRemoteFileExport, for SSH and sandboxed spawns, decodes the block
// into identityShellVar in the shell where the harness runs, writes it to a
// file there and exports AGENTDECK_IDENTITY_FILE to it. The directory is the
// remote/container user's $XDG_RUNTIME_DIR (never the project dir), falling
// back to $HOME/.local/share (user-owned, unlike a shared /tmp); the leaf dir is made 0700 and the write is atomic
// (tmp file + mv). A failed write leaves the variable unset and the launch
// proceeds: the inline harness flags use identityShellVar, not the file.
func identityRemoteFileExport(sessionID, tool, text string) string {
	dir := `agentdeck_identity_dir="${XDG_RUNTIME_DIR:-$HOME/.local/share}"/agent-deck/identity/` + shellescape.Quote(sanitizeInboxName(sessionID))
	tmp := `"$agentdeck_identity_dir/.` + identityFileName + `.$$"`
	file := `"$agentdeck_identity_dir/` + identityFileName + `"`
	copilotCopy := ""
	if tool == "copilot" {
		copilotDir := `"$agentdeck_identity_dir/` + copilotIdentitySubdir + `"`
		copilotCopy = " && mkdir -p " + copilotDir + " && cp -f " + file + " " + copilotDir + "/" + copilotIdentityFileName
	}
	// $(...) drops the block's trailing newline; the file write restores it.
	out := identityShellVar + "=$(printf '%b' " + identityPrintfArg(text) + ")" +
		" && { { " + dir +
		` && mkdir -p "$agentdeck_identity_dir" && chmod 700 "$agentdeck_identity_dir"` +
		` && printf '%s\n' "$` + identityShellVar + `" > ` + tmp +
		" && mv -f " + tmp + " " + file + copilotCopy +
		" && export " + IdentityFileEnv + "=" + file + "; } || unset " + IdentityFileEnv + "; }"
	// The file exists only if the write above worked, so the harness-native
	// exports are gated on the variable it sets.
	if native := identityToolEnvExports(tool, `"$agentdeck_identity_dir/`+copilotIdentitySubdir+`"`, `"{\"instructions\":[\"$`+IdentityFileEnv+`\"]}"`); native != "" {
		out += ` && { [ -z "${` + IdentityFileEnv + `:-}" ] || ` + native + "; }"
	}
	return out
}

// identityToolEnvExports returns the environment-only native mechanism of a
// harness that has no instruction flag, as one shell statement, or "":
//
//	opencode  OPENCODE_CONFIG_CONTENT={"instructions":["<file>"]}: merged
//	          into the user's config (instructions arrays are unioned across
//	          layers). An OPENCODE_CONFIG_CONTENT the user already exports is
//	          left alone (it holds one JSON value; overwriting it would drop
//	          theirs), and the session falls back to env-only.
//	copilot   COPILOT_CUSTOM_INSTRUCTIONS_DIRS gains the dir holding AGENTS.md,
//	          appended (comma-separated) to any value already set.
//
// hermes, cursor and crush stay env-only: hermes' ephemeral system prompt
// replaces the user's own agent.system_prompt, cursor-agent only takes a
// local plugin dir that team policy can block, and crush has no additive
// option at all (each would replace or hide user configuration).
// copilotDir and opencodeJSON are shell words.
func identityToolEnvExports(tool, copilotDir, opencodeJSON string) string {
	switch tool {
	case "opencode":
		return `{ [ -n "${OPENCODE_CONFIG_CONTENT:-}" ] || export OPENCODE_CONFIG_CONTENT=` + opencodeJSON + "; }"
	case "copilot":
		return `export COPILOT_CUSTOM_INSTRUCTIONS_DIRS="${COPILOT_CUSTOM_INSTRUCTIONS_DIRS:+$COPILOT_CUSTOM_INSTRUCTIONS_DIRS,}"` + copilotDir
	}
	return ""
}

// IdentityDir returns the agent-deck-owned root that holds one directory per
// session (<runtime>/identity/<id>/).
func IdentityDir() (string, error) {
	return runtimeDataPath("identity")
}

// identitySessionDir is the per-session directory. The id is sanitized the
// same way inbox names are, so it can never escape the identity root.
func (i *Instance) identitySessionDir() (string, error) {
	root, err := IdentityDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, sanitizeInboxName(i.ID)), nil
}

// IdentityFilePath returns where the identity file for this session lives
// (whether or not it has been written yet).
func (i *Instance) IdentityFilePath() (string, error) {
	dir, err := i.identitySessionDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, identityFileName), nil
}

// BuildIdentityPrompt renders the identity block from the session record.
// Writes nothing (it only reads config.toml and the skills manifest), so
// tests can pin the exact wording. Kept deliberately short
// (LOCKED DECISION 3: under ~40 lines) — it is a pointer to the CLI, not a
// manual; the agent-deck skill and `agent-deck --help` carry the rest.
func (i *Instance) BuildIdentityPrompt() string {
	base := i.buildBaseIdentityPrompt()
	if extra := identityAppendText(); extra != "" {
		return base + "\n" + extra
	}
	return base
}

func (i *Instance) buildBaseIdentityPrompt() string {
	profile := sessionProfileEnvValue()
	if strings.TrimSpace(profile) == "" {
		profile = DefaultProfile
	}
	// Flags-before-arguments is the one CLI convention that trips agents up
	// most (see the skill's Critical Rules), so it is stated inline.
	var b strings.Builder
	b.WriteString("# agent-deck session context\n")
	b.WriteString("You are running inside agent-deck, a terminal session manager for AI coding agents. The `agent-deck` CLI is on PATH and is how you talk to it; the same identity is in the AGENTDECK_* environment variables.\n\n")
	b.WriteString("## This session (snapshot from the agent-deck database at launch)\n")
	fmt.Fprintf(&b, "- session id: %s\n", identityField(i.ID))
	fmt.Fprintf(&b, "- title: %s\n", identityField(i.Title))
	fmt.Fprintf(&b, "- tool: %s\n", identityField(i.Tool))
	fmt.Fprintf(&b, "- group: %s\n", identityField(i.GroupPath))
	fmt.Fprintf(&b, "- profile: %s\n", profile)
	fmt.Fprintf(&b, "- host: %s\n", identityField(i.hostLabel()))
	fmt.Fprintf(&b, "- account: %s\n", identityField(i.Account))
	fmt.Fprintf(&b, "- parent session id: %s\n", i.identityParentField())
	if line := i.identityReportsToLine(); line != "" {
		b.WriteString(line)
	}
	fmt.Fprintf(&b, "- project path: %s\n", identityField(i.ProjectPath))
	if strings.TrimSpace(i.WorktreeBranch) != "" {
		fmt.Fprintf(&b, "- worktree branch: %s\n", identityField(i.WorktreeBranch))
	}
	b.WriteString("\n## agent-deck CLI (flags go BEFORE positional arguments)\n")
	b.WriteString("- `agent-deck session current --json` — this session's full, current metadata from the database (source of truth; the snapshot above may be renamed or re-parented later)\n")
	b.WriteString("- `agent-deck session send <id-or-title> \"message\"` — message another session (`--message-file FILE` for long text)\n")
	turnsReported := i.turnsReportedToParent()
	if !turnsReported {
		// This session's turns are never reported, so an answer reaches
		// nobody unless it is sent back explicitly.
		b.WriteString("- Messages from other agent-deck sessions start with `[agent-deck from:<id>]`; this session's turns are not reported, so reply with `agent-deck session send <id> \"answer\"`.\n")
	} else if i.Tool == "pi" {
		b.WriteString("- Messages from other agent-deck sessions can start with `[agent-deck from:<id>]`; use that id to return your answer with `agent-deck session send <id> \"answer\"`.\n")
	} else {
		b.WriteString("- Messages from other agent-deck sessions start with `[agent-deck from:<id>]`; reply by answering normally, the sender is notified.\n")
		// The promise above holds for a Claude-compatible sender only: the
		// envelope carries an id and nothing else, so name the lookup that
		// tells this receiver the sender is Pi and needs an explicit reply
		// (a review finding: an unreachable rule is not a rule).
		b.WriteString("- A Pi sender gets no automatic reply: check the sender with `agent-deck session show <id> --json` (its `tool`), and when it is `pi` answer explicitly with `agent-deck session send <id> \"answer\"`.\n")
	}
	b.WriteString(identityNoOpNoticeRule)
	b.WriteString("- `agent-deck session output <id-or-title>` — read another session's last response\n")
	b.WriteString("- `agent-deck launch <path> -t \"Title\" -c claude --message \"prompt\"` — spawn a child session linked to you as its parent (`-no-parent` for a peer)\n")
	b.WriteString("- `agent-deck session children --json` — live status and asserted completions of your children\n")
	fmt.Fprintf(&b, "- `agent-deck inbox drain --json %s` — completion events your children queued for you\n", identityField(i.ID))
	b.WriteString("- `agent-deck list --json` — every session in this profile\n")
	b.WriteString("\n## Skills\n")
	id := identityField(i.ID)
	fmt.Fprintf(&b, "Pool skills exist for many tasks. List them: `agent-deck skill list`. Attached to this session now: %s (`agent-deck skill attached %s`). Attach one: `agent-deck skill attach %s <skill>`, then restart.\n", i.attachedSkillNamesForBlock(), id, id)
	b.WriteString("\n## Completion sentinel\n")
	b.WriteString("When a task you were given by a parent is fully done, end your final message with exactly one line:\n")
	b.WriteString("===AGENTDECK_DONE=== status=<ok|fail> summary=<one line>\n")
	if !turnsReported {
		b.WriteString("Notifications are off for this session, so your parent is not sent a record; the completion is still recorded and shows in `agent-deck session children`.\n")
		if i.identityReportsToLine() != "" {
			b.WriteString("Questions and progress do not reach your parent either. To ask it something, use `agent-deck session send <id> \"...\"` with the reports-to id above.\n")
		} else {
			b.WriteString("Questions and progress do not reach your parent either. To ask it something, use `agent-deck session send <parent-id> \"...\"` with the parent session id above.\n")
		}
	} else {
		b.WriteString("Your parent then receives one urgent record with that status and summary; without it the parent only sees that you are waiting.\n")
		b.WriteString("To ask your parent something, start a line with NEED: or end your message with the question (a trailing ?); that makes the record urgent. An urgent record wakes an idle parent that is a conductor, that sent you the message you are answering, or that set `[inbox] wake_parents`; any other parent reads it on its next turn. Anything else you print is delivered as progress on its next turn.\n")
	}
	if i.fanoutHintApplies() {
		b.WriteString("\n## Working style\n")
		b.WriteString(FanoutHint + "\n")
	}
	b.WriteString("\n" + identityPrecedenceNote)
	fmt.Fprintf(&b, "It is at $%s and is regenerated on every start/restart.\n", IdentityFileEnv)
	return b.String()
}

// turnsReportedToParent reports whether the daemon delivers this session's
// turns and completions to its parent: false when the session opted out
// (NoTransitionNotify) or [notifications] transition_events = false.
func (i *Instance) turnsReportedToParent() bool {
	return instanceAcceptsTransitionEvents(i) && GetNotificationsSettings().GetTransitionEventsEnabled()
}

// TurnsReportedToParent is turnsReportedToParent for callers outside the
// package: `launch` tags a kickoff only for a child whose turns reach its
// parent (issue #3131).
func (i *Instance) TurnsReportedToParent() bool { return i.turnsReportedToParent() }

// identityNoOpNoticeRule is the child-side form of the conductor's no-op
// notice rule: an acknowledgement or a status ping that needs no
// action gets no reply, since every reply is itself delivered and answered.
const identityNoOpNoticeRule = "- A message or record that needs nothing from you (a pure acknowledgement such as \"ok\" or \"thanks\", or a status ping that changes nothing) is a no-op notice: do not reply to it, end the turn.\n"

// IdentityCarriesSentinel reports whether this session's injected identity
// block includes the completion-sentinel section, so a launch message does
// not need to repeat it: claude-family tools at context level "full".
func (i *Instance) IdentityCarriesSentinel() bool {
	if i == nil || !IsClaudeCompatible(i.Tool) || !i.identityInjectionEnabled() {
		return false
	}
	level, _ := i.EffectiveContextLevel()
	return level == ContextLevelFull
}

// BuildPrimerPrompt renders the "primer" context-level block: session
// identity only, no CLI reference or skills list, for operators who want
// the harness to know who it is without spending the full ~40-line budget
// on it. Pure, like BuildIdentityPrompt, and never longer than it.
func (i *Instance) BuildPrimerPrompt() string {
	base := i.buildBasePrimerPrompt()
	if extra := identityAppendText(); extra != "" {
		return base + "\n" + extra
	}
	return base
}

func (i *Instance) buildBasePrimerPrompt() string {
	var b strings.Builder
	b.WriteString("# agent-deck session (primer)\n")
	b.WriteString("You are running inside agent-deck, a terminal session manager for AI coding agents.\n")
	fmt.Fprintf(&b, "- session id: %s\n", identityField(i.ID))
	fmt.Fprintf(&b, "- title: %s\n", identityField(i.Title))
	fmt.Fprintf(&b, "- tool: %s\n", identityField(i.Tool))
	fmt.Fprintf(&b, "- parent session id: %s\n", i.identityParentField())
	if line := i.identityReportsToLine(); line != "" {
		b.WriteString(line)
	}
	if i.fanoutHintApplies() {
		b.WriteString(FanoutHint + "\n")
		b.WriteString(identityPrecedenceNote)
	}
	b.WriteString("Run `agent-deck session current --json` for the full record and CLI reference.\n")
	fmt.Fprintf(&b, "It is at $%s and is regenerated on every start/restart.\n", IdentityFileEnv)
	return b.String()
}

func (i *Instance) buildBaseContextPromptForLevel(level string) string {
	switch level {
	case ContextLevelPrimer:
		return i.buildBasePrimerPrompt()
	default:
		return i.buildBaseIdentityPrompt()
	}
}

// BuildContextPromptForLevel renders the block for the given resolved
// context-level: BuildPrimerPrompt for primer, BuildIdentityPrompt (the
// pre-#2260 behaviour) for full and for anything unrecognized — a
// hand-edited config with a stray value degrades to the safest, most
// informative option. Callers gate on level == ContextLevelNone themselves
// (this always renders something; `session primer` only calls it when
// ContextInjectionActive is true).
func (i *Instance) BuildContextPromptForLevel(level string) string {
	switch level {
	case ContextLevelPrimer:
		return i.BuildPrimerPrompt()
	default:
		return i.BuildIdentityPrompt()
	}
}

// hostLabel identifies where this session actually runs: the configured
// remote's name for an SSH session, or the local machine's hostname.
func (i *Instance) hostLabel() string {
	if i.IsSSH() {
		if cfg, _ := LoadUserConfig(); cfg != nil {
			for name, rc := range cfg.Remotes {
				if rc.Host == i.SSHHost {
					return name
				}
			}
		}
		return i.SSHHost
	}
	name, err := os.Hostname()
	if err != nil {
		return ""
	}
	return name
}

// attachedSkillNamesForBlock is attachedSkillNames for the identity block. An
// SSH session's project (and its skills.toml) lives on the remote, so the
// controller cannot list it and says where to look instead of guessing.
func (i *Instance) attachedSkillNamesForBlock() string {
	if i.IsSSH() {
		return "listed on the remote"
	}
	return attachedSkillNames(i.ProjectPath)
}

// attachedSkillNames lists the project's currently-attached pool skills (from
// skills.toml), or "none". Never errors: a missing/unreadable manifest reads
// the same as no skills attached.
func attachedSkillNames(projectPath string) string {
	skills, err := GetAttachedProjectSkills(projectPath)
	if err != nil || len(skills) == 0 {
		return "none"
	}
	names := make([]string, 0, len(skills))
	for _, s := range skills {
		// A repo's skills.toml is untrusted text: one line per name, no
		// control characters (identityField), like every other field.
		if name := strings.TrimSpace(identityOneLine(s.Name)); name != "" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

// identityField renders one record field for an identity/primer block: every
// field lands on exactly one line (control characters — a newline in a title,
// say — are collapsed) so the block's line count and shape are bounded
// regardless of what the operator typed. An empty field is never invented;
// it renders as the "(none)" placeholder.
func identityField(s string) string {
	s = strings.TrimSpace(identityOneLine(s))
	if s == "" {
		return "(none)"
	}
	return s
}

// identityParentField renders the "parent session id" line's value, naming a
// root session explicitly rather than showing a bare "(none)".
func (i *Instance) identityParentField() string {
	if strings.TrimSpace(i.ParentSessionID) == "" {
		if i.identityReportsToLine() != "" {
			return "(none)"
		}
		return "(none: this is a root session)"
	}
	return identityField(i.ParentSessionID)
}

// identityReportsToLine is the "reports to" line for a session launched from
// inside a sub-session (issue #3165), or "" for every other session. That
// launcher is the "parent" the rest of the block talks about: it receives
// this session's records.
func (i *Instance) identityReportsToLine() string {
	r := strings.TrimSpace(i.ReportsTo)
	if r == "" || r == i.ID {
		return ""
	}
	return fmt.Sprintf("- reports to: %s (the session that launched you; it is your parent for records and questions below)\n", identityField(r))
}

// identityOneLine replaces every control character (newline, tab, escape,
// ...) with a space so a record field cannot add lines or terminal control
// sequences to the block.
func identityOneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == 0x85 || r == 0x2028 || r == 0x2029 {
			return ' '
		}
		return r
	}, s)
}

// ensureIdentityFile renders the identity block and writes it into the
// per-session directory (identity.md plus GEMINI.md). It returns the
// directory and the canonical file path. An empty ok means injection is off
// for this spawn or the write failed; callers then emit nothing, so a broken
// data dir degrades to the pre-feature launch instead of a failed spawn.
//
// Writes on every call: the builders that call it run exactly once per
// start/restart, and rewriting a few hundred bytes is cheaper than any cache
// that could serve a stale title.
//
// Always !ok for SSH and sandboxed spawns: a controller path means nothing
// where their harness runs (see identityRunsElsewhere).
func (i *Instance) ensureIdentityFile() (dir, file string, ok bool) {
	if !i.identityInjectionEnabled() || i.identityRunsElsewhere() {
		return "", "", false
	}
	dir, err := i.identitySessionDir()
	if err != nil {
		sessionLog.Warn("identity_dir_unavailable",
			slog.String("instance_id", i.ID),
			slog.String("error", err.Error()))
		return "", "", false
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		sessionLog.Warn("identity_dir_mkdir_failed",
			slog.String("path", dir),
			slog.String("error", err.Error()))
		return "", "", false
	}
	// Write only when the content differs (idempotent): the builders may be
	// invoked more than once per spawn, and an unchanged block need not be
	// rewritten — this keeps command assembly off the filesystem on the common
	// path. Atomic (tmp+rename) so a reader mid-write never sees a truncated
	// block. Regeneration on start/restart still happens whenever the record
	// changed, because the rendered content then differs.
	level, _ := i.EffectiveContextLevel()
	text, _ := i.contextBlock(level, budgetFile, "")
	content := []byte(text)
	names := []string{identityFileName, geminiIdentityFileName}
	if i.Tool == "copilot" {
		if err := os.MkdirAll(filepath.Join(dir, copilotIdentitySubdir), 0o755); err == nil {
			names = append(names, filepath.Join(copilotIdentitySubdir, copilotIdentityFileName))
		}
	}
	// With instruction files (#3206) or [launch] identity_append_file the block
	// carries user-supplied file text, so the copies are owner-only and never
	// more readable than a private source file; without them the mode is 0644
	// as before.
	perm := os.FileMode(0o644)
	if len(i.InstructionsFiles) > 0 || identityAppendConfigured() {
		perm = 0o600
	}
	for _, name := range names {
		path := filepath.Join(dir, name)
		if existing, err := os.ReadFile(path); err == nil && bytes.Equal(existing, content) {
			if st, err := os.Stat(path); err == nil && st.Mode().Perm() == perm {
				continue
			}
		}
		if err := atomicWriteFile(path, content, perm); err != nil {
			sessionLog.Warn("identity_file_write_failed",
				slog.String("path", path),
				slog.String("error", err.Error()))
			return "", "", false
		}
	}
	return dir, filepath.Join(dir, identityFileName), true
}

// identityEnvExport returns the `export AGENTDECK_IDENTITY_FILE=...` fragment
// for buildEnvSourceCommand, or "" when injection is off. This is the only
// piece every tool gets, including custom `--cmd` commands. For SSH and
// sandboxed spawns it writes the file where the harness runs first.
func (i *Instance) identityEnvExport() string {
	if i.RemoteCodexIdentityFile() {
		return i.remoteCodexExport()
	}
	if i.identityRunsElsewhere() {
		text, ok := i.identityRemoteText()
		if !ok {
			return ""
		}
		return identityRemoteFileExport(i.ID, i.Tool, text)
	}
	dir, file, ok := i.ensureIdentityFile()
	if !ok {
		return ""
	}
	out := "export " + IdentityFileEnv + "=" + shellescape.Quote(file)
	opencodeJSON, _ := json.Marshal(map[string][]string{"instructions": {file}})
	if native := identityToolEnvExports(i.Tool, shellescape.Quote(filepath.Join(dir, copilotIdentitySubdir)), shellescape.Quote(string(opencodeJSON))); native != "" {
		out += " && " + native
	}
	return out
}

// claudeIdentityFlag returns the claude flag or "". Unlike the other
// harness helpers it carries no leading space: buildClaudeExtraFlagsWithName
// appends it to a flag list that is joined later, and it does so for fresh,
// resume and fork spawns alike.
func (i *Instance) claudeIdentityFlag() string {
	if i.identityRunsElsewhere() {
		if _, ok := i.identityRemoteText(); ok {
			return "--append-system-prompt " + identityInlineText()
		}
		return ""
	}
	_, file, ok := i.ensureIdentityFile()
	if !ok {
		return ""
	}
	return "--append-system-prompt-file " + shellescape.Quote(file)
}

const (
	codexOverrideRead = "if ! IFS= read -r _ad_codex_override < "
	codexWriteFailure = "{ echo 'agent-deck: cannot write Codex instructions file' >&2; exit 1; }"
)

// withLaunchIdentity keeps the read after all env layers (including one-shot
// secret loads) and before the final NAME=value assignments. An init script
// may contain semicolons, so a failed read must explicitly stop the shell.
// Tracing (set -x) is switched off directly before the read so instruction
// text is never echoed to stderr or the pane.
func (i *Instance) withLaunchIdentity(tool, codexHome, prelude, command, suffix string) string {
	args := i.identityNativeArgs(tool, codexHome)
	inline := prelude + command
	for _, arg := range args {
		inline += " " + shellescape.Quote(arg)
	}
	inline += suffix
	if tool != "codex" {
		return inline
	}
	i.codexLaunch = codexLaunchState{}
	if i.identityRunsElsewhere() {
		return inline
	}
	if len(args) != 2 || args[0] != "-c" || i.codexLaunchFits(inline) {
		pruneLaunchEnvKind(i.ID, launchEnvKindCodex)
		i.codexLaunch = codexLaunchState{prelude: prelude, raw: inline}
		return inline
	}

	path, err := writeLaunchEnvFile(i.ID, launchEnvKindCodex, args[1])
	if err != nil {
		sessionLog.Warn("codex_override_stage_failed", slog.Int("bytes", len(args[1])), slog.Any("error", err))
		staged := prelude + codexWriteFailure + " && " + command + suffix
		i.codexLaunch = codexLaunchState{prelude: prelude, raw: staged}
		return staged
	}
	// The TOML override is one line. Read it as data, never source it.
	read := `{ set +x; } 2>/dev/null && ` + codexOverrideRead + shellescape.Quote(path) +
		` || [ -z "$_ad_codex_override" ]; then echo 'agent-deck: Codex instructions file missing, unreadable or empty' >&2; exit 1; fi && `
	staged := prelude + read + command + ` -c "$_ad_codex_override"` + suffix
	i.codexLaunch = codexLaunchState{prelude: prelude, raw: staged}
	return staged
}

// codexIdentityOverride builds the `developer_instructions=<toml string>`
// config override for codex. The block is encoded as a TOML basic string
// (every byte escaped losslessly; see tomlBasicString), never read through a
// shell pipeline, so titles or paths containing quotes, backticks or newlines
// cannot terminate the literal or reach the shell unquoted.
//
// `-c` REPLACES a config key rather than appending to it, so the value codex
// would otherwise have used is resolved the way codex resolves it (see
// codexEffectiveDeveloperInstructions) and placed first; the identity block
// follows it. AGENTS.md discovery is a separate channel (user_instructions,
// delivered after the developer message) and is not touched by this key.
// model_instructions_file is deliberately not used: it would replace codex's
// built-in instructions.
//
// An SSH session's codex reads the REMOTE codex config, which this host
// cannot see, so no merge is attempted there: a developer_instructions set
// in the remote config is overridden for that spawn (documented in
// documentation/HARNESS_IDENTITY.md; opt out per session with --no-identity).
// A sandbox mounts this host's codex home, so it merges as a local spawn does.
func (i *Instance) codexIdentityOverride(codexHome, projectPath string) (string, bool) {
	var merged, text, file string
	if i.RemoteCodexIdentityFile() {
		level, _ := i.EffectiveContextLevel()
		merged = i.buildBaseContextPromptForLevel(level) + codexIdentityPointerLine("the file named by $"+IdentityFileEnv)
		if i.IsSSH() {
			return i.codexRemoteOverrideWithinBudget("", merged)
		}
	} else if i.identityRunsElsewhere() {
		var ok bool
		text, ok = i.identityRemoteText()
		if !ok {
			return "", false
		}
		merged = text
		if i.IsSSH() {
			return i.codexRemoteOverrideWithinBudget(text, merged)
		}
	} else {
		var ok bool
		_, file, ok = i.ensureIdentityFile()
		if !ok {
			return "", false
		}
		content, err := os.ReadFile(file)
		if err != nil {
			return "", false
		}
		merged = string(content)
	}
	// A configured (present) developer_instructions leads, so codex applies
	// exactly what it would have plus our block. An explicit empty override
	// (found, value=="") contributes no prefix — codex would apply nothing —
	// but must NOT resurrect a shadowed user/ancestor value; found gates that.
	// Read once: the same value is fitted against and emitted.
	existing, found := codexEffectiveDeveloperInstructions(codexHome, projectPath)
	if !found {
		existing = ""
	}
	if !i.identityRunsElsewhere() && (len(i.InstructionsFiles) > 0 || identityAppendConfigured()) {
		level, _ := i.EffectiveContextLevel()
		if codexIdentityAppendMode() == CodexIdentityAppendPointer {
			// The file (0600) carries identity_append_file and instruction
			// files in full. Their text stays off the command line, where
			// ps and /proc/<pid>/cmdline would show it to every user of the
			// host: the override is the base block plus a line pointing at
			// the file.
			merged = i.codexPointerBlock(level, file, merged)
		} else {
			// The inline override fits them into codex's budget together
			// with the configured developer_instructions it is merged with
			// (#3206; #3215 review R-2).
			merged, _ = i.contextBlock(level, budgetCodexLocal, existing)
		}
	}
	if existing != "" {
		merged = existing + "\n\n" + merged
	}
	if i.identityRunsElsewhere() {
		// text, not merged: the printf payload carries the block once, the
		// override carries existing + block — the same sum fits() measured.
		return i.codexRemoteOverrideWithinBudget(text, merged)
	}
	return "developer_instructions=" + identityTOMLString(merged), true
}

// codexIdentityAppendMode is [launch] codex_identity_append, resolved:
// CodexIdentityAppendPointer unless the operator chose inline.
func codexIdentityAppendMode() string {
	cfg, _ := LoadUserConfig()
	if cfg == nil {
		return CodexIdentityAppendPointer
	}
	return cfg.Launch.GetCodexIdentityAppend()
}

// codexIdentityPointerLine is the line that stands in, in a local codex's
// inline override, for the identity_append_file and instruction-file text
// the identity file holds.
func codexIdentityPointerLine(file string) string {
	return "\n## Operator instructions\n" +
		"Your operator's standing instructions for this session (identity_append_file and/or session instruction files) are kept off the command line. " +
		"Read " + identityField(file) + " (owner-only, rewritten at every start/restart) before you start work, and follow it as part of these instructions.\n"
}

// codexPointerBlock is the local codex override's block in pointer mode:
// the base block at level plus codexIdentityPointerLine. fileText is what the
// identity file holds; when it is only the base block (the append file is
// unreadable and there are no instruction files) there is nothing to point
// at and the base block is returned alone. The pointer is never dropped to
// save room next to a large configured developer_instructions: the session
// would then run without knowing it has operator instructions, and the few
// hundred bytes fit in what identityInlineMaxBytes leaves of tmux's limit.
func (i *Instance) codexPointerBlock(level, file, fileText string) string {
	base := i.buildBaseContextPromptForLevel(level)
	if fileText == base {
		return base
	}
	return base + codexIdentityPointerLine(file)
}

// codexRemoteOverrideWithinBudget returns the override for an SSH/sandboxed
// codex, whose launch already carries the block once for the file
// (identityRemoteFileExport): when both together exceed
// identityInlineMaxBytes the override is dropped and codex gets the file and
// AGENTDECK_IDENTITY_FILE only.
func (i *Instance) codexRemoteOverrideWithinBudget(text, merged string) (string, bool) {
	value := "developer_instructions=" + identityTOMLString(merged)
	if n := len(identityPrintfArg(text)) + len(value); n > identityInlineMaxBytes {
		sessionLog.Warn("identity_codex_override_too_large",
			slog.String("instance_id", i.ID),
			slog.Int("bytes", n),
			slog.Int("max", identityInlineMaxBytes))
		return "", false
	}
	return value, true
}

// identityTOMLString is tomlBasicString with identityLaunchSafe applied (TOML
// \u escapes decode to the same bytes), for the codex override that rides in
// the launch command.
func identityTOMLString(s string) string {
	return identityLaunchSafe(tomlBasicString(s), `\u0027`, `exec\u0020`)
}

// codexConfigLayer is the subset of a codex config.toml this package reads.
type codexConfigLayer struct {
	// DeveloperInstructions is a pointer so an explicit empty override
	// (developer_instructions = "") is distinguished from an absent key:
	// codex treats the former as "clear it" (verified with codex debug
	// prompt-input on 0.154) and the latter as "fall back", and this merge
	// must mirror that or it would resurrect a value the project cleared.
	DeveloperInstructions *string                             `toml:"developer_instructions"`
	Projects              map[string]codexProjectTrustSetting `toml:"projects"`
}

type codexProjectTrustSetting struct {
	TrustLevel string `toml:"trust_level"`
}

// codexConfigReadWithinRoot reads and parses a codex config layer confined to
// root, using os.Root so the read cannot escape the boundary. CodeQL
// go/path-injection: `path` descends from operator-controlled config
// (CODEX_HOME) and the session's own project path; os.Root (Go 1.24+) is the
// traversal-safe sink — it resolves the open *within* root and refuses any
// ".." path component that would escape, while permitting a directory whose
// NAME merely contains dots (e.g. "release..backup"), which a substring ".."
// check would wrongly drop. So a legitimately-named project keeps its
// developer_instructions, and a real traversal fails closed (skips the merge,
// never a spawn).
func codexConfigReadWithinRoot(path, root string) (codexConfigLayer, bool) {
	var layer codexConfigLayer
	root = filepath.Clean(root)
	if root == "" || root == "." {
		return layer, false
	}
	rel, err := filepath.Rel(root, filepath.Clean(path))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return layer, false
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return layer, false
	}
	defer r.Close()
	f, err := r.Open(rel)
	if err != nil {
		return layer, false
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		return layer, false
	}
	if err := toml.Unmarshal(data, &layer); err != nil {
		return layer, false
	}
	return layer, true
}

// pathContainedUnder reports whether clean sits at or under root. Both are
// cleaned; root=="" denies (fail closed). HasPrefix containment after Clean
// is the barrier form env.go uses and CodeQL recognizes.
func pathContainedUnder(clean, root string) bool {
	root = filepath.Clean(root)
	if root == "" || root == "." {
		return false
	}
	return clean == root || strings.HasPrefix(clean, root+string(os.PathSeparator))
}

// codexEffectiveDeveloperInstructions returns the developer_instructions
// codex would apply for a launch in projectPath under codexHome, following
// codex's own precedence (verified with `codex debug prompt-input` on
// codex-cli 0.154: a trusted project's .codex/config.toml developer message
// replaces the user-level one): the trusted project layer (closest to the
// working directory wins, searched up to the git root), then the top-level
// key of CODEX_HOME/config.toml. "" when nothing is configured. Project
// layers count only when the user config marks the project (or an ancestor)
// trusted, exactly like codex, so an untrusted checkout cannot smuggle
// instructions in through this merge. `--profile <name>.config.toml` layers
// are not resolved: agent-deck never passes --profile on the bare-command
// path, and a custom codex command is passthrough (no override at all).
// codexEffectiveDeveloperInstructions returns the developer_instructions codex
// would apply for a launch in projectPath under codexHome, and whether any
// layer set the key at all. Precedence mirrors codex (verified with codex
// debug prompt-input on 0.154): the closest trusted project's
// .codex/config.toml whose key is PRESENT wins — including an explicit empty
// value, which clears it and does NOT fall back — then the user-level key.
// found=false only when no layer set the key (caller then uses the identity
// block alone).
func codexEffectiveDeveloperInstructions(codexHome, projectPath string) (value string, found bool) {
	var user codexConfigLayer
	if home := strings.TrimSpace(codexHome); home != "" {
		user, _ = codexConfigReadWithinRoot(filepath.Join(home, "config.toml"), home)
	}
	if project := strings.TrimSpace(projectPath); project != "" && codexProjectTrusted(user, project) {
		// Resolve the project and its git-root boundary once; the walk stays
		// within [gitRoot, project], so every config path it reads is
		// contained under gitRoot (the containment root for the barrier).
		start := realPathOrSelf(project)
		root := codexProjectBoundary(start)
		dir := start
		for {
			clean := filepath.Clean(dir)
			// The .codex/config.toml read below is guarded at its own sink
			// (codexConfigReadWithinRoot); stop the walk if this ancestor is
			// no longer contained (defence in depth).
			if !pathContainedUnder(clean, root) {
				break
			}
			// A PRESENT key wins here, even if empty (codex "clear it").
			if layer, ok := codexConfigReadWithinRoot(filepath.Join(clean, ".codex", "config.toml"), root); ok && layer.DeveloperInstructions != nil {
				return *layer.DeveloperInstructions, true
			}
			if clean == root {
				break
			}
			parent := filepath.Dir(clean)
			if parent == clean {
				break
			}
			dir = parent
		}
	}
	if user.DeveloperInstructions != nil {
		return *user.DeveloperInstructions, true
	}
	return "", false
}

// codexProjectBoundary returns the resolved git-root of start, or start
// itself when start is not inside a git repository. The upward config walk
// never reads above this boundary.
func codexProjectBoundary(start string) string {
	dir := filepath.Clean(start)
	if !filepath.IsAbs(dir) {
		return dir
	}
	for {
		// os.Root confines the .git probe to `dir` itself (CodeQL
		// go/path-injection: traversal-safe sink). Statting ".git" via the
		// root never escapes `dir`, and a directory whose name merely contains
		// dots (e.g. "release..backup") is walked normally rather than being
		// mistaken for a traversal.
		if root, err := os.OpenRoot(dir); err == nil {
			_, statErr := root.Stat(".git")
			root.Close()
			if statErr == nil {
				return dir
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return filepath.Clean(start)
		}
		dir = filepath.Clean(parent)
	}
}

// codexProjectTrusted mirrors codex's [projects."<path>"] trust_level =
// "trusted" lookup: the project itself, its repository or, for a linked
// worktree, the main repository decides; else any ancestor directory may carry
// the rule.
func codexProjectTrusted(user codexConfigLayer, project string) bool {
	target := realPathOrSelf(project)
	folders := []string{project, target, codexProjectBoundary(target)}
	if root := codexMainRepository(target); root != "" {
		folders = append(folders, root, realPathOrSelf(root))
	}
	for _, folder := range folders {
		if level := user.Projects[folder].TrustLevel; level != "" {
			return level == codexTrustLevelTrusted
		}
	}
	for rule, setting := range user.Projects {
		if setting.TrustLevel != "trusted" {
			continue
		}
		if isPathWithin(realPathOrSelf(ExpandPath(rule)), target) {
			return true
		}
	}
	return false
}

// tomlBasicString renders s as a TOML basic (double-quoted, single-line)
// string: backslash, double quote and every control character are escaped,
// so any input round-trips exactly through a TOML parser.
func tomlBasicString(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		case '\r':
			b.WriteString(`\r`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04X`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// identityNativeArgs returns the harness-native argv that carries the
// identity block for tool, for callers that assemble argv directly instead
// of a shell string (the #2237 cross-harness launch plan). Empty when
// injection is off or the tool has no instruction mechanism (env var only).
func (i *Instance) identityNativeArgs(tool, codexHome string) []string {
	harness := canonicalSwitchHarness(tool)
	if harness == "" && strings.EqualFold(strings.TrimSpace(tool), "omp") {
		// omp is not a cross-harness switch destination yet, so
		// canonicalSwitchHarness does not name it, but it takes pi's
		// --append-system-prompt <file>. buildOMPCommand uses the
		// shell-string counterpart, ompIdentityFlag.
		harness = "omp"
	}
	// An SSH/sandboxed target has no env prefix in a launch plan to carry
	// the block variable, and the raw block would put newlines into the pane
	// command; only codex's single-line override fits (budget-checked).
	if i.identityRunsElsewhere() && harness != "codex" {
		return nil
	}
	switch harness {
	case "claude":
		_, file, ok := i.ensureIdentityFile()
		if !ok {
			return nil
		}
		return []string{"--append-system-prompt-file", file}
	case "codex":
		if strings.TrimSpace(codexHome) == "" {
			codexHome = getCodexHomeDir()
		}
		value, ok := i.codexIdentityOverride(codexHome, i.EffectiveWorkingDir())
		if !ok {
			return nil
		}
		return []string{"-c", value}
	case "pi", "omp":
		_, file, ok := i.ensureIdentityFile()
		if !ok {
			return nil
		}
		return []string{"--append-system-prompt", file}
	}
	return nil
}

// piIdentityFlag returns pi's `--append-system-prompt <file>` (pi reads a
// path argument as file contents) or "".
//
// SSH and sandboxed spawns pass the text itself (pi treats an argument that
// is not an existing file as literal text).
func (i *Instance) piIdentityFlag() string {
	if i.identityRunsElsewhere() {
		if _, ok := i.identityRemoteText(); ok {
			return " --append-system-prompt " + identityInlineText()
		}
		return ""
	}
	_, file, ok := i.ensureIdentityFile()
	if !ok {
		return ""
	}
	return " --append-system-prompt " + shellescape.Quote(file)
}

// ompIdentityFlag returns omp's `--append-system-prompt <file>` or "". It is
// the same flag as pi's, documented in can1357/oh-my-pi
// docs/cli-reference.md.
func (i *Instance) ompIdentityFlag() string {
	if i.identityRunsElsewhere() {
		return i.piIdentityFlag()
	}
	_, file, ok := i.ensureIdentityFile()
	if !ok {
		return ""
	}
	return " --append-system-prompt " + shellescape.Quote(file)
}

// geminiIdentityFlag returns gemini's `--include-directories <dir>` or "".
// The per-session directory contains GEMINI.md, which gemini loads as
// project memory next to the project's own context files.
//
// Folder trust: with gemini's folder trust enabled (its default) and no
// trust rule covering the identity root, gemini opens a "Do you trust the
// following folders" dialog at startup. That dialog swallows the initial
// message `agent-deck launch -m` types (verified live: the message is lost),
// so the flag is only emitted when geminiIdentityDirTrusted positively
// establishes that no dialog will appear. Otherwise the spawn falls back to
// the env-only layer (AGENTDECK_IDENTITY_FILE) and prints a one-line pane
// hint naming the rule to add; the second return value carries that hint.
func (i *Instance) geminiIdentityFlag() (flag string, hint string) {
	dir, _, ok := i.ensureIdentityFile()
	if !ok {
		return "", ""
	}
	root, err := IdentityDir()
	if err != nil {
		return "", ""
	}
	if !geminiIdentityDirTrusted(dir) {
		sessionLog.Info("gemini_identity_dir_untrusted",
			slog.String("instance_id", i.ID),
			slog.String("identity_root", root))
		// No double quotes here: the pane command is wrapped in bash -c "..."
		// and they would surface as literal backslashes in the pane.
		return "", fmt.Sprintf("gemini: agent-deck identity context skipped because %s is not a gemini-trusted folder; add a TRUST_FOLDER rule for it to %s, or set [launch] inject_identity = false",
			root, geminiTrustedFoldersPath())
	}
	return " --include-directories " + shellescape.Quote(dir), ""
}

// geminiUserDir mirrors gemini's own home resolution: $GEMINI_CLI_HOME
// replaces $HOME as the parent of the .gemini directory.
func geminiUserDir() string {
	if home := strings.TrimSpace(os.Getenv("GEMINI_CLI_HOME")); home != "" {
		return sandboxedToolDir("Gemini config dir (GEMINI_CLI_HOME)", filepath.Join(home, ".gemini"))
	}
	return GetGeminiConfigDir()
}

// geminiTrustedFoldersPath mirrors gemini's Storage.getTrustedFoldersPath.
func geminiTrustedFoldersPath() string {
	if p := strings.TrimSpace(os.Getenv("GEMINI_CLI_TRUSTED_FOLDERS_PATH")); p != "" {
		return p
	}
	return filepath.Join(geminiUserDir(), "trustedFolders.json")
}

// geminiFolderTrustEnabled reads security.folderTrust.enabled from gemini's
// user settings.json; absent or unreadable means gemini's default, true.
func geminiFolderTrustEnabled() bool {
	data, err := os.ReadFile(filepath.Join(geminiUserDir(), "settings.json"))
	if err != nil {
		return true
	}
	var settings struct {
		Security struct {
			FolderTrust struct {
				Enabled *bool `json:"enabled"`
			} `json:"folderTrust"`
		} `json:"security"`
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		return true
	}
	if settings.Security.FolderTrust.Enabled == nil {
		return true
	}
	return *settings.Security.FolderTrust.Enabled
}

// geminiIdentityDirTrusted reports whether adding dir to a gemini workspace
// is guaranteed not to raise the include-directory trust dialog: folder
// trust is off, or the longest trustedFolders.json rule covering dir grants
// trust. It re-implements gemini's LoadedTrustedFolders.isPathTrusted
// (longest rule wins; TRUST_PARENT applies to the rule's parent; DO_NOT_TRUST
// denies; no rule means "ask"). Any read/parse failure is treated as
// "would ask" so a misjudgement can only cost the injection, never the
// initial message.
func geminiIdentityDirTrusted(dir string) bool {
	if !geminiFolderTrustEnabled() {
		return true
	}
	data, err := os.ReadFile(geminiTrustedFoldersPath())
	if err != nil {
		return false
	}
	var rules map[string]string
	if err := json.Unmarshal(data, &rules); err != nil {
		return false
	}
	target := realPathOrSelf(dir)
	longest := -1
	verdict := ""
	for rulePath, level := range rules {
		effective := rulePath
		if level == "TRUST_PARENT" {
			effective = filepath.Dir(rulePath)
		}
		effective = realPathOrSelf(ExpandPath(effective))
		if !isPathWithin(effective, target) {
			continue
		}
		if len(rulePath) > longest {
			longest = len(rulePath)
			verdict = level
		}
	}
	return verdict == "TRUST_FOLDER" || verdict == "TRUST_PARENT"
}

// realPathOrSelf resolves symlinks (macOS /tmp -> /private/tmp) the way
// gemini's getRealPath does, falling back to the cleaned input.
func realPathOrSelf(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = p
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(real)
	}
	return filepath.Clean(abs)
}

// isPathWithin reports whether target equals parent or lies beneath it.
func isPathWithin(parent, target string) bool {
	parent = filepath.Clean(parent)
	target = filepath.Clean(target)
	if parent == target {
		return true
	}
	rel, err := filepath.Rel(parent, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
