package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/asheshgoplani/agent-deck/internal/tmuxutf8"
)

// resolveCLIAccountSlot validates the final command provenance before callers
// create worktrees or run setup scripts. Empty commands keep NewInstance's
// default shell; selecting a configured default tool here would change behavior.
func resolveCLIAccountSlot(explicitAccount, resolvedTool, resolvedCommand string, passthrough bool) (string, error) {
	candidate := session.Instance{
		Account:               strings.TrimSpace(explicitAccount),
		Tool:                  firstNonEmpty(resolvedTool, "shell"),
		Command:               resolvedCommand,
		SubcommandPassthrough: passthrough,
	}
	if candidate.Account == "" {
		candidate.InheritAccount()
	}
	return candidate.Account, candidate.ValidateAccount()
}

// defaultCLIAccountSlot applies [claude].default_account (#2895) to a new
// session created without --account or AGENTDECK_ACCOUNT, the same default
// the TUI's New Session dialog preselects. Claude sessions only; a group or
// parent conductor config_dir, or a slot no longer configured, leaves the
// session on inherit (session.DefaultAccountForNewSession). So does an
// ambient CLAUDE_CONFIG_DIR: a Claude session exports its account's dir, and
// a child it creates keeps that account, as before the default existed.
func defaultCLIAccountSlot(inst *session.Instance, parent *session.Instance) string {
	if inst == nil || !session.IsClaudeCompatible(inst.Tool) {
		return ""
	}
	if session.AmbientClaudeConfigDir() != "" {
		return ""
	}
	cfg, err := session.LoadUserConfig()
	if err != nil {
		return ""
	}
	// When the implicit ~/.claude has no login, fall back to a logged-in
	// account. With none, still create the session (headless scripts and
	// fixtures register sessions on hosts with no login, and extra stderr would
	// corrupt --json consumers); the TUI, an interactive flow, refuses.
	account, err := session.ResolveNewSessionAccount(cfg, inst.Tool, inst.GroupPath, parent)
	if err != nil {
		return ""
	}
	return account
}

// tmuxProbeTimeout bounds the plain-argv tmux probes the CLI fires to identify
// the caller's own session. These deliberately omit -L so tmux auto-routes via
// $TMUX (see the display-message entries in TestNoRawTmuxExec_OutsideAllowlist),
// which is why they cannot use tmux.OutputBounded — that helper always emits
// -L <name>. They still need a deadline: on tmux 3.0a a client leaks an epoll
// fd per event-loop iteration, and once it hits RLIMIT_NOFILE it spins at 100%
// CPU in EMFILE retries and never exits. These probes run on conductor-polled
// CLI paths, so an unbounded one accumulates wedged clients exactly like the
// cadence pollers in internal/tmux did.
const tmuxProbeTimeout = 3 * time.Second

// tmuxProbeBounded runs `tmux -u <args…>` under tmuxProbeTimeout and returns
// stdout. exec.CommandContext SIGKILLs a wedged client at the deadline; the
// WaitDelay bounds the post-kill stdio drain.
//
// The global `-u` is the #1867 fix, applied here for the same reason as in
// internal/tmux's tmuxArgs: every caller of this helper PARSES the bytes it
// returns. `#{pane_current_path}` in particular is arbitrary user text — a
// working directory with a non-ASCII component comes back with each such byte
// rewritten to "_" when the CLI's own locale is not UTF-8, which is the normal
// state for a conductor-invoked `agent-deck` under systemd/launchd. Prepending
// keeps the deliberate omission of -L (these probes auto-route via $TMUX; see
// tmuxProbeTimeout above) intact.
func tmuxProbeBounded(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), tmuxProbeTimeout)
	defer cancel()
	// These probes reach the server named by $TMUX, so they run that socket's
	// binary ([tmux.binaries]); a tmux client only talks to a server of its
	// own version.
	//
	// Trust: $TMUX only picks a key. Its socket base name is looked up in the
	// user's own [tmux.binaries] (config.toml); the binary run is that
	// configured path, or "tmux" resolved through the user's own PATH. Every
	// caller passes literal display-message argv, there is no shell.
	cmd := exec.CommandContext(ctx, tmuxBinaryForEnv(), tmuxutf8.Prepend(args)...) //nolint:gosec // G204/G702: binary is "tmux" or the user's own [tmux.binaries] path ($TMUX only selects the key), argv is literal probes, no shell
	cmd.WaitDelay = 2 * time.Second
	return cmd.Output()
}

// tmuxBinaryForEnv returns the tmux binary for the server $TMUX names.
func tmuxBinaryForEnv() string {
	socketPath, _, _ := strings.Cut(os.Getenv("TMUX"), ",")
	return tmux.BinaryForSocketPath(socketPath)
}

// guardedValueFlags are the flags checkFlagValueNotFlag will police: those whose
// value is a plain name and can never legitimately look like a flag.
//
// It is an ALLOWLIST on purpose. The first version of this check policed every
// value-taking flag, which broke the documented `--extra-arg --model
// --extra-arg opus` pass-through — for --extra-arg a flag-shaped value is the
// entire point, not a mistake (#1928). Only add a flag here when a leading dash
// in its value is always a user error.
var guardedValueFlags = map[string]bool{
	"account": true,
}

