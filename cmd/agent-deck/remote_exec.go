package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/slashcmd"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

// remoteCommandArgs accepts only commands with a meaningful server-side scope.
// In particular, a typo can never fall through into a local command handler.
func remoteCommandArgs(args []string) ([]string, error) {
	if len(args) > 0 {
		switch args[0] {
		case "list", "status", "health", "add", "launch":
			return append([]string(nil), args...), nil
		case "remote":
			if len(args) > 1 && (args[1] == "list" || args[1] == "ls") {
				return append([]string(nil), args...), nil
			}
		case "show", "output", "send":
			return append([]string{"session"}, args...), nil
		case "session":
			if len(args) > 1 {
				switch args[1] {
				case "show", "output", "send", "send-status", "image-upload", "start", "stop", "restart", "fork", "archive", "unarchive", "set", "context", "metrics", "viewers", "annotate":
					return append([]string(nil), args...), nil
				case "send-keys":
					// One key or one literal text per call: how the app's
					// Stop button (Escape) and its workflow keys reach a
					// session on a remote.
					if err := validateRemoteSendKeysArgs(args[2:]); err != nil {
						return nil, err
					}
					return append([]string(nil), args...), nil
				case "command":
					// Session-only /model switches with a closed option set:
					// /login, /logout, other commands, --background, -p and
					// second-hop flags never travel.
					if err := validateRemoteSessionCommandArgs(args[2:]); err != nil {
						return nil, err
					}
					return append([]string(nil), args...), nil
				case "queue":
					if remoteQueueArgs(args) {
						return append([]string(nil), args...), nil
					}
				case "ownership":
					// Read-only receipt (#3108): inspect only; reconcile and
					// abandon change state and never travel.
					if err := validateRemoteOwnershipArgs(args[2:]); err != nil {
						return nil, err
					}
					return append([]string(nil), args...), nil
				case "switch", "switch-preview", "switch-account":
					if err := validateRemoteSwitchArgs(args[1], args[2:]); err != nil {
						return nil, err
					}
					return append([]string(nil), args...), nil
				}
			}
		case "worktree":
			if len(args) > 1 {
				switch args[1] {
				case "list", "info", "cleanup":
					return append([]string(nil), args...), nil
				}
			}
		case "mcp":
			// list is read-only: the TUI's remote new-session dialog offers
			// the server's MCP names from it (mcp list --quiet, names only).
			if len(args) > 1 && (args[1] == "attach" || args[1] == "list") {
				return append([]string(nil), args...), nil
			}
		case "skill":
			// The whole per-session lifecycle: attach needs detach to undo
			// it, and attached is the read-only view of the same state.
			if len(args) > 1 {
				switch args[1] {
				case "list", "attached", "attach", "detach":
					return append([]string(nil), args...), nil
				}
			}
		case "group":
			if len(args) > 1 {
				switch args[1] {
				// show is read-only: voice reads a remote group's
				// default folder before it asks to launch there.
				case "list", "reorder", "show":
					return append([]string(nil), args...), nil
				}
			}
		case "limits":
			// Read-only: the remote's own accounts and quota cache.
			if err := validateRemoteLimitsArgs(args[1:]); err != nil {
				return nil, err
			}
			return append([]string(nil), args...), nil
		case "events":
			if err := validateRemoteEventsArgs(args[1:]); err != nil {
				return nil, err
			}
			return append([]string(nil), args...), nil
		case "triggers":
			// Read-only list only (issue #2702): mute, unmute, run, scan and
			// a second --host hop never travel.
			if err := validateRemoteTriggersArgs(args[1:]); err != nil {
				return nil, err
			}
			return append([]string(nil), args...), nil
		case "voice":
			// Read-only snapshot of the remote's voice state (`voice state
			// [--json]`): the Mac app reads it when it starts following a
			// host. relay, mirror-in and result-publish never travel.
			if len(args) > 1 && args[1] == "state" {
				for _, a := range args[2:] {
					if a != "--json" && a != "-json" {
						return nil, fmt.Errorf("unsupported option %q for remote voice state (only --json)", a)
					}
				}
				return append([]string(nil), args...), nil
			}
		case "recall":
			// Read-only forwards over the remote's own index; the option
			// set is closed (remoteRecallOptions) so a delivery (--into),
			// a second hop (--remote) or an unknown flag never travels.
			if err := validateRemoteRecallArgs(args[1:]); err != nil {
				return nil, err
			}
			return append([]string(nil), args...), nil
		}
	}
	return nil, fmt.Errorf("unsupported remote command %q; run 'agent-deck remote' for supported commands", strings.Join(args, " "))
}

