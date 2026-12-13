package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/google/uuid"

	"github.com/asheshgoplani/agent-deck/internal/sendqueue"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/watcher"
)

// channelConfig is the input format from the bash issue-watcher's channels.json.
type channelConfig struct {
	Name        string `json:"name"`
	ProjectPath string `json:"project_path"`
	Group       string `json:"group"`
	Prefix      string `json:"prefix"`
}

// watcherListEntry is the JSON schema for `agent-deck watcher list --json`.
// Phase 21 (REQ-WF-6) adds last_event_ts, error_count, health_status.
type watcherListEntry struct {
	Name          string  `json:"name"`
	Type          string  `json:"type"`
	Status        string  `json:"status"`
	EventsPerHour float64 `json:"events_per_hour"`
	Health        string  `json:"health"`
	// Phase 21 (REQ-WF-6) additions:
	LastEventTS  *time.Time `json:"last_event_ts"`
	ErrorCount   int        `json:"error_count"`
	HealthStatus string     `json:"health_status"` // "healthy"|"warning"|"error"|"unknown"
}

// populateStateFields reads <name>/state.json and fills Phase 21 fields on e.
// Mirrors internal/watcher/health.go HealthTracker.Check() thresholds. Keep in lockstep.
func populateStateFields(e *watcherListEntry) {
	state, serr := watcher.LoadState(e.Name)
	if serr != nil || state == nil {
		e.LastEventTS = nil
		e.ErrorCount = 0
		e.HealthStatus = "unknown"
		return
	}
	ts := state.LastEventTS
	e.LastEventTS = &ts
	e.ErrorCount = state.ErrorCount
	e.HealthStatus = classifyFromState(state)
}

// classifyFromState mirrors HealthTracker.Check() thresholds at internal/watcher/health.go:163-178.
// Keep in lockstep: if health.go thresholds change, update here too.
func classifyFromState(s *watcher.WatcherState) string {
	if !s.AdapterHealthy || s.ErrorCount >= 10 {
		return "error"
	}
	if s.ErrorCount >= 3 {
		return "warning"
	}
	return "healthy"
}

// handleWatcher dispatches watcher subcommands.
func handleWatcher(profile string, args []string) {
	if len(args) == 0 {
		printWatcherHelp()
		return
	}

	// Resolve the profile the way the TUI, web and every other command do:
	// -p, AGENTDECK_PROFILE, a CLAUDE_CONFIG_DIR-inferred profile behind the
	// #1790 guard, then default_profile. The raw -p value is "" when the flag
	// is absent, and GetDBPathForProfile reads "" as the default profile, so
	// without this a watcher went to a profile whose engine never runs it
	// (#2740). help, install-skill, import and routes touch no profile
	// state, so they skip the resolution and its #1790 warning.
	switch args[0] {
	case "help", "--help", "-h", "install-skill", "import", "routes":
	default:
		resolved, err := session.ResolveProfileForStorage(profile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: failed to resolve profile: %v\n", err)
			exitCLI(1)
		}
		profile = resolved
	}

	switch args[0] {
	case "import":
		handleWatcherImport(profile, args[1:])
	case "create":
		handleWatcherCreate(profile, args[1:])
	case "start":
		handleWatcherStart(profile, args[1:])
	case "stop":
		handleWatcherStop(profile, args[1:])
	case "list":
		handleWatcherList(profile, args[1:])
	case "status":
		handleWatcherStatus(profile, args[1:])
	case "reload":
		handleWatcherReload(profile, args[1:])
	case "test":
		handleWatcherTest(profile, args[1:])
	case "routes":
		handleWatcherRoutes(profile, args[1:])
	case "install-skill":
		if err := handleWatcherInstallSkill(profile, args[1:]); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			exitCLI(1)
		}
	case "help", "--help", "-h":
		printWatcherHelp()
	default:
		fmt.Fprintf(os.Stderr, "Unknown watcher command: %s\n", args[0])
		fmt.Fprintln(os.Stderr)
		printWatcherHelp()
		exitCLI(1)
	}
}

// openWatcherDB opens the statedb for the given profile, already resolved by
// handleWatcher: an empty name opens the default profile's.
//
// Only watcher create may create a missing profile (#3579); every other verb
// opens an existing store, so a typo is reported instead of created.
func openWatcherDB(profile string) (*statedb.StateDB, error) {
	return openWatcherDBFor(profile, session.ExistingProfileOnly)
}

// openWatcherDBFor is openWatcherDB with an explicit creation policy.
func openWatcherDBFor(profile string, create session.ProfileCreation) (*statedb.StateDB, error) {
	var (
		storage *session.Storage
		err     error
	)
	if create == session.MayCreateProfile {
		storage, err = session.OpenStorage(profile, create)
	} else {
		storage, err = session.NewStorageWithProfile(profile)
	}
	if err != nil {
		return nil, fmt.Errorf("open statedb: %w", err)
	}
	// The storage open already ran the schema migration and the profile
	// stamp check; the caller owns and closes the database.
	return storage.GetDB(), nil
}

// validWatcherTypes lists all supported adapter types.
var validWatcherTypes = []string{"webhook", "ntfy", "github", "slack"}

// isValidWatcherType reports whether t is a known adapter type.
func isValidWatcherType(t string) bool {
	for _, v := range validWatcherTypes {
		if v == t {
			return true
		}
	}
	return false
}