// checkFlagValueNotFlag reports a value-taking flag whose value was omitted and
// which therefore swallows the NEXT flag as its value (issue #1923).
//
// Go's flag package takes the token after a non-boolean flag unconditionally —
// it has no notion that the token is itself a flag — so `--account -q` binds
// the string "-q" to --account and -q never takes effect. That is invisible
// wherever the value is stored without validation: `add` records --account
// "captured verbatim" and treats an unknown name as a silent fall-through, so
// the session is created against the wrong account and only surfaces later as a
// quota error on an account the user never chose.
//
// The check is deliberately narrow: it fires only when the consumed value
// EXACTLY names a flag registered on this FlagSet. A value that merely starts
// with "-" is left alone, because a legitimate value may (a path, a negative
// number, a wrapper fragment); one that matches a real flag of this very
// command effectively never is.
//
// Returns nil when args are fine, so callers can pass it straight through.
func checkFlagValueNotFlag(fs *flag.FlagSet, args []string) error {
	known := make(map[string]bool)
	boolFlags := make(map[string]bool)
	fs.VisitAll(func(f *flag.Flag) {
		known[f.Name] = true
		if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
			boolFlags[f.Name] = true
		}
	})

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return nil // everything after this is positional
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			continue
		}
		name := strings.TrimLeft(arg, "-")
		if strings.Contains(name, "=") || boolFlags[name] || !known[name] {
			continue
		}
		if !guardedValueFlags[name] {
			continue
		}
		// Read the following token, if there is one. Assigned inside the bounds
		// check rather than after it so the indexing is locally provable — an
		// `i+1 >= len(args)` guard followed by args[i+1] reads as an unchecked
		// index to gosec (G602).
		next := ""
		if i+1 < len(args) {
			next = args[i+1]
		}
		if next == "" {
			continue // nothing follows; flag.Parse reports the missing value
		}
		if !strings.HasPrefix(next, "-") || next == "-" {
			i++ // ordinary value; skip it so it is not re-examined as a flag
			continue
		}
		if nextName := strings.TrimLeft(next, "-"); known[nextName] {
			return fmt.Errorf(
				"-%s needs a value, but the next argument is the flag %s.\n"+
					"  Either give -%s its value, or move %s elsewhere.\n"+
					"  (If %q really is the value you want, pass -%s=%s.)",
				name, next, name, next, next, name, next)
		}
	}
	return nil
}

// normalizeArgs reorders args so flags come before positional arguments.
// Go's flag package stops parsing at the first non-flag argument, which means
// "session show my-title --json" silently ignores --json. This function
// moves all flags to the front so they get parsed correctly.
func normalizeArgs(fs *flag.FlagSet, args []string) []string {
	// Build set of known boolean flags (don't need a value argument)
	boolFlags := make(map[string]bool)
	fs.VisitAll(func(f *flag.Flag) {
		if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
			boolFlags[f.Name] = true
		}
	})

	var flags, positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]

		// "--" terminates flag processing. It is kept in front of the
		// positionals so fs.Parse also stops there, and a positional that
		// starts with "-" (a chat message, say) stays a positional.
		if arg == "--" {
			positional = append(append([]string{"--"}, positional...), args[i+1:]...)
			break
		}

		if strings.HasPrefix(arg, "-") && arg != "-" {
			flags = append(flags, arg)

			// Determine flag name (strip leading dashes)
			name := strings.TrimLeft(arg, "-")

			// Handle --flag=value (value is part of the arg, nothing to move)
			if strings.Contains(name, "=") {
				continue
			}

			// If it's not a bool flag, the next arg is its value
			if !boolFlags[name] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
		} else {
			positional = append(positional, arg)
		}
	}
	return append(flags, positional...)
}

// helpRequested reports whether an argument list contains an unambiguous help
// flag. Bare "help" is intentionally not recognized here: it can be a session,
// remote, workspace, or other user-supplied value. Dispatchers that expose a
// help command recognize it explicitly in their command-position switch.
func helpRequested(args []string) bool {
	for _, arg := range args {
		if arg == "--help" || arg == "-h" {
			return true
		}
	}
	return false
}

// flagHelpRequested reports whether args ask the flag package for help
// (-h, -help, --h or --help) before a "--" terminator.
func flagHelpRequested(args []string) bool {
	for _, arg := range args {
		switch arg {
		case "--":
			return false
		case "-h", "-help", "--h", "--help":
			return true
		}
	}
	return false
}

// helpOutput picks the stream for a command's usage text. An explicit help
// request is an answer: it goes to stdout and the command exits 0, so a
// caller that reads stdout on success (the macOS app's capability probes)
// sees it. Usage printed for a usage error goes to stderr.
func helpOutput(args []string, stdout, stderr io.Writer) io.Writer {
	if flagHelpRequested(args) {
		return stdout
	}
	return stderr
}

// routeFlagHelp sends a FlagSet's usage to stdout for an explicit help
// request. A FlagSet whose output was redirected elsewhere (for example
// io.Discard) keeps it.
func routeFlagHelp(fs *flag.FlagSet, args []string) {
	if fs.Output() == os.Stderr {
		fs.SetOutput(helpOutput(args, os.Stdout, os.Stderr))
	}
}

// hooksHelpRequested preserves bare help for hook subcommands, which accept
// no positional values. Other command families must keep help usable as data.
func hooksHelpRequested(args []string) bool {
	if helpRequested(args) {
		return true
	}
	for _, arg := range args {
		if arg == "help" {
			return true
		}
	}
	return false
}