// remoteSendKeysOptions is the closed option set forwarded for `session
// send-keys`. true marks an option that takes a value. --stream is left out:
// it reads a key stream from the caller's stdin for the TUI's insert mode,
// which opens its own connection.
var remoteSendKeysOptions = map[string]bool{"text": true, "named-key": true, "enter": false, "primary": false, "json": false, "q": false}

// validateRemoteSendKeysArgs checks the arguments of `session send-keys`
// before they are forwarded: one session and the documented one-shot options.
// "--" ends the options; what follows it counts as positional.
// A help request passes through so the remote's own usage text answers.
func validateRemoteSendKeysArgs(args []string) error {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") { //nolint:gosec // G602: guarded by len(args) == 1
		return nil
	}
	sessions := 0
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			// End of options, as the local command parses it: everything
			// after it is positional, so "-- -worker" names a session.
			sessions += len(args) - i - 1
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			sessions++
			continue
		}
		name, value, inline := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if name == "stream" {
			return errors.New("unsupported remote command: session send-keys --stream is not forwarded; send one --text, --named-key or --enter per call")
		}
		takesValue, known := remoteSendKeysOptions[name]
		if !known {
			return fmt.Errorf("unsupported option %q for remote session send-keys", arg)
		}
		if !takesValue {
			if inline {
				return fmt.Errorf("option --%s takes no value", name)
			}
			continue
		}
		if !inline {
			rest := args[i+1:]
			if len(rest) == 0 {
				return fmt.Errorf("option --%s needs a value", name)
			}
			value = rest[0]
			i++
		}
		if value == "" {
			return fmt.Errorf("option --%s needs a value", name)
		}
	}
	if sessions != 1 {
		return fmt.Errorf("remote session send-keys expects 1 session, got %d", sessions)
	}
	return nil
}

// maxRemoteSessionCommandDuration caps --timeout and --wait-idle on forwarded
// remote `session command` calls so an SSH session and remote polling loop
// cannot be held open indefinitely. Local `session command` keeps its own flags.
const maxRemoteSessionCommandDuration = 30 * time.Minute

// remoteSessionCommandOptions is the closed option set forwarded for `session
// command`. true marks an option that takes a duration value. --background,
// --result-file, --dry-run, -q, -p/--profile and any second-hop flag never
// travel.
var remoteSessionCommandOptions = map[string]bool{
	"json":      false,
	"timeout":   true,
	"wait-idle": true,
}

// validateRemoteSessionCommandArgs checks the arguments of `session command`
// before they are forwarded: an explicit session reference, a `/model <model>`
// text, and the closed option set (--json, --timeout, --wait-idle in single-
// or double-dash spellings). A help request passes through so the remote's own
// usage text answers.
func validateRemoteSessionCommandArgs(args []string) error {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") { //nolint:gosec // G602: guarded by len(args) == 1
		return nil
	}
	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") {
			positional = append(positional, arg)
			continue
		}
		if arg == "--" || arg == "-" {
			return fmt.Errorf("unsupported option %q for remote session command (session references starting with '-' are not forwarded)", arg)
		}
		stripped := strings.TrimPrefix(arg, "-")
		if strings.HasPrefix(stripped, "-") {
			stripped = strings.TrimPrefix(stripped, "-")
		}
		name, value, inline := strings.Cut(stripped, "=")
		takesValue, known := remoteSessionCommandOptions[name]
		if !known {
			return fmt.Errorf("unsupported option %q for remote session command (only --json, --timeout and --wait-idle are forwarded)", arg)
		}
		if !takesValue {
			if inline {
				return fmt.Errorf("option --%s takes no value", name)
			}
			continue
		}
		if !inline {
			rest := args[i+1:]
			if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
				return fmt.Errorf("option --%s needs a value", name)
			}
			value = rest[0]
			i++
		}
		d, err := time.ParseDuration(value)
		if err != nil {
			return fmt.Errorf("invalid duration %q for --%s", value, name)
		}
		switch name {
		case "timeout":
			if d <= 0 || d > maxRemoteSessionCommandDuration {
				return fmt.Errorf("invalid duration %q for --timeout: remote session command requires a timeout greater than 0 and at most 30m", value)
			}
		case "wait-idle":
			if d < 0 || d > maxRemoteSessionCommandDuration {
				return fmt.Errorf("invalid duration %q for --wait-idle: remote session command requires a wait-idle duration between 0 and 30m", value)
			}
		}
	}
	if len(positional) != 2 {
		return fmt.Errorf("remote session command expects 2 arguments (<session> \"/model <model>\"), got %d", len(positional))
	}
	if err := validateRemoteSessionCommandRef(positional[0]); err != nil {
		return err
	}
	return validateRemoteSessionCommandText(positional[1])
}