// handleWatcherCreate creates a new watcher entry in statedb and writes meta.json.
func handleWatcherCreate(profile string, args []string) {
	fs := flag.NewFlagSet("watcher create", flag.ContinueOnError)
	name := fs.String("name", "", "Watcher name (required)")
	port := fs.Int("port", 0, "Port for webhook adapter")
	topic := fs.String("topic", "", "Topic for ntfy or slack adapter")
	// --secret is DEPRECATED and refused at runtime (audit M2): an inline secret
	// leaks via /proc/<pid>/cmdline, `ps`, and shell history. Source the github
	// or webhook secret from $GITHUB_WEBHOOK_SECRET / $WEBHOOK_SECRET or
	// --secret-file (chmod 600).
	secret := fs.String("secret", "", "DEPRECATED/insecure: use $GITHUB_WEBHOOK_SECRET / $WEBHOOK_SECRET or --secret-file")
	secretFile := fs.String("secret-file", "", "Path to a chmod-600 file holding the github or webhook secret (webhook: generated when not given)")
	noSecret := fs.Bool("no-secret", false, "webhook only: accept unsigned requests from local processes (not recommended)")
	server := fs.String("server", "", "ntfy server URL for ntfy or slack adapter (default "+watcher.DefaultNtfyServer+")")
	tokenFile := fs.String("token-file", "", "Path to a chmod-600 file holding an ntfy access token (or set $NTFY_TOKEN)")
	randomTopic := fs.Bool("random-topic", false, "Generate a random, hard-to-guess topic for ntfy or slack adapter")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck watcher create <type> --name <name> [options]")
		fmt.Println()
		fmt.Println("Types: webhook, ntfy, github, slack")
		fmt.Println()
		fmt.Println("Creates a watcher under a name it does not already hold. If the name is")
		fmt.Println("already registered, or a watcher.toml for it already exists, this command")
		fmt.Println("fails: agent-deck never overwrites a watcher config. Edit that file to")
		fmt.Println("change an existing watcher's settings.")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
	}

	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}

	remaining := fs.Args()
	if len(remaining) < 1 {
		fmt.Fprintln(os.Stderr, "Error: adapter type is required")
		fmt.Fprintln(os.Stderr)
		fs.Usage()
		exitCLI(1)
	}
	adapterType := remaining[0]

	// Validate type (T-16-01)
	if !isValidWatcherType(adapterType) {
		fmt.Fprintf(os.Stderr, "Error: unknown adapter type %q. Valid types: %v\n", adapterType, validWatcherTypes)
		exitCLI(1)
	}

	if *name == "" {
		fmt.Fprintln(os.Stderr, "Error: --name is required")
		exitCLI(1)
	}

	// Validate type-specific required flags
	var githubSecret, webhookSecret, ntfyToken string
	switch adapterType {
	case "webhook":
		if *port == 0 {
			fmt.Fprintln(os.Stderr, "Error: --port is required for webhook adapter")
			exitCLI(1)
		}
		s, err := resolveWebhookSecret(*secret, *secretFile, *noSecret, os.Getenv)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			exitCLI(1)
		}
		webhookSecret = s
	case "ntfy", "slack":
		if *topic != "" && *randomTopic {
			fmt.Fprintln(os.Stderr, "Error: --topic and --random-topic cannot be used together")
			exitCLI(1)
		}
		if *randomTopic {
			t, err := watcher.RandomNtfyTopic()
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				exitCLI(1)
			}
			*topic = t
		}
		if *topic == "" {
			fmt.Fprintf(os.Stderr, "Error: --topic (or --random-topic) is required for %s adapter\n", adapterType)
			exitCLI(1)
		}
		// Like the github secret, the token never comes from a CLI arg.
		tok, err := resolveNtfyToken(*tokenFile, os.Getenv)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			exitCLI(1)
		}
		ntfyToken = tok
	case "github":
		// Audit M2: never accept the HMAC secret as a process-visible CLI arg.
		s, err := resolveGithubWebhookSecret(*secret, *secretFile, os.Getenv)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			exitCLI(1)
		}
		githubSecret = s
	}

	db, err := openWatcherDBFor(profile, session.MayCreateProfile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}
	defer db.Close()

	configPath, err := session.WatcherNameDir(*name)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error resolving watcher dir: %v\n", err)
		exitCLI(1)
	}

	// A watcher is published as two artifacts that have to describe the same
	// command: the watcher.toml the engine reads its [source] settings from, and
	// the state db row that makes the watcher visible. So the name is rejected
	// unless it is fresh in both, before either is touched (review on #1888).
	//
	// Without this check a duplicate create wrote one and not the other:
	// SaveWatcher is INSERT OR REPLACE over a UNIQUE name, so the second create
	// swapped in a row carrying a fresh id — orphaning that watcher's
	// watcher_events rows, which key on the old id — while the config kept the
	// first create's settings, and still printed "Created watcher" at the caller
	// whose settings had been dropped.
	existing, err := db.LoadWatcherByName(*name)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error checking for an existing watcher: %v\n", err)
		exitCLI(1)
	}
	if existing != nil {
		fmt.Fprintf(os.Stderr,
			"Error: watcher %q already exists (type: %s). Edit %s to change its settings, or pick another --name.\n",
			*name, existing.Type, filepath.Join(existing.ConfigPath, "watcher.toml"))
		exitCLI(1)
	}

	// Persist the adapter settings the runtime engine reads back from
	// watcher.toml [source] (see internal/watcher/host.go loadSourceSettings)
	// BEFORE the watcher is published to the state db. Anything only held in a
	// flag here is lost: the engine never sees it, the adapter's Setup fails at
	// startup, and the watcher silently never runs. Writing first means a failed
	// write exits without leaving a registered watcher that can never start
	// (review on #1888).
	//
	// This write is also what claims the name against a create racing this one:
	// the db check above cannot, because two concurrent creates of a fresh name
	// both see no row. Creating watcher.toml is atomic and fails if the file
	// exists, so at most one of them reaches the db and the surviving config and
	// row always come from the same command. Every adapter type writes one, so
	// every create claims its name this way.
	claimedName := true
	switch adapterType {
	case "webhook":
		claimedName, err = writeWebhookWatcherSource(configPath, *port, webhookSecret)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error writing watcher config: %v\n", err)
			exitCLI(1)
		}
	case "github":
		// Audit M2: persist the resolved HMAC secret at 0600, never to a
		// process arg / state.db.
		claimedName, err = writeGithubWatcherSecret(configPath, githubSecret, *port)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error writing watcher secret: %v\n", err)
			exitCLI(1)
		}
	case "ntfy", "slack":
		claimedName, err = writeTopicWatcherSource(configPath, adapterType, *topic, *server, ntfyToken)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error writing watcher config: %v\n", err)
			exitCLI(1)
		}
	}
	if !claimedName {
		// A config with no row behind it: left by `watcher import`, by an
		// interrupted create, or by a create that raced this one and won. The
		// name is not fresh either way, and the existing file is never
		// overwritten — it may carry hand-written [routing] — so registering the
		// row now would publish a watcher that runs settings this command never
		// supplied.
		//
		// The rejected value is deliberately not echoed: an ntfy/slack topic is
		// a bearer capability (anyone who learns it can read and publish to it)
		// and stderr outlives the command in scrollback, CI logs and terminal
		// recordings (review on #1888).
		fmt.Fprintf(os.Stderr,
			"Error: %s already exists and was left untouched; agent-deck never overwrites a watcher config.\n"+
				"Set this watcher's values under [source] in that file, or remove the file and re-run to generate it.\n",
			filepath.Join(configPath, "watcher.toml"))
		exitCLI(1)
	}

	now := time.Now()
	row := statedb.WatcherRow{
		ID:         uuid.New().String(),
		Name:       *name,
		Type:       adapterType,
		ConfigPath: configPath,
		Status:     "stopped",
		Conductor:  "",
		CreatedAt:  now,
		UpdatedAt:  now,
	}

	if err := db.SaveWatcher(&row); err != nil {
		fmt.Fprintf(os.Stderr, "Error saving watcher: %v\n", err)
		exitCLI(1)
	}

	if err := session.SaveWatcherMeta(&session.WatcherMeta{
		Name:      *name,
		Type:      adapterType,
		CreatedAt: now.Format(time.RFC3339),
	}); err != nil {
		fmt.Fprintf(os.Stderr, "Error saving watcher meta: %v\n", err)
		exitCLI(1)
	}

	fmt.Printf("Created watcher: %s (type: %s)\n", *name, adapterType)
	if adapterType == "webhook" {
		printWebhookSecretHelp(*name, filepath.Join(configPath, "watcher.toml"), *port, webhookSecret != "")
	}
	if adapterType == "ntfy" || adapterType == "slack" {
		if *randomTopic {
			// The topic is a bearer capability: point at it, never print it.
			fmt.Printf("Generated a random topic; it is stored as topic under [source] in %s\n",
				filepath.Join(configPath, "watcher.toml"))
		}
		if msg := watcher.PublicNtfyTopicWarning(adapterType, *server, *topic, ntfyToken); msg != "" {
			fmt.Fprintf(os.Stderr, "Warning: %s\n", msg)
		}
	}
}