// firstNonEmpty returns the first non-empty string after trimming whitespace.
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// resolveSessionCommand normalizes the user-provided --cmd/-c input.
//
// Behavior:
//   - Plain tool name (e.g. "claude", "codex"): use built-in/default command.
//   - Tool with extra *flags* (e.g. "codex --dangerously-bypass-approvals-and-sandbox"):
//     keep tool detection but forward extra args via wrapper so they are not lost.
//   - Tool with a *known* claude/codex *subcommand* (e.g. "claude remote-control --name X",
//     "codex mcp list"): agent-deck's injected flags (--session-id, permission mode, …)
//     are only valid on the plain interactive invocation, never after a subcommand —
//     see #1800, where injecting them before "remote-control" silently turned it into a
//     positional argument of a different program. Run the line as-is instead of
//     guessing where flags belong.
//   - Claude wrapper with its own arguments: preserve the entire command.
//   - Generic shell command: keep full command as-is.
//   - Explicit wrapper always wins.
//
// The subcommand check is a fixed, explicit allowlist (claudeKnownSubcommands /
// codexKnownSubcommands) rather than "any non-flag-shaped first token" — an early
// version of this fix used that broader heuristic and it misfired on an ordinary
// positional prompt (e.g. `-c 'claude "review this repo"'`): the prompt's first
// token isn't flag-shaped either, so it was wrongly routed through the no-injection
// path and silently lost --session-id / permission-mode, which a plain
// flags-then-prompt claude invocation had always gotten correctly before #1821.
// Only claude and codex are covered because they're the only builtins whose own
// command builders inject flags *inside* the wrapper substitution point (ahead of
// any trailing subcommand text); every other tool's flags (e.g. a custom
// [tools.X].dangerous_flag) are appended at the very end of the fully-built
// command by buildGenericCommand, so wrapper-suffix ordering never misplaces them
// — a custom tool's subcommand-shaped --cmd (e.g. "reviewbot serve") correctly
// keeps using the wrapper-suffix path below and needs no special-casing.
//
// Returns a non-nil err only when the extra-args portion of rawCommand can't be
// tokenized unambiguously (e.g. an unterminated quote) — in that case agent-deck
// refuses to guess flag placement rather than silently building a broken command.
// isSubcommandPassthrough reports whether toolName/command/wrapper came from
// the no-flag-injection passthrough branch below (Tool="shell", the raw
// command run verbatim). Callers must propagate it onto the created
// Instance's SubcommandPassthrough field — see that field's doc for why:
// it's the only thing that lets buildShellPassthroughCommand (instance.go)
// tell "this session's command was explicitly validated as a claude/codex
// subcommand invocation" apart from "an ordinary Tool==shell command that
// merely mentions claude/codex" at spawn time (Claude review, PR #1821 HIGH #1).
func resolveSessionCommand(rawCommand, explicitWrapper string) (toolName, command, wrapper, note string, isSubcommandPassthrough bool, err error) {
	raw := strings.TrimSpace(rawCommand)
	wrapper = strings.TrimSpace(explicitWrapper)
	if raw == "" {
		return "", "", wrapper, "", false, nil
	}

	// walk defect #5: "shell" isn't a real tool id. MatchTool's builtin
	// detectors never recognize it, so it falls to the generic "shell"
	// fallback with the raw text as the literal command — `bash -c 'shell'`,
	// which fails with "shell: command not found". A plain shell session is
	// already what an empty --cmd produces (NewInstance's default Tool, and
	// the TUI's first preset button); accept "shell" as that same alias.
	// "shell" is a reserved built-in name (builtins.go), so it can never be
	// shadowed by a [tools.shell] override — there is no competing meaning.
	if strings.EqualFold(raw, "shell") {
		return "", "", wrapper, "", false, nil
	}

	toolName = detectTool(raw)
	// Keep a wrapper path with spaces intact before splitting off extra
	// arguments. Store it quoted so restarts need no filesystem lookup.
	if toolName == "claude" {
		if executable := session.ClaudeLaunchWrapper(toolName, raw); executable != "" {
			return toolName, executable, wrapper, "", false, nil
		}
	}
	base, extra := splitFirstWord(raw)

	// No explicit wrapper provided and command looks like "tool arg1 arg2".
	if wrapper == "" && extra != "" {
		baseTool := detectTool(base)
		if baseTool != "shell" {
			// Keep the full wrapper invocation. Folding the suffix would
			// hide its selectors from the launch and ownership checks.
			if base != "claude" && session.IsClaudeCompatible(baseTool) {
				if def := session.GetToolDef(baseTool); def != nil {
					raw = def.Command + " " + extra
				}
				return baseTool, raw, "", "", false, nil
			}
			tokens, tokenizeErr := splitShellTokens(extra)
			if tokenizeErr != nil {
				return "", "", "", "", false, fmt.Errorf(
					"could not parse extra arguments in --cmd %q (%v); agent-deck refuses "+
						"to guess where its flags belong when quoting is ambiguous — use "+
						"--wrapper to control placement explicitly, or wrap the whole "+
						"command yourself (e.g. bash -c '...')",
					raw, tokenizeErr)
			}

			// Only route through the no-flag-injection passthrough when the
			// first extra token is a REAL, known claude/codex subcommand —
			// see the allowlist rationale in the function doc above. The
			// length guard is defensive: today `extra` is non-empty so
			// splitShellTokens always yields at least one token, but a
			// future tokenizer change (e.g. treating a bare `''` as
			// producing no token) must not turn this into a panic.
			if len(tokens) > 0 && isKnownSubcommandToken(baseTool, tokens[0]) {
				toolName = "shell"
				command = raw
				note = fmt.Sprintf(
					"detected subcommand-shaped argument %q after tool '%s' — running "+
						"the command as-is with no session/permission flag injection "+
						"(those flags aren't valid after a subcommand)",
					tokens[0], base)
				return toolName, command, wrapper, note, true, nil
			}

			toolName = baseTool
			if toolDef := session.GetToolDef(toolName); toolDef != nil {
				command = toolDef.Command
			} else {
				command = base
			}
			wrapper = strings.TrimSpace("{command} " + extra)
			note = fmt.Sprintf("parsed --cmd as tool '%s' and forwarded extra args via wrapper", toolName)
			return toolName, command, wrapper, note, false, nil
		}
	}

	if toolDef := session.GetToolDef(toolName); toolDef != nil {
		command = toolDef.Command
	} else {
		command = raw
	}
	return toolName, command, wrapper, note, false, nil
}