func validateRemoteSessionCommandRef(ref string) error {
	if strings.TrimSpace(ref) == "" {
		return errors.New("session reference is empty")
	}
	if len(ref) > 200 {
		return errors.New("session reference is longer than 200 bytes")
	}
	if ref == "current" {
		return errors.New(`remote session command requires an explicit session id or title, not "current"`)
	}
	if strings.HasPrefix(ref, "-") {
		return fmt.Errorf("session reference %q must not start with '-'", ref)
	}
	for _, r := range ref {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			return errors.New("session reference must not contain control or invisible format characters")
		}
	}
	return nil
}

func validateRemoteSessionCommandText(text string) error {
	for _, r := range text {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			return errors.New("unsupported remote command: slash command must be one line without control or invisible format characters")
		}
	}
	cmd, err := slashcmd.Parse(text)
	if err != nil {
		return fmt.Errorf("unsupported remote command: %v", err)
	}
	if cmd.Kind != slashcmd.KindModel {
		return fmt.Errorf("unsupported remote command: remote session command forwards /model only, not %s", cmd.Name)
	}
	if len(cmd.Args) > 100 {
		return errors.New("unsupported remote command: model name is longer than 100 bytes")
	}
	if strings.HasPrefix(cmd.Args, "-") {
		return fmt.Errorf("unsupported remote command: model name %q must not start with '-'", cmd.Args)
	}
	for _, r := range cmd.Args {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			r == '.' || r == '_' || r == '-' || r == ':' || r == '/' || r == '@' ||
			r == '[' || r == ']' || r == '(' || r == ')' || r == ' ') {
			return fmt.Errorf("unsupported remote command: model name %q contains disallowed character %q", cmd.Args, r)
		}
	}
	if !slashcmd.ValidModelArg(cmd.Args) {
		return fmt.Errorf("unsupported remote command: %q is not a valid model name or alias", cmd.Args)
	}
	return nil
}

func isSessionCommandArgs(args []string) bool {
	return len(args) > 1 && args[0] == "session" && args[1] == "command"
}

// remoteSessionCommandUnsupported reports whether an older remote answered
// `session command` with its "unknown session command" line. Such a remote ran
// nothing: it refuses before resolving any session or typing into any pane.
func remoteSessionCommandUnsupported(args []string, code int, stderr string) bool {
	return code != 0 && isSessionCommandArgs(args) && strings.Contains(stderr, "unknown session command: command")
}

func remoteSessionCommandUnsupportedMessage(remote, remoteVersion string) string {
	runs := "v" + remoteVersion
	if remoteVersion == "" {
		runs = "an unknown agent-deck version"
	}
	return fmt.Sprintf("remote %q runs %s without session command; update it with 'agent-deck remote update %s'", remote, runs, remote)
}

func remoteSessionCommandUnsupportedJSON(remote, remoteVersion string) []byte {
	msg := remoteSessionCommandUnsupportedMessage(remote, remoteVersion)
	if remoteVersion == "" {
		remoteVersion = remoteVersionUnknown
	}
	out, _ := json.Marshal(struct {
		Error         string `json:"error"`
		Remote        string `json:"remote"`
		RemoteVersion string `json:"remote_version"`
	}{msg, remote, remoteVersion})
	return append(out, '\n')
}

// remoteSwitchOptions is the closed option set forwarded for each switch verb.
// true marks an option that takes a value. Anything else (in particular any
// path-shaped or unknown option) is refused here, before SSH: the switch
// engine runs on the remote host and may only be pointed at the remote's own
// configured account slots and harnesses, never at a controller path.
var remoteSwitchOptions = map[string]map[string]bool{
	"switch":         {"to-harness": true, "to-account": true, "max-bytes": true, "no-start": false, "confirm-context-loss": false, "json": false, "no-settle": false, "settle-strict": false},
	"switch-preview": {"to-harness": true, "to-account": true, "max-chars": true, "json": false},
	"switch-account": {"no-restart": false, "no-settle": false, "settle-strict": false, "json": false, "quiet": false, "q": false},
}