// resolveWebhookSecret sources the webhook watcher's shared secret the same
// way as the github one, from $WEBHOOK_SECRET or --secret-file (chmod 600),
// never an inline --secret. With neither it generates a random one, so a new
// webhook watcher only accepts signed requests; --no-secret opts out and
// returns "".
func resolveWebhookSecret(inlineSecret, secretFile string, noSecret bool, getenv func(string) string) (string, error) {
	if strings.TrimSpace(inlineSecret) != "" {
		return "", errors.New("--secret is insecure (visible in ps / /proc / shell history); " +
			"provide the webhook secret via $WEBHOOK_SECRET or --secret-file <path> (chmod 600), or omit both to generate one")
	}
	env := getenv("WEBHOOK_SECRET")
	if noSecret {
		if env != "" || secretFile != "" {
			return "", errors.New("--no-secret cannot be combined with $WEBHOOK_SECRET or --secret-file")
		}
		return "", nil
	}
	if env != "" {
		if err := watcher.CheckWebhookSecret(env); err != nil {
			return "", fmt.Errorf("$WEBHOOK_SECRET %v", err)
		}
		return strings.TrimSpace(env), nil
	}
	if secretFile != "" {
		s, err := readSecretFile(secretFile)
		if err != nil {
			return "", err
		}
		if err := watcher.CheckWebhookSecret(s); err != nil {
			return "", fmt.Errorf("--secret-file %s %v", secretFile, err)
		}
		return s, nil
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate webhook secret: %w", err)
	}
	return hex.EncodeToString(raw), nil
}

// printWebhookSecretHelp tells the user where the webhook secret is stored and
// how a sender signs with it. The secret itself is never printed, and the
// examples read it from the file, so it never appears in a process's
// arguments either.
func printWebhookSecretHelp(name, tomlPath string, port int, hasSecret bool) {
	if !hasSecret {
		fmt.Printf("WARNING: webhook watcher %q accepts unsigned requests from any local process.\n", name)
		fmt.Printf("To require a signature, add secret = \"<random hex, e.g. from: openssl rand -hex 32>\" under [source] in %s (chmod 600).\n", tomlPath)
		return
	}
	fmt.Printf("Its secret is stored in %s ([source] secret, chmod 600); requests without it get 401.\n", tomlPath)
	fmt.Println("Sign each request: X-Webhook-Timestamp is the unix time (within 5 minutes of this")
	fmt.Println("machine's clock) and X-Webhook-Signature-256 is sha256=<hex HMAC-SHA256 of")
	fmt.Println("timestamp, X-Webhook-Sender (\"\" if none) and body, joined by newlines>.")
	fmt.Println("Each signature is accepted once (a replay gets 409). This example reads the")
	fmt.Println("secret from the file, so it never appears on a command line:")
	fmt.Println("python3 - <<'EOF'")
	fmt.Println("import hashlib, hmac, re, time, urllib.request")
	fmt.Printf("toml = open(%q).read()\n", tomlPath)
	fmt.Println(`secret = re.search(r'^secret = "(.*)"$', toml, re.M).group(1).encode()`)
	fmt.Println(`body, sender, ts = b'{"text":"hello"}', 'my-service', str(int(time.time()))`)
	fmt.Println(`sig = hmac.new(secret, (ts + '\n' + sender + '\n').encode() + body, hashlib.sha256).hexdigest()`)
	fmt.Printf("req = urllib.request.Request('http://127.0.0.1:%d/webhook', data=body, headers={\n", port)
	fmt.Println(`    'X-Webhook-Timestamp': ts, 'X-Webhook-Sender': sender, 'X-Webhook-Signature-256': 'sha256=' + sig})`)
	fmt.Println("print(urllib.request.urlopen(req).status)")
	fmt.Println("EOF")
	header := filepath.Join(filepath.Dir(tomlPath), "token-header")
	fmt.Println("On a loopback bind a request may instead carry the secret itself as X-Webhook-Token,")
	fmt.Println("kept in a chmod-600 header file. Any local process that sees such a request can")
	fmt.Println("replay it; on any other bind the token is refused:")
	fmt.Printf("  (umask 077; printf 'X-Webhook-Token: %%s\\n' \"$(sed -n 's/^secret = \"\\(.*\\)\"$/\\1/p' '%s')\" > '%s')\n", tomlPath, header)
	fmt.Printf("  curl -sS -o /dev/null -w '%%{http_code}\\n' http://127.0.0.1:%d/webhook -H @'%s' -H 'X-Webhook-Sender: my-service' --data-binary 'hello'\n", port, header)
}

// resolveGithubWebhookSecret sources the GitHub webhook HMAC secret WITHOUT ever
// accepting it as a process-visible CLI argument (audit M2). Resolution order:
// the GITHUB_WEBHOOK_SECRET env var, then --secret-file (which must be chmod 600).
// An inline --secret is refused because CLI args leak via /proc/<pid>/cmdline,
// `ps auxww`, and shell history. getenv is injected for testability.
func resolveGithubWebhookSecret(inlineSecret, secretFile string, getenv func(string) string) (string, error) {
	if strings.TrimSpace(inlineSecret) != "" {
		return "", errors.New("--secret is insecure (visible in ps / /proc / shell history); " +
			"provide the github webhook secret via $GITHUB_WEBHOOK_SECRET or --secret-file <path> (chmod 600)")
	}
	if env := strings.TrimSpace(getenv("GITHUB_WEBHOOK_SECRET")); env != "" {
		return env, nil
	}
	if secretFile != "" {
		return readSecretFile(secretFile)
	}
	return "", errors.New("github adapter requires a webhook secret: " +
		"set $GITHUB_WEBHOOK_SECRET or pass --secret-file <path> (chmod 600)")
}

// resolveNtfyToken sources the optional ntfy access token for an ntfy/slack
// watcher the same way as the github secret: the NTFY_TOKEN env var, then
// --token-file (which must be chmod 600). No token is not an error.
func resolveNtfyToken(tokenFile string, getenv func(string) string) (string, error) {
	if env := strings.TrimSpace(getenv("NTFY_TOKEN")); env != "" {
		return env, nil
	}
	if tokenFile != "" {
		return readSecretFileFlag("--token-file", tokenFile)
	}
	return "", nil
}

// readSecretFile reads a secret from path, refusing files that are group- or
// world-accessible (any bit beyond 0600) so a leaked secret file is caught early.
func readSecretFile(path string) (string, error) {
	return readSecretFileFlag("--secret-file", path)
}