// claudeKnownSubcommands / codexKnownSubcommands are the real CLI subcommands
// of the two builtins whose own command builders inject agent-deck flags
// (--session-id, permission-mode, --yolo, --model, …) ahead of any trailing
// text. A --cmd whose first extra-args token exactly matches one of these
// gets routed through unmodified instead of via wrapper-suffix flag
// injection (#1800). This is deliberately a fixed, maintained list rather
// than "anything that isn't flag-shaped" — see resolveSessionCommand's doc.
// A future claude/codex subcommand not yet listed here falls back to the
// wrapper-suffix path and can still reproduce #1800's ordering bug; that is
// an accepted, bounded gap (same trade-off already accepted for a root flag
// preceding a subcommand, e.g. "claude --debug remote-control") in exchange
// for never misrouting an ordinary positional prompt.
//
// Canonical subcommand source: `claude --help` (Claude Code CLI top-level
// command list) as of the claude version this repo currently targets —
// cross-check there when adding a new one.
var claudeKnownSubcommands = map[string]bool{
	"mcp":            true,
	"plugin":         true,
	"install":        true,
	"remote-control": true,
	"update":         true,
	"doctor":         true,
	"config":         true,
}

// Canonical subcommand source: `codex --help` (Codex CLI top-level command
// list) as of the codex version this repo currently targets — cross-check
// there when adding a new one. This is a fixed, maintained list (see the
// doc comment above); it is only ever as complete as the day it was last
// checked against `codex --help`, so a native subcommand added upstream
// after that will fall back to the wrapper-suffix path until it's added
// here (accepted, bounded gap — see the doc comment above). "fork" added
// per Codex review, PR #1821 P2: it was missing, so `-c "codex fork ..."`
// still had agent-deck's flags injected ahead of it.
var codexKnownSubcommands = map[string]bool{
	"mcp":    true,
	"exec":   true,
	"login":  true,
	"logout": true,
	"apply":  true,
	"resume": true,
	"fork":   true,
}

// isKnownSubcommandToken reports whether tok is a real subcommand of the
// given builtin tool. Returns false for any tool other than claude/codex —
// see resolveSessionCommand's doc for why only those two need this check.
func isKnownSubcommandToken(tool, tok string) bool {
	switch tool {
	case "claude":
		return claudeKnownSubcommands[tok]
	case "codex":
		return codexKnownSubcommands[tok]
	default:
		return false
	}
}

// splitShellTokens performs minimal POSIX-ish tokenization of s: splits on
// whitespace, honors single/double quoting, and backslash-escapes the
// following character outside single quotes. It exists so resolveSessionCommand
// can inspect the *first* extra-args token without a full shell parser. It
// returns an error on an unterminated quote so callers can distinguish
// "genuinely ambiguous input" from "just didn't need quoting" — used to
// REFUSE rather than guess (#1800).
func splitShellTokens(s string) ([]string, error) {
	var tokens []string
	var cur strings.Builder
	haveToken := false
	inSingle, inDouble := false, false

	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case inSingle:
			if c == '\'' {
				inSingle = false
			} else {
				cur.WriteByte(c)
			}
		case inDouble:
			if c == '"' {
				inDouble = false
			} else if c == '\\' && i+1 < len(s) && strings.ContainsRune(`"\$`+"`", rune(s[i+1])) {
				i++
				cur.WriteByte(s[i])
			} else {
				cur.WriteByte(c)
			}
		case c == '\'':
			inSingle = true
			haveToken = true
		case c == '"':
			inDouble = true
			haveToken = true
		case c == '\\' && i+1 < len(s):
			i++
			cur.WriteByte(s[i])
			haveToken = true
		case c == '\\':
			// Trailing unescaped backslash with nothing after it — ambiguous
			// (is it a literal backslash or an incomplete escape?). REFUSE
			// rather than silently emit it as a literal token (#1800: the
			// contract is to refuse when quoting/escaping is ambiguous, not
			// guess).
			return nil, fmt.Errorf("trailing unescaped backslash")
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			if haveToken {
				tokens = append(tokens, cur.String())
				cur.Reset()
				haveToken = false
			}
		default:
			cur.WriteByte(c)
			haveToken = true
		}
	}

	if inSingle || inDouble {
		return nil, fmt.Errorf("unterminated quote")
	}
	if haveToken {
		tokens = append(tokens, cur.String())
	}
	return tokens, nil
}

