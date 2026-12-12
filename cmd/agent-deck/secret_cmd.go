package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// `agent-deck secret`: store API keys and tokens once, refer to them from env
// maps as "secret:NAME". Values come in on stdin (hidden prompt on a
// terminal) and are never printed: there is no get command.

// secretStdin and secretStdinFD are seams for tests.
var (
	secretStdin   io.Reader = os.Stdin
	secretStdinFD           = func() int { return int(os.Stdin.Fd()) } // #nosec G115 -- a file descriptor fits in int
	secretIsTTY             = func(fd int) bool { return term.IsTerminal(fd) }
	secretReadPw            = term.ReadPassword
)

// secretRemoteRunner is what push needs from an ssh runner.
type secretRemoteRunner interface {
	RunIO(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, args ...string) error
}

var newSecretRemoteRunner = func(name string, rc session.RemoteConfig) secretRemoteRunner {
	return session.NewSSHRunner(name, rc)
}

const secretPushTimeout = 60 * time.Second

func handleSecret(profile string, args []string) {
	exitCLI(runSecret(profile, args, os.Stdout, os.Stderr))
}

func runSecret(profile string, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printSecretHelp(stderr)
		return 1
	}
	switch args[0] {
	case "set", "add":
		return runSecretSet(profile, args[1:], stdout, stderr)
	case "list", "ls":
		return runSecretList(profile, args[1:], stdout, stderr)
	case "rm", "remove", "delete":
		return runSecretRm(profile, args[1:], stdout, stderr)
	case "push":
		return runSecretPush(profile, args[1:], stdout, stderr)
	case "help", "-h", "--help":
		printSecretHelp(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "Error: unknown secret command %q\n", args[0])
		printSecretHelp(stderr)
		return 1
	}
}

func printSecretHelp(w io.Writer) {
	fmt.Fprint(w, `Usage: agent-deck secret <command> [options]

Store API keys and tokens for sessions without putting them in config.toml,
shell history or command lines. Refer to a secret from any env map:

  [tools.codex]
  env = { OPENAI_API_KEY = "secret:openai" }

The value is passed to the session's process only, through a private 0600
file the pane sources. It is never printed, logged or shown in JSON.

Commands:
  set <name>            Store a value: hidden prompt on a terminal, else stdin
  list                  List names (never values)
  rm <name>             Delete a secret
  push <name> <remote>  Copy a secret to a remote over ssh stdin

Options:
  set --from-env VAR    Take the value from this process's environment variable VAR
  list --json           JSON output

Examples:
  agent-deck secret set openai                 # prompts, input hidden
  pbpaste | agent-deck secret set anthropic    # from stdin
  agent-deck secret list
  agent-deck secret push openai gpu-box
  agent-deck session restart my-session --env OPENAI_API_KEY=secret:openai

Storage: macOS Keychain or Linux Secret Service when available, else a 0600
file in the profile dir. Set [secrets] backend = "file" to force the file.
`)
}

func openSecretStoreForCLI(profile string, stderr io.Writer) (*session.SecretStore, bool) {
	resolved, err := session.ResolveProfileForStorage(profile)
	if err != nil {
		fmt.Fprintf(stderr, "Error: resolving profile: %v\n", err)
		return nil, false
	}
	store, err := session.OpenConfiguredSecretStore(resolved)
	if err != nil {
		fmt.Fprintf(stderr, "Error: opening secret store: %v\n", err)
		return nil, false
	}
	return store, true
}

// secretFlagExit is the exit code for a flag parse error: 0 for -h/--help.
func secretFlagExit(err error) int {
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	return 2
}

// secretArgs parses flags that may come before or after the positionals.
func secretArgs(fs *flag.FlagSet, args []string) ([]string, error) {
	// The flag package echoes an unknown flag ("flag provided but not
	// defined: -sk-..."): a value starting with "-" would be printed. Parse
	// silently and say only that a flag was wrong; help still prints.
	out := fs.Output()
	fs.SetOutput(io.Discard)
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				fs.SetOutput(out)
				fmt.Fprintf(out, "Usage of %s:\n", fs.Name())
				fs.PrintDefaults()
			} else {
				fmt.Fprintf(out, "Error: %s: unknown or malformed flag (not shown: it may be a secret value); see --help\n", fs.Name())
			}
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