// readSecretFileFlag is readSecretFile with the flag name used in its errors.
func readSecretFileFlag(flagName, path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("cannot read %s: %w", flagName, err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return "", fmt.Errorf("%s %s has insecure permissions %#o; chmod 600 it", flagName, path, perm)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("cannot read %s: %w", flagName, err)
	}
	secret := strings.TrimSpace(string(data))
	if secret == "" {
		return "", fmt.Errorf("%s %s is empty", flagName, path)
	}
	return secret, nil
}

// writeGithubWatcherSecret writes the HMAC secret into the [source] table of
// the effective watcher/<name>/watcher.toml at 0600, which is the location the
// runtime engine loads it from (internal/watcher/host.go loadSourceSettings).
// Port is stored as a TOML string so it decodes into the engine's
// map[string]string Settings. Audit M2.
//
// Reports false when a watcher.toml is already there: see
// createWatcherSourceToml for why the file is never replaced.
func writeGithubWatcherSecret(dir, secret string, port int) (bool, error) {
	settings := [][2]string{{"secret", secret}}
	if port != 0 {
		settings = append(settings, [2]string{"port", fmt.Sprintf("%d", port)})
	}
	return createWatcherSourceToml(dir,
		"# Auto-generated by: agent-deck watcher create github\n"+
			"# Secret is stored here (chmod 600), never passed as a CLI arg.\n",
		settings)
}

// writeWebhookWatcherSource persists the webhook --port into the [source]
// table of watcher/<name>/watcher.toml. Without it the port given on the
// command line never reaches the engine, and WebhookAdapter falls back to its
// default 18460, so every webhook watcher contends for one port (#2532).
// A non-empty secret is stored with it, in the same 0600 file.
func writeWebhookWatcherSource(dir string, port int, secret string) (bool, error) {
	settings := [][2]string{{"port", fmt.Sprintf("%d", port)}}
	if secret != "" {
		settings = append(settings, [2]string{"secret", secret})
	}
	return createWatcherSourceToml(dir,
		"# Auto-generated by: agent-deck watcher create webhook\n",
		settings)
}

// writeTopicWatcherSource persists the ntfy/slack --topic into the [source]
// table of watcher/<name>/watcher.toml. Without it the topic given on the
// command line never reaches the engine, whose adapters require
// Settings["topic"] and fail Setup without it. A non-empty server and access
// token are stored alongside it (the file is 0600).
func writeTopicWatcherSource(dir, adapterType, topic, server, token string) (bool, error) {
	header := fmt.Sprintf("# Auto-generated by: agent-deck watcher create %s\n", adapterType)
	settings := [][2]string{{"topic", topic}}
	if server != "" {
		settings = append(settings, [2]string{"server", server})
	}
	if token != "" {
		header += "# Access token is stored here (chmod 600), never passed as a CLI arg.\n"
		settings = append(settings, [2]string{"token", token})
	}
	return createWatcherSourceToml(dir, header, settings)
}

// createWatcherSourceToml writes a [source] table to watcher/<name>/watcher.toml
// at 0600 and only ever creates that file, reporting false when the name is
// already held so the caller can refuse rather than publish over it.
//
// An existing watcher.toml is never overwritten: `agent-deck watcher import`
// and hand-edited configs keep [watcher] and [routing] tables in the same file,
// and clobbering them would lose a user's routing (and, on the github path, the
// secret a running watcher is verifying signatures with).
//
// The no-overwrite guarantee is enforced by os.Link rather than a stat-then-write
// (review on #1888): a stat only proves the file was absent a moment ago, so a
// racing writer could still be clobbered. Linking the fully-written temp file
// into place is a single atomic operation that fails with EEXIST if anything
// already holds the name, which also means a concurrent reader never observes a
// half-written config. That atomicity is what makes this file usable as the
// name claim two concurrent `watcher create` runs contend for.
func createWatcherSourceToml(dir, header string, settings [][2]string) (bool, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, fmt.Errorf("create watcher dir: %w", err)
	}

	content := renderWatcherSourceToml(header, settings)

	// os.CreateTemp guarantees a name no other writer holds — including another
	// goroutine in this same process, which a pid-derived name would not.
	// It creates at 0600, matching the final file.
	tmp, err := os.CreateTemp(dir, "watcher.toml.tmp.*")
	if err != nil {
		return false, fmt.Errorf("create watcher.toml.tmp: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.WriteString(content); err != nil {
		tmp.Close()
		return false, fmt.Errorf("write watcher.toml.tmp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return false, fmt.Errorf("close watcher.toml.tmp: %w", err)
	}

	if err := os.Link(tmpPath, filepath.Join(dir, "watcher.toml")); err != nil {
		if errors.Is(err, os.ErrExist) {
			return false, nil
		}
		return false, fmt.Errorf("create watcher.toml: %w", err)
	}
	return true, nil
}

// renderWatcherSourceToml builds the file body: the given header, then a
// [source] table with the settings in the order supplied so the output is
// deterministic. Values are TOML strings so they decode into the engine's
// map[string]string Settings.
func renderWatcherSourceToml(header string, settings [][2]string) string {
	var b strings.Builder
	b.WriteString(header)
	b.WriteString("\n[source]\n")
	for _, setting := range settings {
		fmt.Fprintf(&b, "%s = %q\n", setting[0], setting[1])
	}
	return b.String()
}

// handleWatcherStart marks a watcher as running in statedb.
func handleWatcherStart(profile string, args []string) {
	fs := flag.NewFlagSet("watcher start", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Println("Usage: agent-deck watcher start <name>")
	}
	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "Error: watcher name is required")
		fs.Usage()
		exitCLI(1)
	}
	name := fs.Arg(0)

	db, err := openWatcherDB(profile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}
	defer db.Close()

	w, err := db.LoadWatcherByName(name)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}
	if w == nil {
		fmt.Fprintf(os.Stderr, "Error: watcher %q not found\n", name)
		exitCLI(1)
	}

	if err := db.UpdateWatcherStatus(w.ID, "running"); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}

	// One TUI, web or web --no-tui process per profile owns the watcher
	// engine (#2530), and applies a start or stop while it runs (#2739).
	fmt.Printf("Started watcher: %s (%s)\n", name, watcherApplyHint)
}

// handleWatcherStop marks a watcher as stopped in statedb.
func handleWatcherStop(profile string, args []string) {
	fs := flag.NewFlagSet("watcher stop", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Println("Usage: agent-deck watcher stop <name>")
	}
	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "Error: watcher name is required")
		fs.Usage()
		exitCLI(1)
	}
	name := fs.Arg(0)

	db, err := openWatcherDB(profile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}
	defer db.Close()

	w, err := db.LoadWatcherByName(name)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}
	if w == nil {
		fmt.Fprintf(os.Stderr, "Error: watcher %q not found\n", name)
		exitCLI(1)
	}

	if err := db.UpdateWatcherStatus(w.ID, "stopped"); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}

	fmt.Printf("Stopped watcher: %s (%s)\n", name, watcherApplyHint)
}