func splitFirstWord(raw string) (string, string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", ""
	}
	for i, r := range s {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			return s[:i], strings.TrimSpace(s[i+1:])
		}
	}
	return s, ""
}

// resolveGroupSelection picks the group for a new session using a fixed
// priority order. Priority (issue #972):
//  1. Explicit -g/--group always wins.
//  2. inheritGroup (launch --inherit-group): the parent-session group wins
//     over the cwd-derived group. This keeps a fanned-out fleet co-located
//     with its parent even when each child runs in its own worktree
//     (e.g. .worktrees/<branch>, whose leaf folder would otherwise derive a
//     junk per-branch group). Opt-in so it never regresses #972's conductor
//     case, which relies on the cwd-derived group winning by default.
//  3. Otherwise the cwd-derived project group wins.
//  4. Parent-session group is the fallback only when no cwd-derived group is
//     available (e.g. an empty project path mapping).
//
// Prior to #972 step 3 did not exist, so every conductor-spawned child
// silently inherited the conductor's `conductor` group.
func resolveGroupSelection(currentGroup, cwdDerivedGroup, parentGroup string, explicitGroupProvided, inheritGroup bool) string {
	if explicitGroupProvided {
		return currentGroup
	}
	if inheritGroup && parentGroup != "" {
		return parentGroup
	}
	if cwdDerivedGroup != "" {
		return cwdDerivedGroup
	}
	return parentGroup
}

// shouldInheritParentGroup decides whether a parented `launch` with no explicit
// -g should adopt the parent's group (i.e. behave as if --inherit-group was
// passed). It is the auto-default that makes a fanned-out fleet land with its
// parent without anyone remembering the flag.
//
// Priority:
//  1. An explicit -g always wins — never auto-inherit over a deliberate group.
//  2. --inherit-group set → inherit.
//  3. Otherwise inherit when the child path is a git LINKED worktree. A
//     worktree's path-derived group is junk (the branch leaf, or `worktrees`),
//     so a worktree child almost always belongs with its parent. This is the
//     load-bearing fix: fleets fan out into worktrees, and they should stay
//     co-located by default.
//
// pathIsLinkedWorktree is a thunk so the (process-spawning) git probe runs only
// when steps 1–2 didn't already decide — and stays trivially unit-testable.
// #972 is preserved: conductor children launch into separate REAL repos (main
// working trees, not linked worktrees), so this returns false for them and the
// cwd-derived project group still wins.
func shouldInheritParentGroup(explicitGroupProvided, inheritGroupFlag bool, pathIsLinkedWorktree func() bool) bool {
	if explicitGroupProvided {
		return false
	}
	if inheritGroupFlag {
		return true
	}
	return pathIsLinkedWorktree()
}

// resolveAddPath resolves the user-provided positional path arg for `agent-deck add`.
// Also used by `agent-deck session move` (#1706): both take a user-supplied
// positional project path and must resolve it the same way.
// Handles ".", "~", "~/foo", "$VAR/foo", and relative/absolute paths uniformly.
// session.ExpandPath runs first so a literal tilde from a non-expanding shell
// (e.g. SSH-driven invocation) reaches a real home directory before Abs.
func resolveAddPath(rawPathArg string) (string, error) {
	if rawPathArg == "." {
		return os.Getwd()
	}
	return filepath.Abs(session.ExpandPath(rawPathArg))
}

// resolveSSHAddPaths applies `agent-deck add`'s --ssh path-routing rule: the
// project lives on the remote host, so the resolved positional path is never
// a local path to validate or launch tmux in.
//
// An explicitly given positional path (explicitPathProvided) names the
// REMOTE working directory, unless an explicit --remote-path was already
// given, which always wins (matching the documented
// `add --ssh <host> --remote-path <path>` pattern). Without this routing, a
// positional path given alongside --ssh (e.g. `add <remote-worktree-path>
// --ssh <host>`) was silently misused as the session's local ProjectPath
// placeholder while remotePath stayed empty, so the actual SSH-wrapped
// launch command never `cd`'d into the intended remote directory: the
// session launched in the SSH login shell's default directory instead of the
// registered worktree. Fixes asheshgoplani/agent-deck#1711 / #1710.
//
// rawPositionalPath must be the RAW positional argument, taken before
// resolveAddPath runs session.ExpandPath + filepath.Abs on it: those
// resolutions describe the controller machine, not the remote host, so
// running them here would rewrite `~/x` or `./x` into a local filesystem
// path (e.g. the controller's home directory or CWD) and ship that local
// path to the remote shell as the session's working directory. wrapForSSH
// also single-quotes SSHRemotePath verbatim before handing it to the remote
// shell, so a stored `~/x` or `$VAR/x` reaches the remote host inert (the
// remote shell does not expand a quoted `~` or `$VAR`); a non-absolute
// remote path can never resolve correctly today, so it is refused outright
// rather than stored and silently misinterpreted.
//
// Returns the local placeholder path (always CWD for --ssh sessions, used
// only for local bookkeeping such as tmux pane naming, never launched into)
// and the resolved remote path to store as Instance.SSHRemotePath.
func resolveSSHAddPaths(explicitPathProvided bool, rawPositionalPath, explicitRemotePath string) (localPlaceholder, remotePath string, err error) {
	localPlaceholder, err = os.Getwd()
	if err != nil {
		return "", "", err
	}
	remotePath = explicitRemotePath
	if explicitPathProvided && remotePath == "" {
		if !strings.HasPrefix(rawPositionalPath, "/") {
			return "", "", fmt.Errorf("--ssh remote path must be absolute (got %q); "+
				"agent-deck cannot resolve %q against the remote host's filesystem "+
				"(no local ~ or $VAR expansion applies there)", rawPositionalPath, rawPositionalPath)
		}
		remotePath = rawPositionalPath
	}
	return localPlaceholder, remotePath, nil
}