// remoteSwitchValueOK admits the value shapes each option can take: a plain
// account/harness token, or a decimal byte budget.
func remoteSwitchValueOK(name, value string) bool {
	if value == "" {
		return false
	}
	switch name {
	case "max-bytes", "max-chars":
		_, err := strconv.Atoi(value)
		return err == nil
	default:
		return session.ValidateRemoteSwitchToken(name, value) == nil
	}
}

// validateRemoteSwitchArgs checks the arguments of `session switch`,
// `session switch-preview` and `session switch-account` before they are
// forwarded. A help request passes through unchanged so the remote's own
// usage text answers.
func validateRemoteSwitchArgs(verb string, args []string) error {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") { //nolint:gosec // G602: guarded by len(args) == 1
		return nil
	}
	options := remoteSwitchOptions[verb]
	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			positional = append(positional, arg)
			continue
		}
		// A bare "--" trims to an empty name and is refused as unknown.
		name, value, inline := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		takesValue, known := options[name]
		if !known {
			if name == "message" || name == "include-tool-output" {
				return fmt.Errorf("option --%s is host-local and not forwarded to remotes; run the switch on the remote host instead", name)
			}
			return fmt.Errorf("unsupported option %q for remote session %s", arg, verb)
		}
		if !takesValue {
			if inline {
				return fmt.Errorf("option --%s takes no value", name)
			}
			continue
		}
		if !inline {
			rest := args[i+1:]
			if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
				return fmt.Errorf("option --%s needs a value", name)
			}
			value = rest[0]
			i++
		}
		if !remoteSwitchValueOK(name, value) {
			return fmt.Errorf("invalid value %q for --%s", value, name)
		}
	}
	want := 1
	if verb == "switch-account" {
		want = 2
	}
	if len(positional) != want {
		return fmt.Errorf("remote session %s expects %d positional argument(s), got %d", verb, want, len(positional))
	}
	if err := session.ValidateRemoteSwitchSelector(positional[0]); err != nil {
		return err
	}
	if verb == "switch-account" {
		return session.ValidateRemoteSwitchToken("account", positional[1])
	}
	return nil
}

// Forward message files through stdin: their paths belong to the controller,
// while all project/worktree paths deliberately belong to the remote host.
func remoteMessageInput(args []string) ([]string, io.Reader, func(), error) {
	closeInput := func() {}
	offset := 1
	if args[0] != "launch" {
		if len(args) < 2 || args[0] != "session" || (args[1] != "send" && args[1] != "start") {
			return args, os.Stdin, closeInput, nil
		}
		offset = 2
	}
	// The boolean options of launch/start/send do not consume a following token.
	// Unknown options are conservatively treated as value-taking: they must never
	// cause a flag-shaped value to be opened as a controller file.
	// The recall booleans (phrase, subagents, no-sweep, cards, full, raw,
	// yes) are listed too, so a forwarded recall verb can never have one
	// of them mis-shifted as value-taking.
	boolOptions := " json quiet q no-wait no-tag wait stream draft defer-if-busy require-input-prompt require-draft-composer assert-done no-assert-done no-parent inherit-group no-transition-notify title-lock no-title-sync inherit-telegram-env no-identity b new-branch no-channel-link sandbox yolo gemini-yolo attach allow-repo-scripts run-hooks phrase subagents no-sweep cards full raw yes "
	// Creation booleans come from the same registered parser as capabilities.
	// Otherwise a new boolean can swallow --message-file as its apparent value.
	if args[0] == "launch" {
		boolOptions = " "
		for _, field := range creationCommandFields("launch") {
			if !field.TakesValue {
				boolOptions += field.Name + " "
			}
		}
	}
	forwarded := append([]string(nil), args[:offset]...)
	messagePath := ""
	found := false
	for i := offset; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			forwarded = append(forwarded, args[i:]...)
			break
		}
		name, value, inline := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			forwarded = append(forwarded, arg)
			continue
		}
		if name != "message-file" {
			forwarded = append(forwarded, arg)
			if !inline && !strings.Contains(boolOptions, " "+name+" ") && i+1 < len(args) {
				i++
				forwarded = append(forwarded, args[i])
			}
			continue
		}
		if !inline {
			if i+1 == len(args) {
				return nil, nil, closeInput, fmt.Errorf("--message-file needs a value")
			}
			i++
			value = args[i]
		}
		messagePath, found = value, true // Go flags use the last assignment.
	}
	if !found || messagePath == "" {
		return args, os.Stdin, closeInput, nil
	}
	var input io.Reader = os.Stdin
	if messagePath != "-" {
		file, err := os.Open(messagePath)
		if err != nil {
			return nil, nil, closeInput, fmt.Errorf("read message file: %w", err)
		}
		input = file
		closeInput = func() { _ = file.Close() }
	}
	// Place the effective option before any positional/-- terminator.
	forwarded = append(forwarded[:offset:offset], append([]string{"--message-file", "-"}, forwarded[offset:]...)...)
	return forwarded, input, closeInput, nil
}