// watcherApplyHint says when a watcher change takes effect (#2739).
const watcherApplyHint = "the profile's watcher engine, in an agent-deck TUI or web process, applies it within seconds; `agent-deck watcher reload` applies it now and reports what changed, or that an engine of an older agent-deck needs its process restarted"

// watcherReloadResult is the JSON schema for `agent-deck watcher reload --json`.
type watcherReloadResult struct {
	Profile       string                `json:"profile"`
	EngineRunning bool                  `json:"engine_running"`
	OwnerPID      int                   `json:"owner_pid,omitempty"`
	Applied       bool                  `json:"applied"`
	Report        *watcher.ReloadReport `json:"report,omitempty"`
	Message       string                `json:"message"`
}

// handleWatcherReload asks the profile's watcher engine to apply the watchers,
// their [source] settings and clients.json now, and prints what it changed
// (#2739). Exit status 1 when no engine answered, the engine could not read
// the watchers, an adapter failed to start or clients.json did not parse.
func handleWatcherReload(profile string, args []string) {
	fs := flag.NewFlagSet("watcher reload", flag.ContinueOnError)
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	timeout := fs.Duration("timeout", 15*time.Second, "How long to wait for the engine to answer")
	fs.Usage = func() {
		fmt.Println("Usage: agent-deck watcher reload [--json] [--timeout 15s]")
		fmt.Println()
		fmt.Println("Apply started, stopped and edited watchers and clients.json routes to the")
		fmt.Println("profile's running watcher engine now, and retry watchers that failed to start.")
		fmt.Println("The engine also applies changes by itself within seconds.")
	}
	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}

	res, failed, err := watcherReload(profile, *timeout)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}

	if *jsonOutput {
		out, _ := json.MarshalIndent(res, "", "  ")
		fmt.Println(string(out))
	} else {
		fmt.Println(res.Message)
		if rep := res.Report; rep != nil {
			for _, f := range rep.Failed {
				fmt.Printf("  failed: %s\n", f)
			}
			if rep.RoutesError != "" {
				fmt.Printf("  routes kept: %s\n", rep.RoutesError)
			}
		}
	}
	if failed {
		exitCLI(1)
	}
}

// watcherReload asks profile's engine owner to reload and waits up to
// timeout for its answer. failed reports what makes `watcher reload` exit 1.
func watcherReload(profile string, timeout time.Duration) (res watcherReloadResult, failed bool, err error) {
	resolved, err := session.ResolveProfileForStorage(profile)
	if err != nil {
		return res, true, fmt.Errorf("resolving profile: %w", err)
	}
	res.Profile = resolved
	pid, running, err := watcher.EngineOwnerPID(resolved)
	if err != nil {
		return res, true, err
	}
	res.EngineRunning, res.OwnerPID = running, pid
	if !running {
		res.Message = "No watcher engine runs for this profile. The agent-deck TUI or web process that starts one reads the current watchers and routes."
		return res, false, nil
	}
	requested := time.Now()
	token, err := watcher.RequestReload(resolved)
	if err != nil {
		return res, true, err
	}
	res.Report = waitWatcherReload(resolved, token, requested, timeout)
	switch rep := res.Report; {
	case rep == nil:
		res.Message = fmt.Sprintf("The watcher engine (%s) did not answer within %s. An engine of an agent-deck older than this one applies watcher changes only when its process restarts.", watcherOwnerDesc(pid), timeout)
		return res, true, nil
	case rep.Error != "":
		res.Applied = true
		res.Message = "The watcher engine could not read the watchers: " + rep.Error
		return res, true, nil
	default:
		res.Applied = true
		res.Message = watcherReloadSummary(rep)
		return res, len(rep.Failed) > 0 || rep.RoutesError != "", nil
	}
}