// CLIOutput handles consistent output formatting across all CLI commands
type CLIOutput struct {
	jsonMode  bool
	quietMode bool
}

// NewCLIOutput creates a new CLI output handler
func NewCLIOutput(jsonMode, quietMode bool) *CLIOutput {
	return &CLIOutput{
		jsonMode:  jsonMode,
		quietMode: quietMode,
	}
}

// Success prints a success message or JSON response
func (c *CLIOutput) Success(message string, data interface{}) {
	if c.quietMode {
		return
	}
	if c.jsonMode {
		c.printJSON(data)
		return
	}
	fmt.Printf("%s %s\n", successSymbol, message)
}

// QuietNotice prints message on stderr in quiet mode only (Success already
// printed it otherwise): a quiet caller still learns an outcome that is not
// the plain success its silence stands for (issue #2481).
func (c *CLIOutput) QuietNotice(message string) {
	if c.quietMode {
		fmt.Fprintln(os.Stderr, message)
	}
}

// Error prints an error message or JSON error response
func (c *CLIOutput) Error(message string, code string) {
	c.ErrorWithData(message, code, nil)
}

// ErrorWithData prints an error message or JSON error response with extra
// machine-checkable fields merged into the JSON payload (e.g. the `delivery`
// status of `session send`, issue #1413). The reserved success/error/code
// keys always win over extra entries.
func (c *CLIOutput) ErrorWithData(message string, code string, extra map[string]interface{}) {
	if c.jsonMode {
		payload := make(map[string]interface{})
		for k, v := range extra {
			payload[k] = v
		}
		payload["success"] = false
		payload["error"] = message
		payload["code"] = code
		c.printJSON(payload)
		return
	}
	fmt.Fprintf(os.Stderr, "Error: %s\n", message)
}

// Print prints data (human-readable or JSON)
func (c *CLIOutput) Print(humanOutput string, jsonData interface{}) {
	if c.quietMode {
		return
	}
	if c.jsonMode {
		c.printJSON(jsonData)
		return
	}
	fmt.Print(humanOutput)
}

// printJSON marshals and prints JSON data
func (c *CLIOutput) printJSON(data interface{}) {
	output, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: failed to format JSON: %v\n", err)
		exitCLI(1)
	}
	fmt.Println(string(output))
}

// Symbols for human-readable output
const (
	successSymbol = "✓"
	errorSymbol   = "✕"
	bulletSymbol  = "•"
)

// Error codes
const (
	ErrCodeNotFound         = "NOT_FOUND"
	ErrCodeAlreadyExists    = "ALREADY_EXISTS"
	ErrCodeAmbiguous        = "AMBIGUOUS"
	ErrCodeInvalidOperation = "INVALID_OPERATION"
	ErrCodeGroupNotEmpty    = "GROUP_NOT_EMPTY"
	ErrCodeMCPNotAvailable  = "MCP_NOT_AVAILABLE"
	// ErrCodeDeliveryFailed: `session send` typed the message but could not
	// confirm submission (delivery=typed_not_submitted, issue #1413).
	ErrCodeDeliveryFailed = "DELIVERY_FAILED"
	// ErrCodeConsentRequired: `config set` refused to turn on a key that
	// needs explicit consent (--yes or an interactive yes).
	ErrCodeConsentRequired = "CONSENT_REQUIRED"
	// ErrCodeBudgetExceeded: a [costs.budgets] limit that applies to the
	// target is spent, so the send or wake was refused before typing.
	ErrCodeBudgetExceeded = "BUDGET_EXCEEDED"
)