func runSecretSet(profile string, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("secret set", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fromEnv := fs.String("from-env", "", "read the value from this environment variable")
	quiet := fs.Bool("quiet", false, "print nothing on success")
	pos, err := secretArgs(fs, args)
	if err != nil {
		return secretFlagExit(err)
	}
	if len(pos) == 0 {
		fmt.Fprintln(stderr, "Error: usage: agent-deck secret set <name>  (value on stdin or a hidden prompt)")
		return 2
	}
	if len(pos) > 1 {
		// Never echo the extra arguments: the second one is likely the value.
		fmt.Fprintln(stderr, "Error: secret set takes only a name; the value is read from stdin or a hidden prompt, never from the command line (it would stay in shell history and ps)")
		return 2
	}
	name := pos[0]
	if err := session.ValidateSecretName(name); err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 2
	}
	value, code := readSecretValue(name, *fromEnv, stderr)
	if code != 0 {
		return code
	}
	defer clear(value)
	store, ok := openSecretStoreForCLI(profile, stderr)
	if !ok {
		return 1
	}
	if err := store.Set(name, value); err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	if !*quiet {
		fmt.Fprintf(stdout, "stored secret %q in profile %q (%s); use it as \"secret:%s\"\n", name, store.Profile(), store.Backend(), name)
	}
	return 0
}

// remotePushFailureHint turns the remote's stderr into a fixed message.
// The remote's own text is never printed: it ran with the secret on its
// stdin, and an endpoint that echoes stdin (or any part of it) would print
// the value here.
func remotePushFailureHint(stderr []byte) string {
	lower := bytes.ToLower(stderr)
	switch {
	case bytes.Contains(lower, []byte("unknown command")):
		return "the remote's agent-deck has no secret command; update it there first"
	case bytes.Contains(lower, []byte("command not found")), bytes.Contains(lower, []byte("no such file")):
		return "agent-deck was not found on the remote (check [remotes.<name>] agent_deck_path)"
	case bytes.Contains(lower, []byte("permission denied")), bytes.Contains(lower, []byte("host key")):
		return "ssh could not log in to the remote"
	default:
		return "the remote's error output is not shown, because it may echo the value; run `agent-deck secret list` there to check"
	}
}

// readSecretValue reads the value: from env var fromEnv, a hidden prompt
// (typed twice) on a terminal, else all of stdin. One trailing newline
// (\n or \r\n) is dropped.
func readSecretValue(name, fromEnv string, stderr io.Writer) ([]byte, int) {
	var value []byte
	switch {
	case fromEnv != "":
		v, ok := os.LookupEnv(fromEnv)
		if !ok || v == "" {
			fmt.Fprintf(stderr, "Error: environment variable %q is not set or empty\n", fromEnv)
			return nil, 2
		}
		value = []byte(v)
	case secretIsTTY(secretStdinFD()):
		fd := secretStdinFD()
		fmt.Fprintf(stderr, "Value for %s (input hidden): ", name)
		v1, err := secretReadPw(fd)
		fmt.Fprintln(stderr)
		if err != nil || len(v1) == 0 {
			clear(v1)
			fmt.Fprintln(stderr, "Error: no value entered; nothing stored")
			return nil, 2
		}
		fmt.Fprint(stderr, "Again: ")
		v2, err := secretReadPw(fd)
		fmt.Fprintln(stderr)
		same := err == nil && bytes.Equal(v1, v2)
		clear(v2)
		if !same {
			clear(v1)
			fmt.Fprintln(stderr, "Error: the two values differ; nothing stored")
			return nil, 2
		}
		value = v1
	default:
		v, err := io.ReadAll(io.LimitReader(secretStdin, 64*1024+2))
		if err != nil {
			fmt.Fprintln(stderr, "Error: reading the value from stdin failed")
			return nil, 1
		}
		value = v
	}
	// One line ending (\n or \r\n) is input framing, not part of the value.
	if v, ok := bytes.CutSuffix(value, []byte("\n")); ok {
		value = bytes.TrimSuffix(v, []byte("\r"))
	}
	if err := session.ValidateSecretValue(value); err != nil {
		clear(value)
		fmt.Fprintf(stderr, "Error: %v; nothing stored\n", err)
		return nil, 2
	}
	return value, 0
}