// waitWatcherReload waits up to timeout for the engine's answer to token. An
// answer to a later request (another `watcher reload` replaced this one's
// token) from a pass that started after this one was made covers it too.
func waitWatcherReload(profile, token string, requested time.Time, timeout time.Duration) *watcher.ReloadReport {
	deadline := time.Now().Add(timeout)
	for {
		if rep, err := watcher.ReadReloadReport(profile); err == nil && rep != nil &&
			(rep.Request == token || !rep.StartedAt.Before(requested)) {
			return rep
		}
		if time.Now().After(deadline) {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func watcherOwnerDesc(pid int) string {
	if pid > 0 {
		return fmt.Sprintf("pid %d", pid)
	}
	return "pid unknown"
}

// watcherReloadSummary is the one-line text form of rep.
func watcherReloadSummary(rep *watcher.ReloadReport) string {
	var parts []string
	add := func(label string, names []string) {
		if len(names) > 0 {
			parts = append(parts, label+" "+strings.Join(names, ", "))
		}
	}
	add("started", rep.Started)
	add("stopped", rep.Stopped)
	add("restarted", rep.Restarted)
	if n := len(rep.Failed); n > 0 {
		parts = append(parts, fmt.Sprintf("%d failed to start", n))
	}
	if rep.RoutesReloaded {
		parts = append(parts, "routes reloaded")
	}
	if len(parts) == 0 {
		return fmt.Sprintf("Watcher engine (pid %d) reloaded: nothing changed (%d watchers running).", rep.PID, rep.Unchanged)
	}
	return fmt.Sprintf("Watcher engine (pid %d) reloaded: %s; %d unchanged.", rep.PID, strings.Join(parts, "; "), rep.Unchanged)
}

// handleWatcherList lists all watchers with name, type, status, event rate, and health.
func handleWatcherList(profile string, args []string) {
	fs := flag.NewFlagSet("watcher list", flag.ContinueOnError)
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	fs.Usage = func() {
		fmt.Println("Usage: agent-deck watcher list [--json]")
	}
	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}

	db, err := openWatcherDB(profile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}
	defer db.Close()

	watchers, err := db.LoadWatchers()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error loading watchers: %v\n", err)
		exitCLI(1)
	}

	cutoff := time.Now().Add(-time.Hour)
	entries := make([]watcherListEntry, 0, len(watchers))
	for _, w := range watchers {
		events, _ := db.LoadWatcherEvents(w.ID, 100)
		var eventsLastHour int
		for _, e := range events {
			if e.CreatedAt.After(cutoff) {
				eventsLastHour++
			}
		}

		var health string
		switch {
		case w.Status == "stopped":
			health = "stopped"
		case eventsLastHour > 0:
			health = "healthy"
		default:
			health = "unknown"
		}

		entry := watcherListEntry{
			Name:          w.Name,
			Type:          w.Type,
			Status:        w.Status,
			EventsPerHour: float64(eventsLastHour),
			Health:        health,
		}
		populateStateFields(&entry)
		entries = append(entries, entry)
	}

	if *jsonOutput {
		out, _ := json.MarshalIndent(entries, "", "  ")
		fmt.Println(string(out))
		return
	}

	if len(entries) == 0 {
		fmt.Println("No watchers configured.")
		fmt.Println("Run 'agent-deck watcher create <type> --name <name>' to create one.")
		return
	}

	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tTYPE\tSTATUS\tEVENTS/HR\tHEALTH")
	for _, e := range entries {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%.0f\t%s\n", e.Name, e.Type, e.Status, e.EventsPerHour, e.Health)
	}
	tw.Flush()
}

// handleWatcherStatus shows detailed info for a named watcher including recent events.
func handleWatcherStatus(profile string, args []string) {
	fs := flag.NewFlagSet("watcher status", flag.ContinueOnError)
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	fs.Usage = func() {
		fmt.Println("Usage: agent-deck watcher status <name> [--json]")
	}

	// Extract positional arg before flags
	var name string
	var flagArgs []string
	for _, arg := range args {
		if len(arg) > 0 && arg[0] == '-' {
			flagArgs = append(flagArgs, arg)
		} else if name == "" {
			name = arg
		} else {
			flagArgs = append(flagArgs, arg)
		}
	}

	if err := parseCLIFlags(fs, normalizeArgs(fs, flagArgs)); err != nil {
		exitCLI(1)
	}

	if name == "" {
		fmt.Fprintln(os.Stderr, "Error: watcher name is required")
		fs.Usage()
		exitCLI(1)
	}

	db, err := openWatcherDB(profile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}
	defer db.Close()

	w, err := db.LoadWatcherByName(name)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}
	if w == nil {
		fmt.Fprintf(os.Stderr, "Error: watcher %q not found\n", name)
		exitCLI(1)
	}

	meta, _ := session.LoadWatcherMeta(name)
	events, _ := db.LoadWatcherEvents(w.ID, 10)
	undelivered, undeliveredErr := watcherUndelivered(profile, w.ID)
	refused, refusedErr := db.LoadWatcherDeliveryRefusals(w.ID)
	now := time.Now()

	if *jsonOutput {
		type eventOut struct {
			Timestamp string `json:"timestamp"`
			Sender    string `json:"sender"`
			Subject   string `json:"subject"`
			RoutedTo  string `json:"routed_to"`
		}
		type undeliveredOut struct {
			Conductor        string `json:"conductor"`
			Count            int    `json:"count"`
			OldestQueuedAt   string `json:"oldest_queued_at"`
			OldestAgeSeconds int64  `json:"oldest_age_seconds"`
		}
		type refusedOut struct {
			Conductor      string `json:"conductor"`
			Count          int    `json:"count"`
			FirstRefusedAt string `json:"first_refused_at"`
			LastRefusedAt  string `json:"last_refused_at"`
		}
		type output struct {
			ID         string     `json:"id"`
			Name       string     `json:"name"`
			Type       string     `json:"type"`
			Status     string     `json:"status"`
			ConfigPath string     `json:"config_path"`
			Conductor  string     `json:"conductor"`
			CreatedAt  string     `json:"created_at"`
			UpdatedAt  string     `json:"updated_at"`
			Events     []eventOut `json:"recent_events"`
			// Undelivered: routed events still waiting in the send queue for
			// their conductor, per conductor (#2537). It is null when the
			// queue could not be read, with UndeliveredError saying why, so
			// a monitor does not read that as nothing waiting.
			Undelivered      []undeliveredOut `json:"undelivered"`
			UndeliveredError string           `json:"undelivered_error,omitempty"`
			// Refused: routed events refused because this watcher's queue
			// for a conductor was full, per conductor. They are stored in
			// recent_events like the others but were never delivered. Null
			// with RefusedError when the count could not be read.
			Refused      []refusedOut `json:"refused"`
			RefusedError string       `json:"refused_error,omitempty"`
		}
		out := output{
			ID:          w.ID,
			Name:        w.Name,
			Type:        w.Type,
			Status:      w.Status,
			ConfigPath:  w.ConfigPath,
			Conductor:   w.Conductor,
			CreatedAt:   w.CreatedAt.Format(time.RFC3339),
			UpdatedAt:   w.UpdatedAt.Format(time.RFC3339),
			Undelivered: []undeliveredOut{},
			Refused:     []refusedOut{},
		}
		if refusedErr != nil {
			out.Refused, out.RefusedError = nil, refusedErr.Error()
		}
		for _, r := range refused {
			out.Refused = append(out.Refused, refusedOut{
				Conductor:      r.Conductor,
				Count:          r.Count,
				FirstRefusedAt: r.FirstRefusedAt.UTC().Format(time.RFC3339),
				LastRefusedAt:  r.LastRefusedAt.UTC().Format(time.RFC3339),
			})
		}
		if undeliveredErr != nil {
			out.Undelivered, out.UndeliveredError = nil, undeliveredErr.Error()
		}
		for _, p := range undelivered {
			out.Undelivered = append(out.Undelivered, undeliveredOut{
				Conductor:        p.Conductor,
				Count:            p.Count,
				OldestQueuedAt:   p.Oldest.UTC().Format(time.RFC3339),
				OldestAgeSeconds: int64(now.Sub(p.Oldest).Seconds()),
			})
		}
		for _, e := range events {
			out.Events = append(out.Events, eventOut{
				Timestamp: e.CreatedAt.Format(time.RFC3339),
				Sender:    e.Sender,
				Subject:   e.Subject,
				RoutedTo:  e.RoutedTo,
			})
		}
		data, _ := json.MarshalIndent(out, "", "  ")
		fmt.Println(string(data))
		return
	}

	fmt.Printf("Watcher: %s\n", w.Name)
	fmt.Printf("  Type:    %s\n", w.Type)
	fmt.Printf("  Status:  %s\n", w.Status)
	fmt.Printf("  ID:      %s\n", w.ID)
	if meta != nil {
		fmt.Printf("  Created: %s\n", meta.CreatedAt)
	}
	if w.Conductor != "" {
		fmt.Printf("  Conductor: %s\n", w.Conductor)
	}
	switch {
	case undeliveredErr != nil:
		fmt.Printf("  Undelivered: unknown (%v)\n", undeliveredErr)
	case len(undelivered) == 0:
		fmt.Println("  Undelivered: none")
	default:
		for _, p := range undelivered {
			fmt.Printf("  Undelivered: %d for %s, oldest queued %s ago\n",
				p.Count, p.Conductor, now.Sub(p.Oldest).Round(time.Second))
		}
	}
	if refusedErr != nil {
		fmt.Printf("  Refused: unknown (%v)\n", refusedErr)
	}
	for _, r := range refused {
		fmt.Printf("  Refused: %d for %s (delivery queue full, not delivered), first %s, last %s\n",
			r.Count, r.Conductor, r.FirstRefusedAt.Format("2006-01-02 15:04:05"), r.LastRefusedAt.Format("2006-01-02 15:04:05"))
	}
	fmt.Println()

	if len(events) == 0 {
		fmt.Println("Recent Events: (none)")
	} else {
		fmt.Println("Recent Events:")
		tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "TIMESTAMP\tSENDER\tSUBJECT\tROUTED_TO")
		for _, e := range events {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n",
				e.CreatedAt.Format("2006-01-02 15:04:05"),
				e.Sender, e.Subject, e.RoutedTo)
		}
		tw.Flush()
	}
}