// ResolveSession finds the session an <id|title> argument names: by id, title
// or id prefix (matchSessionRef), then by conductor name and by path.
// Returns the matched session or nil with an error message
func ResolveSession(identifier string, instances []*session.Instance) (*session.Instance, string, string) {
	if identifier == "" {
		return nil, "session identifier is required", ErrCodeNotFound
	}

	var matches []*session.Instance

	// An identifier written in the explicit [user@]host:/path form is answered
	// by where sessions RUN, ahead of every other rule.
	//
	// That form is what the ambiguity messages below print and tell the user to
	// retype. A title is free text, so a session titled "bob@host-b:/opt/app-b"
	// could shadow the session actually running at that location — the
	// supposedly unambiguous answer selecting the wrong session. A session
	// cannot occupy a location by accident, so the location is the stronger
	// claim on this syntax.
	//
	// It yields when nothing runs at the named location: the identifier can then
	// only have meant a title or an ID, so no existing session becomes
	// unaddressable because of the precedence.
	if want, explicit := session.ParseLocation(identifier); explicit {
		var locationMatches []*session.Instance
		for _, inst := range instances {
			if session.LocationOf(inst) == want {
				locationMatches = append(locationMatches, inst)
			}
		}
		if len(locationMatches) == 1 {
			return locationMatches[0], "", ""
		}
		if len(locationMatches) > 1 {
			return nil, fmt.Sprintf("location '%s' has multiple sessions:\n  - %s\nUse title or ID to specify.",
				identifier, strings.Join(describeLocations(locationMatches), "\n  - ")), ErrCodeAmbiguous
		}
	}

	// The id and the title go through the one rule every command shares
	// (matchSessionRef): exact id, exact title, unique id prefix, then the
	// title ignoring case and leading decoration.
	//
	// A tie is reported rather than settled by taking the first: duplicate
	// detection is location-aware, so one title at two DIFFERENT locations is a
	// state the CLI creates by design (two `add --ssh` runs from one controller
	// directory without -t keep the same directory-derived title). Returning the
	// first holder made `session <title> stop` act on an arbitrary one of two
	// sessions on two different hosts, silently. A title is what every
	// documented workflow types, so it gets the same ambiguity report the
	// location branch gives — naming each location, which is how the user
	// addresses the one they meant.
	index, tied, tiedOn := matchSessionRef(identifier, len(instances),
		func(i int) string { return instances[i].ID },
		func(i int) string { return instances[i].Title })
	// "conductor-<name>" names the conductor by identity (see below) unless a
	// session has exactly that id or title: a title that matches only after
	// folding ("Conductor-ops", a decorated worker) does not take the name
	// away from the conductor.
	exact := func(i int) bool { return instances[i].ID == identifier || instances[i].Title == identifier }
	if (index >= 0 && !exact(index)) || (tiedOn == sessionRefTiedTitle && !exact(tied[0])) {
		if inst := conductorNamedByTitle(identifier, instances); inst != nil {
			return inst, "", ""
		}
	}
	if index >= 0 {
		return instances[index], "", ""
	}
	for _, i := range tied {
		matches = append(matches, instances[i])
	}
	switch tiedOn {
	case sessionRefTiedTitle:
		return nil, fmt.Sprintf("title '%s' is held by multiple sessions:\n  - %s\nUse the session ID, or rename one of them.",
			identifier, strings.Join(describeLocations(matches), "\n  - ")), ErrCodeAmbiguous
	case sessionRefTiedID:
		var names []string
		for _, m := range matches {
			id := m.ID
			if len(id) > 12 {
				id = id[:12]
			}
			names = append(names, fmt.Sprintf("%s (%s)", m.Title, id))
		}
		return nil, fmt.Sprintf("'%s' matches multiple sessions:\n  - %s\nUse full ID or more specific title.",
			identifier, strings.Join(names, "\n  - ")), ErrCodeAmbiguous
	}

	// "conductor-<name>" with no exact title or ID match addresses the
	// conductor by identity (stored name, else a decorated title). Out-of-
	// process callers — the generated heartbeat script, conductor bridge.py,
	// user scripts — address a conductor by its canonical title, which stops
	// matching once the title is decorated (the voice daemon's "🎙 ") or the
	// conductor is renamed.
	if inst := conductorNamedByTitle(identifier, instances); inst != nil {
		return inst, "", ""
	}

	// Try location match - collect all sessions that RUN at this location.
	// Location, not ProjectPath: an --ssh session stores a local placeholder in
	// ProjectPath, so the remote path it really runs at was unaddressable while
	// the placeholder matched every remote session at once (#1852 site 1).
	var pathMatches, localPathMatches []*session.Instance
	for _, inst := range instances {
		if instanceAtLocationIdentifier(inst, identifier) {
			pathMatches = append(pathMatches, inst)
			if session.LocationOf(inst).IsLocal() {
				localPathMatches = append(localPathMatches, inst)
			}
		}
	}

	// A BARE path resolves against local sessions first. Making a bare path
	// match SSHRemotePath is what lets `agent-deck session /srv/app-a` reach the
	// remote session running there (#1852 site 1), but remote paths routinely
	// mirror local ones — and `agent-deck <path>` is the documented way to
	// address the session in the current directory, so registering an unrelated
	// remote session at the same absolute path must not take that away. A path
	// typed on THIS machine means this machine; the remote session at it stays
	// addressable through the explicit [user@]host:/path form handled above.
	if len(localPathMatches) > 0 {
		pathMatches = localPathMatches
	}

	if len(pathMatches) == 1 {
		return pathMatches[0], "", ""
	}

	if len(pathMatches) > 1 {
		return nil, fmt.Sprintf("path '%s' has multiple sessions:\n  - %s\nUse title or ID to specify.",
			identifier, strings.Join(describeLocations(pathMatches), "\n  - ")), ErrCodeAmbiguous
	}

	return nil, fmt.Sprintf("session '%s' not found", identifier), ErrCodeNotFound
}

// conductorNamedByTitle returns the conductor that "conductor-<name>" names
// by identity (stored name, else a decorated title), or nil.
func conductorNamedByTitle(identifier string, instances []*session.Instance) *session.Instance {
	name, ok := strings.CutPrefix(identifier, session.ConductorSessionTitlePrefix)
	if !ok || name == "" {
		return nil
	}
	return session.FindConductorInstance(instances, name)
}

// GetCurrentSessionID returns the last part of the calling agent-deck tmux
// session name, or "" outside one. That part is a random suffix, not the
// session ID: use it only as an "inside agent-deck" signal, and resolve the
// session itself with instanceOwningTmuxName.
func GetCurrentSessionID() string {
	sessionName := currentAgentDeckTmuxName()
	if sessionName == "" {
		return ""
	}

	// Extract ID (last part after final underscore)
	parts := strings.Split(sessionName, "_")
	if len(parts) < 3 {
		return ""
	}

	// ID is the last part
	return parts[len(parts)-1]
}