// remoteForwardNeedsStdin reports whether a forwarded command (after
// remoteMessageInput) reads its stdin: a message on --message-file -, the
// image bytes of session image-upload, session annotate --note-stdin, or a
// confirmation prompt (worktree cleanup --force, session context --verify
// without --yes). Everything else runs with stdin on /dev/null.
func remoteForwardNeedsStdin(args []string) bool {
	verb := ""
	if len(args) >= 2 {
		verb = args[0] + " " + args[1]
	}
	switch verb {
	case "session image-upload":
		return true
	case "session annotate":
		return remoteArgsHaveFlag(args, "note-stdin")
	case "worktree cleanup":
		return remoteArgsHaveFlag(args, "force")
	case "session context":
		return remoteArgsHaveFlag(args, "verify") && !remoteArgsHaveFlag(args, "yes")
	}
	for i, arg := range args {
		if arg == "--" {
			return false
		}
		switch arg {
		case "--message-file", "-message-file":
			if i+1 < len(args) && args[i+1] == "-" {
				return true
			}
		case "--message-file=-", "-message-file=-":
			return true
		}
	}
	return false
}

// remoteArgsHaveFlag reports whether boolean flag name is set in args,
// before any "--" terminator.
func remoteArgsHaveFlag(args []string, name string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		switch arg {
		case "-" + name, "--" + name, "-" + name + "=true", "--" + name + "=true":
			return true
		}
	}
	return false
}

// wantsJSON reports whether a forwarded command asked for --json, so a
// controller-side diagnostic can answer in the same shape.
func wantsJSON(args []string) bool {
	for _, arg := range args {
		if arg == "--json" || arg == "-json" || arg == "--json=true" {
			return true
		}
	}
	return false
}

func handleRemoteExec(name string, args []string) {
	code, err := runRemoteExec(name, args)
	if err != nil {
		// The error may quote the remote's own text.
		fmt.Fprintln(os.Stderr, "Error:", termtext.CleanLines(err.Error()))
	}
	if code != 0 {
		exitCLI(code)
	}
}