// watcherUndelivered returns the watcher's routed events still waiting in the
// profile's send queue for their conductor, per conductor (#2537).
func watcherUndelivered(profile, watcherID string) ([]watcher.PendingDelivery, error) {
	dbPath, err := session.GetDBPathForProfile(profile)
	if err != nil {
		return nil, err
	}
	pending, err := watcher.PendingDeliveries(sendqueue.Dir(filepath.Dir(dbPath)))
	if err != nil {
		return nil, err
	}
	return pending[watcherID], nil
}

// handleWatcherTest runs a synthetic event through the router for the named watcher.
func handleWatcherTest(profile string, args []string) {
	fs := flag.NewFlagSet("watcher test", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Println("Usage: agent-deck watcher test <name>")
	}
	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "Error: watcher name is required")
		fs.Usage()
		exitCLI(1)
	}
	name := fs.Arg(0)

	db, err := openWatcherDB(profile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}
	defer db.Close()

	w, err := db.LoadWatcherByName(name)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}
	if w == nil {
		fmt.Fprintf(os.Stderr, "Error: watcher %q not found\n", name)
		exitCLI(1)
	}

	// Load clients.json and build router
	router, err := watcher.LoadFromWatcherDir()
	if err != nil {
		fmt.Printf("Routing config: not available (%v)\n", err)
		fmt.Printf("  Create %s to enable routing.\n", watcherClientsPathForDisplay())
		return
	}

	// Synthetic event
	testSender := "test@synthetic.local"
	result := router.Match(testSender)

	fmt.Printf("Watcher: %s (type: %s)\n", w.Name, w.Type)
	fmt.Printf("Sender:  %s\n", testSender)
	fmt.Printf("Subject: Test event from watcher test command\n")
	fmt.Printf("Time:    %s\n", time.Now().Format(time.RFC3339))
	fmt.Println()

	if result == nil {
		fmt.Println("Match:   none")
		fmt.Println("Routes to: (no matching route — would go to triage)")
	} else {
		fmt.Printf("Match:   %s\n", result.MatchType)
		fmt.Printf("Routes to conductor: %s\n", result.Conductor)
		if result.Group != "" {
			fmt.Printf("Group:   %s\n", result.Group)
		}
	}
}

// handleWatcherRoutes lists all routing rules from clients.json.
func handleWatcherRoutes(profile string, args []string) {
	fs := flag.NewFlagSet("watcher routes", flag.ContinueOnError)
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	fs.Usage = func() {
		fmt.Println("Usage: agent-deck watcher routes [--json]")
	}
	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}
	_ = profile

	watcherDir, err := session.WatcherDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error resolving watcher directory: %v\n", err)
		exitCLI(1)
	}
	clientsPath := filepath.Join(watcherDir, "clients.json")

	clients, err := watcher.LoadClientsJSON(clientsPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error loading clients.json: %v\n", err)
		fmt.Fprintln(os.Stderr, "Run 'agent-deck watcher import <channels.json>' to generate client routing rules.")
		exitCLI(1)
	}

	if *jsonOutput {
		out, _ := json.MarshalIndent(clients, "", "  ")
		fmt.Println(string(out))
		return
	}

	if len(clients) == 0 {
		fmt.Println("No routing rules configured.")
		return
	}

	// Sort for stable output
	keys := make([]string, 0, len(clients))
	for k := range clients {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SENDER\tCONDUCTOR\tGROUP\tNAME")
	for _, k := range keys {
		e := clients[k]
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", k, e.Conductor, e.Group, e.Name)
	}
	tw.Flush()
}

// handleWatcherImport reads a bash issue-watcher channels.json and generates
// Go watcher configuration files (watcher.toml per channel + clients.json entries).
func handleWatcherImport(profile string, args []string) {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "Usage: agent-deck watcher import <path-to-channels.json>")
		exitCLI(1)
	}

	inputPath := filepath.Clean(args[0])

	// Resolve output directory via session.WatcherDir()
	outputDir, err := session.WatcherDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error resolving watcher directory: %v\n", err)
		exitCLI(1)
	}

	if err := importChannels(inputPath, outputDir); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}
}

// parseChannelsJSON reads and parses a channels.json file.
// Returns the parsed channel map or an error if the file cannot be read or parsed.
func parseChannelsJSON(path string) (map[string]channelConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read channels.json: %w", err)
	}
	var channels map[string]channelConfig
	if err := json.Unmarshal(data, &channels); err != nil {
		return nil, fmt.Errorf("parse channels.json: %w", err)
	}
	if channels == nil {
		channels = make(map[string]channelConfig)
	}
	return channels, nil
}

// generateWatcherToml creates the watcher.toml content for a channel.
func generateWatcherToml(channelID string, cfg channelConfig) string {
	return fmt.Sprintf(`# Auto-generated by: agent-deck watcher import
# Source channel: %s (%s)

[watcher]
name = %q
type = "slack"

[source]
# TODO: set your ntfy topic (all Slack channels share one ntfy topic from the Cloudflare Worker)
topic = ""
server = "https://ntfy.sh"

[routing]
conductor = %q
group = %q
`, channelID, cfg.Name, cfg.Prefix, cfg.Prefix, cfg.Group)
}

// mergeClientsJSON loads existing clients.json (if any), merges new entries, and writes back.
// Existing entries with the same key are overwritten by new entries (idempotent).
// Uses atomic write (temp file + rename) per threat model T-15-09.
func mergeClientsJSON(clientsPath string, newEntries map[string]watcher.ClientEntry) error {
	merged := make(map[string]watcher.ClientEntry)

	// Load existing if present
	if data, err := os.ReadFile(clientsPath); err == nil {
		if err := json.Unmarshal(data, &merged); err != nil {
			return fmt.Errorf("parse existing clients.json: %w", err)
		}
	}

	// Merge new entries (overwrite on key collision)
	for k, v := range newEntries {
		merged[k] = v
	}

	// Marshal with indentation
	data, err := json.MarshalIndent(merged, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal clients.json: %w", err)
	}

	// Atomic write: write to temp file in same directory, then rename
	dir := filepath.Dir(clientsPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create clients.json directory: %w", err)
	}

	tmp, err := os.CreateTemp(dir, ".clients-*.json.tmp")
	if err != nil {
		return fmt.Errorf("create temp file for clients.json: %w", err)
	}
	tmpName := tmp.Name()

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return fmt.Errorf("write temp clients.json: %w", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("close temp clients.json: %w", err)
	}
	if err := os.Rename(tmpName, clientsPath); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("rename temp clients.json: %w", err)
	}

	return nil
}