// currentAgentDeckTmuxName returns the calling tmux session's name when it is
// an agent-deck one (agentdeck_<title>_<suffix>), else "".
func currentAgentDeckTmuxName() string {
	// Check if we're in tmux
	if os.Getenv("TMUX") == "" {
		return ""
	}

	// Get current tmux session name (bounded — see tmuxProbeTimeout)
	output, err := tmuxProbeBounded("display-message", "-p", "#S")
	if err != nil {
		return ""
	}

	sessionName := strings.TrimSpace(string(output))
	if !strings.HasPrefix(sessionName, "agentdeck_") {
		return ""
	}
	return sessionName
}

// ResolveSessionOrCurrent resolves a session by identifier, or uses current session if empty.
// The current session is $AGENTDECK_INSTANCE_ID, else the instance that owns the
// calling tmux session. The tmux name ends in a random suffix, not the session
// ID, so it is matched whole rather than parsed.
func ResolveSessionOrCurrent(identifier string, instances []*session.Instance) (*session.Instance, string, string) {
	if identifier != "" {
		return ResolveSession(identifier, instances)
	}
	if id := strings.TrimSpace(os.Getenv("AGENTDECK_INSTANCE_ID")); id != "" {
		return ResolveSession(id, instances)
	}
	name := currentAgentDeckTmuxName()
	if name == "" {
		return nil, "no session specified and not inside an agent-deck session", ErrCodeNotFound
	}
	if inst := instanceOwningTmuxName(name, instances); inst != nil {
		return inst, "", ""
	}
	return nil, fmt.Sprintf("no session owns the current tmux session %q", name), ErrCodeNotFound
}

// instanceOwningTmuxName returns the instance whose tmux session is named
// exactly name, or nil. The name ends in a random suffix, not the session ID,
// so callers that only know the tmux name must match it whole.
func instanceOwningTmuxName(name string, instances []*session.Instance) *session.Instance {
	if name == "" {
		return nil
	}
	for _, inst := range instances {
		if ts := inst.GetTmuxSession(); ts != nil && ts.Name == name {
			return inst
		}
	}
	return nil
}

// StatusSymbol returns the symbol for a status
func StatusSymbol(status session.Status) string {
	switch status {
	case session.StatusRunning:
		return "●"
	case session.StatusWaiting:
		return "◐"
	case session.StatusIdle:
		return "○"
	case session.StatusError:
		return "✕"
	case session.StatusStopped:
		return "■"
	default:
		return "?"
	}
}

// StatusString returns the string representation of a status
func StatusString(status session.Status) string {
	switch status {
	case session.StatusRunning:
		return "running"
	case session.StatusWaiting:
		return "waiting"
	case session.StatusIdle:
		return "idle"
	case session.StatusError:
		return "error"
	case session.StatusStarting:
		return "starting"
	case session.StatusStopped:
		return "stopped"
	case session.StatusQueued:
		return "queued"
	default:
		return "unknown"
	}
}

// SubstateLabel returns a short human label for an additive Honest-Status-v2
// substate, or "" when there is no distinct refinement to show. Used by the
// verbose CLI status output (and mirrored in the TUI) so a supervisor can tell
// a dead-model no-op loop apart from a genuinely-running session.
func SubstateLabel(sub session.Substate) string {
	switch sub {
	case session.SubstateModelUnavailable:
		return "model unavailable"
	case session.SubstateAuth401:
		return "auth (login)"
	case session.SubstateUsageLimit:
		return "usage limit"
	case session.SubstateModelLimit:
		return "model limit"
	case session.SubstateAccountBlocked:
		return "account blocked (org disabled)"
	case session.SubstateIdleAtEmptyPrompt:
		return "idle at prompt"
	case session.SubstateInteractiveMenu:
		return "awaiting menu choice"
	case session.SubstateBackgroundWork:
		return "background work in flight"
	case session.SubstateRunning:
		return "working"
	case session.SubstateHookLag:
		return "turn done, hook lagging"
	case session.SubstateProcessExited:
		return "process exited"
	default:
		return ""
	}
}

// isLimitSubstate reports whether sub is one of the transcript-derived limit
// substates, whose substate_detail names what the session is waiting on.
func isLimitSubstate(sub session.Substate) bool {
	switch sub {
	case session.SubstateUsageLimit, session.SubstateModelLimit, session.SubstateAccountBlocked:
		return true
	}
	return false
}

// TruncateID returns a shortened ID for display
func TruncateID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// FormatPath shortens a path by replacing home directory with ~.
// Only HOME itself or paths under HOME/ are shortened: with HOME=/home/ash,
// /home/ashesh/repo must not become ~esh/repo.
func FormatPath(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}
	if path == home || strings.HasPrefix(path, home+string(os.PathSeparator)) {
		return "~" + path[len(home):]
	}
	return path
}

// mcpProxySocketArg returns the socket path of `agent-deck mcp-proxy
// <socket-path>` (args[0] is the subcommand). ok is false when the path is
// missing, so a short argument list never reaches the index.
func mcpProxySocketArg(args []string) (string, bool) {
	if len(args) >= 2 {
		return args[1], true
	}
	return "", false
}