func runRemoteExec(name string, args []string) (int, error) {
	args, err := remoteCommandArgs(args)
	if err != nil {
		return 2, err
	}
	config, err := session.LoadUserConfig()
	if err != nil {
		return 1, err
	}
	rc, ok := config.Remotes[name]
	if !ok {
		return 1, fmt.Errorf("remote %q not found", name)
	}
	args, input, closeInput, err := remoteMessageInput(args)
	if err != nil {
		return 1, err
	}
	defer closeInput()
	var publishPayload []byte
	publish := isRemoteEventsPublish(args)
	if publish {
		if publishPayload, err = readRemotePublishData(input); err != nil {
			return 2, err
		}
	}
	runner := session.NewSSHRunner(name, rc)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Everything the remote prints reaches the terminal through
	// terminalSafe (pipes and files get it unchanged).
	safeOut, flushOut := terminalSafe(os.Stdout)
	safeErr, flushErr := terminalSafe(os.Stderr)
	defer flushErr()
	defer flushOut()
	if publish {
		return runRemotePublishIO(ctx, runner, name, publishPayload, safeOut, safeErr, args)
	}
	if remoteGuardedSend(args) {
		if err := requireRemoteGuardSupport(ctx, runner, name); err != nil {
			return 1, err
		}
	}
	if remoteKeyedSend(args) {
		if err := requireRemoteKeySupport(ctx, runner, name); err != nil {
			return 1, err
		}
	}
	if isRemoteReadCapability(args) {
		return runRemoteReadIO(ctx, runner, name, input, safeOut, safeErr, args)
	}
	interactive, err := preflightRemoteCreationMode(ctx, runner, args)
	if err != nil {
		return 2, err
	}
	if interactive {
		if err := runner.RunInteractiveCreation(args...); err != nil {
			return 1, err
		}
		return 0, nil
	}
	// session metrics, primer and annotate capture stderr so an older
	// remote's "unknown session command" (plus its help text) reads as one
	// clear line instead of raw remote output. annotate also buffers stdout:
	// the older remote prints its session usage there, which must not reach
	// a --json caller.
	var stdout = safeOut
	var stderr = safeErr
	var capturedOut, capturedErr bytes.Buffer
	if isSessionMetricsArgs(args) || isSessionPrimerArgs(args) || isSessionAnnotateArgs(args) || isRecallArgs(args) || isRemoteLimitsArgs(args) || isSessionQueueArgs(args) || isSessionCommandArgs(args) {
		stderr = &capturedErr
	}
	if isSessionAnnotateArgs(args) || isRecallArgs(args) || isRemoteLimitsArgs(args) || isSessionQueueArgs(args) || isSessionCommandArgs(args) {
		stdout = &capturedOut
	}
	if !remoteForwardNeedsStdin(args) {
		// ssh gets /dev/null: handing it a terminal it never reads makes
		// exec copy the terminal from a goroutine that outlives ssh, and
		// Wait then fails a successful command with ErrWaitDelay.
		input = nil
	}
	err = runner.RunIO(ctx, input, stdout, stderr, args...)
	var exitErr *exec.ExitError
	remoteFailed := errors.As(err, &exitErr) && exitErr.ExitCode() > 0
	if remoteFailed {
		if msg, ok := remoteMetricsUnsupported(name, args, exitErr.ExitCode(), capturedErr.String()); ok {
			return 2, errors.New(msg)
		}
		if msg, ok := remotePrimerUnsupported(name, args, exitErr.ExitCode(), capturedErr.String()); ok {
			return 2, errors.New(msg)
		}
		if reason, ok := remoteRecallUnsupported(args, exitErr.ExitCode(), capturedOut.String(), capturedErr.String()); ok {
			// The phase-1 annotate precedent: one line naming the remote's
			// version, exit 1, {error, remote, remote_version} under --json.
			remoteVersion, _ := runner.CheckBinary(context.Background())
			if wantsJSON(args) {
				_, _ = os.Stdout.Write(remoteRecallUnsupportedJSON(name, remoteVersion, reason))
				return 1, nil
			}
			return 1, errors.New(remoteRecallUnsupportedMessage(name, remoteVersion, reason))
		}
		if remoteLimitsUnsupported(args, exitErr.ExitCode(), capturedOut.String(), capturedErr.String()) {
			if wantsJSON(args) {
				remoteVersion, _ := runner.CheckBinary(context.Background())
				_, _ = os.Stdout.Write(remoteLimitsUnsupportedJSON(name, remoteVersion))
				return 1, nil
			}
			return 1, errors.New(remoteLimitsUnsupportedMessage(name))
		}
		if remoteQueueUnsupported(args, exitErr.ExitCode(), capturedErr.String()) {
			remoteVersion, _ := runner.CheckBinary(context.Background())
			if wantsJSON(args) {
				_, _ = os.Stdout.Write(remoteQueueUnsupportedJSON(name, remoteVersion))
				return 1, nil
			}
			return 1, errors.New(remoteQueueUnsupportedMessage(name, remoteVersion))
		}
		if remoteAnnotateUnsupported(args, exitErr.ExitCode(), capturedErr.String()) {
			// Only now is the extra round trip worth it: name the version the
			// remote actually runs so the update hint is concrete.
			remoteVersion, _ := runner.CheckBinary(context.Background())
			if wantsJSON(args) {
				_, _ = os.Stdout.Write(remoteAnnotateUnsupportedJSON(name, remoteVersion))
				return 1, nil
			}
			return 1, errors.New(remoteAnnotateUnsupportedMessage(name, remoteVersion))
		}
		if remoteSessionCommandUnsupported(args, exitErr.ExitCode(), capturedErr.String()) {
			remoteVersion, _ := runner.CheckBinary(ctx)
			if wantsJSON(args) {
				_, _ = os.Stdout.Write(remoteSessionCommandUnsupportedJSON(name, remoteVersion))
				return 1, nil
			}
			return 1, errors.New(remoteSessionCommandUnsupportedMessage(name, remoteVersion))
		}
	}
	outBytes, errBytes := capturedOut.Bytes(), capturedErr.Bytes()
	if remoteFailed {
		outBytes, errBytes = relabelRemotePluginsOff(name, rc.Host, args, exitErr.ExitCode(), outBytes, errBytes)
	}
	_, _ = safeOut.Write(outBytes)
	_, _ = safeErr.Write(errBytes)
	if remoteFailed {
		return exitErr.ExitCode(), nil // SSH already forwarded the diagnostic.
	}
	if err != nil {
		return 1, err
	}
	return 0, nil
}