// importChannels is the core logic for the import command.
// It reads a channels.json file, generates watcher.toml per channel,
// and creates/merges clients.json entries with slack:{CHANNEL_ID} keys.
func importChannels(inputPath, outputDir string) error {
	// Security: validate input path (T-15-07)
	cleanPath := filepath.Clean(inputPath)

	info, err := os.Lstat(cleanPath)
	if err != nil {
		return fmt.Errorf("cannot access %q: %w", cleanPath, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("symlink not allowed: %q", cleanPath)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("not a regular file: %q", cleanPath)
	}

	// Parse channels
	channels, err := parseChannelsJSON(cleanPath)
	if err != nil {
		return err
	}

	// Ensure output directory exists
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}

	// Sort channel IDs for deterministic output
	ids := make([]string, 0, len(channels))
	for id := range channels {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	// Build client entries and generate watcher.toml files
	clientEntries := make(map[string]watcher.ClientEntry, len(channels))

	for _, channelID := range ids {
		cfg := channels[channelID]

		// Create watcher directory
		watcherDir := filepath.Join(outputDir, cfg.Prefix)
		if err := os.MkdirAll(watcherDir, 0o755); err != nil {
			return fmt.Errorf("create watcher dir for %q: %w", cfg.Prefix, err)
		}

		// Write watcher.toml
		tomlContent := generateWatcherToml(channelID, cfg)
		tomlPath := filepath.Join(watcherDir, "watcher.toml")
		if err := os.WriteFile(tomlPath, []byte(tomlContent), 0o644); err != nil {
			return fmt.Errorf("write watcher.toml for %q: %w", cfg.Prefix, err)
		}

		// Build client entry with slack:{CHANNEL_ID} key (D-11, D-12)
		clientKey := fmt.Sprintf("slack:%s", channelID)
		clientEntries[clientKey] = watcher.ClientEntry{
			Conductor: cfg.Prefix,
			Group:     cfg.Group,
			Name:      cfg.Name,
		}
	}

	// Merge clients.json
	clientsPath := filepath.Join(outputDir, "clients.json")
	if err := mergeClientsJSON(clientsPath, clientEntries); err != nil {
		return err
	}

	// Print summary
	fmt.Printf("Imported %d channel(s)\n", len(channels))
	for _, id := range ids {
		cfg := channels[id]
		fmt.Printf("  %s -> %s/watcher.toml\n", id, cfg.Prefix)
	}
	if len(channels) > 0 {
		fmt.Println()
		fmt.Println("Note: Set the ntfy topic in each watcher.toml (all Slack channels")
		fmt.Println("share one ntfy topic from the Cloudflare Worker).")
	}
	fmt.Printf("Clients written to: %s\n", clientsPath)

	return nil
}

// printWatcherHelp prints usage for the watcher subcommand.
func printWatcherHelp() {
	fmt.Println("Usage: agent-deck watcher <command> [args]")
	fmt.Println()
	fmt.Println("Watchers listen for inbound events (webhooks, push notifications,")
	fmt.Println("GitHub events, Slack messages) and route them to conductor sessions")
	fmt.Println("so your running agents can act on them automatically.")
	fmt.Println()
	fmt.Println("Commands:")
	fmt.Println("  create <type> --name <name>   Create a new watcher (types: webhook, ntfy, github, slack)")
	fmt.Println("  start <name>                  Mark a watcher as running (run by the profile's watcher engine)")
	fmt.Println("  stop <name>                   Mark a watcher as stopped")
	fmt.Println("  reload [--json]               Apply watcher and clients.json changes to the running engine now")
	fmt.Println("  list [--json]                 List all watchers with status and event rate")
	fmt.Println("  status <name> [--json]        Show watcher info, recent events and events not delivered yet")
	fmt.Println("  test <name>                   Route a synthetic event to verify routing config")
	fmt.Println("  routes [--json]               Show all routing rules from clients.json")
	fmt.Println("  import <path>                 Migrate bash issue-watcher channels.json to Go watcher config")
	skillPoolPath, err := session.GetSkillPoolPath()
	displaySkillPoolPath := "${XDG_DATA_HOME:-$HOME/.local/share}/agent-deck/skills/pool"
	if err == nil {
		displaySkillPoolPath = FormatPath(skillPoolPath)
	}
	fmt.Printf("  install-skill <skill-name>    Install a skill to %s (e.g. watcher-creator)\n", displaySkillPoolPath)
	fmt.Println()
	fmt.Println("Examples (one per adapter type):")
	fmt.Println()
	fmt.Println("  # Generic HTTP webhook on 127.0.0.1:9000. Requests must be signed with a")
	fmt.Println("  # secret: generated and stored in its watcher.toml unless given by")
	fmt.Println("  # $WEBHOOK_SECRET or --secret-file (chmod 600):")
	fmt.Println("  agent-deck watcher create webhook --name my-webhook --port 9000")
	fmt.Println()
	fmt.Println("  # GitHub repository webhook with HMAC-SHA256 verification")
	fmt.Println("  # Secret comes from the environment or a chmod-600 file, never a CLI arg:")
	fmt.Println("  GITHUB_WEBHOOK_SECRET=... agent-deck watcher create github --name gh-alerts")
	fmt.Println("  agent-deck watcher create github --name gh-alerts --secret-file ~/.gh-webhook-secret")
	fmt.Println()
	fmt.Println("  # ntfy push-notification topic. On the public https://ntfy.sh anyone who")
	fmt.Println("  # knows the topic can read and post to it, so use a random topic:")
	fmt.Println("  agent-deck watcher create ntfy --name phone-alerts --random-topic")
	fmt.Println("  # or an access-protected topic on your own ntfy server (token from the")
	fmt.Println("  # environment or a chmod-600 file, never a CLI arg):")
	fmt.Println("  NTFY_TOKEN=... agent-deck watcher create ntfy --name phone-alerts \\")
	fmt.Println("      --server https://ntfy.example.com --topic phone-alerts")
	fmt.Println()
	fmt.Println("  # Slack-bridged via ntfy topic (see skill for Cloudflare Worker setup)")
	fmt.Println("  agent-deck watcher create slack --name team-slack --random-topic")
	fmt.Println()
	fmt.Println("After creating, activate and inspect:")
	fmt.Println("  agent-deck watcher start <name>")
	fmt.Println("  agent-deck watcher list              # see health + events/hour")
	fmt.Println("  agent-deck watcher test <name>       # fire a synthetic event")
	fmt.Println()
	fmt.Printf("Routing: edit %s to pick which\n", watcherClientsPathForDisplay())
	fmt.Println("conductor / group receives events. See `agent-deck watcher routes` for")
	fmt.Println("the currently-loaded rules across all watchers.")
	fmt.Println()
	fmt.Println("Conversational setup (recommended for first-time use):")
	fmt.Println("  agent-deck watcher install-skill watcher-creator")
	fmt.Println("  # Then inside Claude Code in an agent-deck session, ask:")
	fmt.Println("  # \"Use the watcher-creator skill to set up a GitHub watcher\"")
	fmt.Println()
	fmt.Println("Full reference: https://github.com/asheshgoplani/agent-deck/blob/main/docs/guide/conductor.md#watchers")
}

func watcherClientsPathForDisplay() string {
	watcherDir, err := session.WatcherDir()
	if err != nil {
		return "${XDG_DATA_HOME:-$HOME/.local/share}/agent-deck/watcher/clients.json"
	}
	return FormatPath(filepath.Join(watcherDir, "clients.json"))
}