func runSecretList(profile string, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("secret list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	jsonOut := fs.Bool("json", false, "JSON output")
	pos, err := secretArgs(fs, args)
	if err != nil {
		return secretFlagExit(err)
	}
	if len(pos) > 0 {
		fmt.Fprintln(stderr, "Error: secret list takes no arguments")
		return 2
	}
	store, ok := openSecretStoreForCLI(profile, stderr)
	if !ok {
		return 1
	}
	infos, err := store.List()
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	if *jsonOut {
		out := struct {
			Profile string               `json:"profile"`
			Secrets []session.SecretInfo `json:"secrets"`
		}{Profile: store.Profile(), Secrets: infos}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			return 1
		}
		return 0
	}
	if len(infos) == 0 {
		fmt.Fprintf(stdout, "No secrets in profile %q. Add one: agent-deck secret set <name>\n", store.Profile())
		return 0
	}
	fmt.Fprintf(stdout, "Secrets in profile %q (values are never shown):\n", store.Profile())
	for _, info := range infos {
		fmt.Fprintf(stdout, "  %-32s %-10s %s\n", info.Name, info.Backend, info.Updated.Local().Format("2006-01-02 15:04"))
	}
	return 0
}

func runSecretRm(profile string, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("secret rm", flag.ContinueOnError)
	fs.SetOutput(stderr)
	pos, err := secretArgs(fs, args)
	if err != nil {
		return secretFlagExit(err)
	}
	if len(pos) != 1 {
		fmt.Fprintln(stderr, "Error: usage: agent-deck secret rm <name>")
		return 2
	}
	if err := session.ValidateSecretName(pos[0]); err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 2
	}
	store, ok := openSecretStoreForCLI(profile, stderr)
	if !ok {
		return 1
	}
	if err := store.Delete(pos[0]); err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		if errors.Is(err, session.ErrSecretNotFound) {
			return 2
		}
		return 1
	}
	fmt.Fprintf(stdout, "removed secret %q from profile %q; running sessions keep the value until restarted\n", pos[0], store.Profile())
	return 0
}

func runSecretPush(profile string, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("secret push", flag.ContinueOnError)
	fs.SetOutput(stderr)
	as := fs.String("as", "", "store under this name on the remote (default: the same name)")
	pos, err := secretArgs(fs, args)
	if err != nil {
		return secretFlagExit(err)
	}
	if len(pos) != 2 {
		fmt.Fprintln(stderr, "Error: usage: agent-deck secret push <name> <remote> [--as <remote-name>]")
		return 2
	}
	name, remote := pos[0], pos[1]
	remoteName := name
	if *as != "" {
		remoteName = *as
	}
	if err := session.ValidateSecretName(remoteName); err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 2
	}
	cfg, err := session.LoadUserConfig()
	if err != nil {
		fmt.Fprintf(stderr, "Error: loading config: %v\n", err)
		return 1
	}
	rc, ok := cfg.Remotes[remote]
	if !ok {
		fmt.Fprintf(stderr, "Error: remote %q not found (agent-deck remote list)\n", remote)
		return 2
	}
	store, ok := openSecretStoreForCLI(profile, stderr)
	if !ok {
		return 1
	}
	value, err := store.Get(name)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 2
	}
	defer clear(value)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, secretPushTimeout)
	defer cancel()
	// The value goes on ssh's stdin; the remote command line carries only
	// the name. The remote's output is never shown (see
	// remotePushFailureHint): it ran with the value on its stdin.
	var remoteErr bytes.Buffer
	runner := newSecretRemoteRunner(remote, rc)
	// The remote `secret set` drops one trailing line ending (\n or \r\n);
	// send \r\n so a value that itself ends in \n or \r arrives unchanged.
	payload := append(append([]byte(nil), value...), '\r', '\n')
	defer clear(payload)
	if err := runner.RunIO(ctx, bytes.NewReader(payload), io.Discard, &remoteErr, "secret", "set", "--quiet", remoteName); err != nil {
		fmt.Fprintf(stderr, "Error: pushing secret %q to remote %q failed: %v\n", name, remote, err)
		fmt.Fprintf(stderr, "hint: %s\n", remotePushFailureHint(remoteErr.Bytes()))
		return 1
	}
	fmt.Fprintf(stdout, "pushed secret %q to remote %q as %q\n", name, remote, remoteName)
	return 0
}