func remoteGuardedSend(args []string) bool {
	if len(args) < 2 || args[0] != "session" || args[1] != "send" {
		return false
	}
	for _, arg := range args[2:] {
		if arg == "--require-input-prompt" || strings.HasPrefix(arg, "--require-input-prompt=") {
			return true
		}
	}
	return false
}

func remoteSendHelpSupportsGuard(help string) bool {
	return strings.Contains(help, "-require-input-prompt")
}

type remoteGuardHelpRunner interface {
	RunIO(context.Context, io.Reader, io.Writer, io.Writer, ...string) error
}

func requireRemoteGuardSupport(ctx context.Context, runner remoteGuardHelpRunner, name string) error {
	var helpOut, helpErr bytes.Buffer
	if err := runner.RunIO(ctx, nil, &helpOut, &helpErr, "session", "send", "--help"); err != nil || !remoteSendHelpSupportsGuard(helpOut.String()+helpErr.String()) {
		return fmt.Errorf("--require-input-prompt unsupported on this remote %q", name)
	}
	return nil
}

// remoteKeyedSend reports a `session send` carrying --idempotency-key. Only
// a remote that lists the flag may get it: an older remote would refuse the
// unknown flag, and a caller retrying that refusal under the belief that
// its key protects it would get no such protection.
func remoteKeyedSend(args []string) bool {
	if len(args) < 2 || args[0] != "session" || args[1] != "send" {
		return false
	}
	for _, arg := range args[2:] {
		if arg == "--" {
			return false
		}
		name := strings.TrimLeft(arg, "-")
		if strings.HasPrefix(arg, "-") && (name == "idempotency-key" || strings.HasPrefix(name, "idempotency-key=")) {
			return true
		}
	}
	return false
}

func requireRemoteKeySupport(ctx context.Context, runner remoteGuardHelpRunner, name string) error {
	var helpOut, helpErr bytes.Buffer
	if err := runner.RunIO(ctx, nil, &helpOut, &helpErr, "session", "send", "--help"); err != nil || !strings.Contains(helpOut.String()+helpErr.String(), "-idempotency-key") {
		return fmt.Errorf("--idempotency-key unsupported on this remote %q (update it: agent-deck remote update %s); nothing was sent", name, name)
	}
	return nil
}

// The public CLI and TUI negotiate the same owner-host flag catalog. Exact
// help/catalog requests are read-only and do not depend on a newer binary.
type remoteCreationCatalogRunner interface {
	FetchCreationCatalog(context.Context) (*session.RemoteCreationCatalog, error)
}

func preflightRemoteCreationMode(ctx context.Context, runner remoteCreationCatalogRunner, args []string) (bool, error) {
	if len(args) == 0 || (args[0] != "add" && args[0] != "launch") {
		return false, nil
	}
	if len(args) == 2 && (args[1] == "--help" || args[1] == "-help" || args[1] == "-h") {
		return false, nil
	}
	if len(args) == 3 && args[1] == "--capabilities" && args[2] == "--json" {
		return false, nil
	}
	catalog, err := runner.FetchCreationCatalog(ctx)
	if err != nil {
		return false, err
	}
	if err := catalog.ValidateArgs(args); err != nil {
		return false, err
	}
	attachValue, _ := catalog.FlagValue(args, "attach")
	attach, _ := strconv.ParseBool(attachValue)
	if attach {
		jsonValue, _ := catalog.FlagValue(args, "json")
		jsonOutput, _ := strconv.ParseBool(jsonValue)
		if jsonOutput {
			return false, fmt.Errorf("--attach cannot be combined with --json; no remote session was created")
		}
		if !stdinStdoutIsTerminal() {
			return false, fmt.Errorf("--attach requires an interactive terminal; no remote session was created")
		}
	}
	return attach, nil
}
