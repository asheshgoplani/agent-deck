package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/asheshgoplani/agent-deck/internal/assistant"
	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/web"
)

// buildWebServer parses web-specific flags and returns a ready-to-start server.
// The caller is responsible for calling server.Start() and server.Shutdown().
//
// mutator is wired via Server.SetMutator. Pass nil only in tests that don't
// exercise mutation handlers — production callers MUST pass a real mutator
// or every POST/PATCH/DELETE will 503 with NOT_IMPLEMENTED. See
// TestBuildWebServer_WiresMutator for the regression guard on this contract.
func buildWebServer(profile string, args []string, menuData web.MenuDataLoader, mutator web.SessionMutator) (*web.Server, error) {
	options, err := parseWebCommandOptions(args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			exitCLI(0)
		}
		return nil, err
	}
	server, _, err := buildWebServerFromOptions(profile, options, menuData, mutator)
	return server, err
}

type webCommandOptions struct {
	listenAddr       string
	allowedHosts     stringValues
	readOnly         bool
	token            string
	tokenFile        string
	insecureBind     bool
	noAuth           bool
	pushEnabled      bool
	pushVAPIDSubject string
	pushTestEvery    time.Duration
	noTUI            bool
	streamRemotes    string
	phoneView        bool
	phoneViewSet     bool
}

type stringValues []string

func (v *stringValues) String() string { return strings.Join(*v, ", ") }
func (v *stringValues) Set(s string) error {
	*v = append(*v, s)
	return nil
}

func parseWebCommandOptions(args []string) (webCommandOptions, error) {
	var options webCommandOptions
	fs := flag.NewFlagSet("web", flag.ContinueOnError)
	fs.StringVar(&options.listenAddr, "listen", "127.0.0.1:8420", "Listen address for web server")
	fs.Var(&options.allowedHosts, "allowed-host", "Additional exact HTTP Host (repeatable; optional :port)")
	fs.BoolVar(&options.readOnly, "read-only", false, "Run in read-only mode (input disabled)")
	fs.StringVar(&options.token, "token", "", "Bearer token for API/WS access")
	fs.StringVar(&options.tokenFile, "token-file", "", "Read bearer token for API/WS access from a 0600 file (keeps the secret out of the process argv)")
	fs.BoolVar(&options.insecureBind, "insecure-bind", false, "Allow binding a non-loopback address with no --token or --token-file (UNSAFE: exposes an unauthenticated RCE surface to the network)")
	fs.BoolVar(&options.noAuth, "no-auth", false, "Run a loopback server with no owner token (UNSAFE: any local user or process can drive your sessions); refused with --token, --token-file or a non-loopback --listen")
	fs.BoolVar(&options.pushEnabled, "push", false, "Enable web push notifications (auto-generates VAPID keys per profile)")
	fs.StringVar(&options.pushVAPIDSubject, "push-vapid-subject", "mailto:agentdeck@localhost", "VAPID subject used for web push notifications")
	fs.DurationVar(&options.pushTestEvery, "push-test-every", 0, "Send periodic push test notifications at this interval (e.g. 10s, 1m); 0 disables")
	fs.BoolVar(&options.noTUI, "no-tui", false, "Run in headless mode (HTTP server only, no bubbletea TUI)")
	fs.BoolVar(&options.phoneView, "phone-view", false, "Use the phone layout on phone-sized screens for this run (overrides [web] phone_view)")
	fs.StringVar(&options.streamRemotes, "stream-remotes", "", "Comma-separated remotes whose session.status frames GET /events/state also carries, with data.host (followed over ssh)")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck web [options]")
		fmt.Println()
		fmt.Println("Start the TUI with web UI server running alongside.")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
		fmt.Println("Examples:")
		fmt.Println("  agent-deck web")
		fmt.Println("  agent-deck -p work web --listen 127.0.0.1:9000")
		fmt.Println("  agent-deck web --read-only")
		fmt.Println("  agent-deck web --push")
		fmt.Println("  agent-deck web --push --push-test-every 10s")
		fmt.Println("  agent-deck web --phone-view             # phone layout on phone-sized screens")
		fmt.Println("  agent-deck web --no-tui                 # headless, perf win")
		fmt.Println("  agent-deck web --no-tui --listen 127.0.0.1:9000")
		fmt.Println("  agent-deck web --no-auth                # loopback, no owner token (UNSAFE: the old default)")
		fmt.Println("  (umask 077; openssl rand -hex 32 > ~/.config/agent-deck/web-token)")
		fmt.Println("  agent-deck web --listen 0.0.0.0:8420 --token-file ~/.config/agent-deck/web-token  # expose to LAN (token REQUIRED)")
		fmt.Println()
		fmt.Println("Security: the server binds loopback (127.0.0.1) by default and requires an")
		fmt.Println("owner token. Without --token or --token-file it generates one, keeps it in")
		fmt.Println("web-default-token in the agent-deck data dir (0600, reused on restart) and")
		fmt.Println("prints the http://127.0.0.1:8420/?token=... link to open. --no-auth runs a")
		fmt.Println("loopback server with no token, as before (UNSAFE: any local user or process")
		fmt.Println("can drive your sessions; warned on every start). Binding a")
		fmt.Println("non-loopback address without --token or --token-file is refused — it would")
		fmt.Println("expose an unauthenticated remote-code-execution surface. Override with")
		fmt.Println("--insecure-bind (unsafe) only when you understand the risk.")
		fmt.Println("A token on a non-loopback bind must have at least 32 characters, at least")
		fmt.Println("8 of them different (openssl rand -hex 32 qualifies).")
		fmt.Println("--token-file must be a regular file that is not group- or world-accessible")
		fmt.Println("(chmod 600); it keeps the secret out of argv, where any local user can read")
		fmt.Println("it from /proc. MCP administration over HTTP is only wired when a token is")
		fmt.Println("configured — an unauthenticated server keeps those routes unavailable.")
	}

	routeFlagHelp(fs, args)
	if err := fs.Parse(normalizeArgs(fs, args)); err != nil {
		return webCommandOptions{}, err
	}
	if fs.NArg() > 0 {
		return webCommandOptions{}, fmt.Errorf("unexpected arguments: %v", fs.Args())
	}
	fs.Visit(func(f *flag.Flag) { options.phoneViewSet = options.phoneViewSet || f.Name == "phone-view" })
	if options.pushTestEvery < 0 {
		return webCommandOptions{}, fmt.Errorf("--push-test-every must be >= 0")
	}
	if options.pushTestEvery > 0 && !options.pushEnabled {
		return webCommandOptions{}, fmt.Errorf("--push-test-every requires --push")
	}
	if err := checkNoAuthOptions(options); err != nil {
		return webCommandOptions{}, err
	}
	return options, nil
}

func buildWebServerFromOptions(profile string, options webCommandOptions, menuData web.MenuDataLoader, mutator web.SessionMutator) (*web.Server, webStartup, error) {
	startup := webStartup{noAuth: options.noAuth}
	if err := checkNoAuthOptions(options); err != nil {
		return nil, startup, err
	}
	resolvedToken, err := resolveWebToken(options.token, options.tokenFile)
	if err != nil {
		return nil, startup, err
	}
	// OLD-W-1: a loopback bind with no token gets the generated owner token
	// unless --no-auth says otherwise. --insecure-bind does not turn it off:
	// it only allows a non-loopback bind without a token (unchanged).
	if resolvedToken == "" && !options.noAuth {
		if loopback, lerr := web.IsLoopbackBind(options.listenAddr); lerr == nil && loopback {
			token, path, err := loadOrCreateDefaultWebToken()
			if err != nil {
				return nil, startup, fmt.Errorf("%w\n  Or start with --token-file <0600 file>, or --no-auth to run without a token (unsafe)", err)
			}
			resolvedToken = token
			startup.generatedToken, startup.tokenPath = token, path
		}
	}

	// Report #1: refuse an unauthenticated non-loopback bind before the TUI
	// boots. Fails fast with an actionable error rather than silently exposing
	// an unauthenticated RCE surface (terminal bridge + session-create API).
	if err := web.CheckBindSecurity(options.listenAddr, resolvedToken, options.insecureBind); err != nil {
		return nil, startup, err
	}

	// #1790/#1822 F1: route through the guarded resolver, not a bare
	// GetEffectiveProfile. The only current caller (main.go) already passes
	// an already-guarded value here, but re-deriving with GetEffectiveProfile
	// is a latent bypass for any other/future caller (this function is
	// unexported but its contract should not depend on caller discipline
	// alone) — EnsurePushVAPIDKeys below and NewSessionDataService inside
	// web.NewServer both go on to create on-disk profile state from this.
	effectiveProfile, err := session.ResolveProfileForStorage(profile)
	if err != nil {
		return nil, startup, fmt.Errorf("failed to resolve profile: %w", err)
	}

	resolvedPushSubject := options.pushVAPIDSubject
	resolvedPushPublic := ""
	resolvedPushPrivate := ""
	if options.pushEnabled {
		var generated bool
		var err error
		resolvedPushPublic, resolvedPushPrivate, generated, err = web.EnsurePushVAPIDKeys(effectiveProfile, resolvedPushSubject)
		if err != nil {
			return nil, startup, fmt.Errorf("failed to prepare web push keys: %w", err)
		}
		if generated {
			fmt.Println("Push keys: generated new VAPID keypair for profile")
		} else {
			fmt.Println("Push keys: using existing VAPID keypair for profile")
		}
	}

	confirmLinkOpen := session.GetWebConfirmLinkOpen()
	fileLinkRoots, refusedRoots := session.GetWebFileLinkRootsChecked()
	for _, r := range refusedRoots {
		fmt.Fprintf(os.Stderr, "Warning: [web] file_link_roots entry %q ignored: %s\n", r.Entry, r.Reason)
	}
	server := web.NewServer(web.Config{
		ListenAddr:          options.listenAddr,
		AllowedHosts:        append(session.GetWebAllowedHosts(), options.allowedHosts...),
		Profile:             effectiveProfile,
		ReadOnly:            options.readOnly,
		WebMutations:        resolveMutationsEnabled(options.readOnly),
		Token:               resolvedToken,
		InsecureBind:        options.insecureBind,
		TrustedDomains:      session.GetWebTrustedDomains(),
		ConfirmLinkOpen:     &confirmLinkOpen,
		OSC52Clipboard:      webOSC52ClipboardMode(os.Stderr),
		PhoneView:           resolvePhoneView(options),
		FileLinkRoots:       fileLinkRoots,
		MenuData:            menuData,
		PushVAPIDPublicKey:  resolvedPushPublic,
		PushVAPIDPrivateKey: resolvedPushPrivate,
		PushVAPIDSubject:    resolvedPushSubject,
		PushTestInterval:    options.pushTestEvery,
		SignedInDevicesFile: web.SignedInDevicesPath(effectiveProfile),
	})
	if names, err := streamRemoteNames(options.streamRemotes); err != nil {
		return nil, startup, err
	} else if len(names) > 0 {
		server.SetRemoteStatusStream(names, webRemoteStatusRunner)
	}

	if mutator != nil {
		server.SetMutator(mutator)
	}
	// GET /api/stats: the same read-only record as `agent-deck stats
	// --json`, built per request (state.db and trace.db opened read-only,
	// no probes), with the statuses /api/menu shows (live).
	server.SetStatsSource(func(ctx context.Context, filter stats.Filter, live map[string]stats.LiveStatus) (*stats.Report, error) {
		return buildStatsReport(ctx, effectiveProfile, filter, time.Now(), nil, live)
	})
	// The MCP routes (/api/mcps and /api/sessions/{id}/mcps...) read and
	// rewrite .mcp.json and the Claude configs, i.e. they change which
	// programs an agent session will launch. Server.authorize() short-circuits
	// to "allowed" whenever no token is configured, so the ONLY thing keeping
	// those routes off an unauthenticated listener is refusing to wire the
	// production manager here. Keep this gate token-conditioned: with no
	// token — loopback default or --insecure-bind alike — the routes stay
	// registered but answer 503, which is the pre-existing behaviour and adds
	// no unauthenticated surface. See TestBuildWebServer_MCPRoutesAuth for the
	// endpoint-by-endpoint regression matrix.
	if resolvedToken != "" {
		server.SetMCPManager(web.NewDefaultMCPManager())
	}
	// Assistant routes (/mcp, /api/assistant/v1/) always demand an
	// assistant token of their own, so they are wired with or without an
	// owner token. The owner form (/connect) uses the owner auth.
	if store, err := connectStore(); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: assistant connections disabled: %v\n", err)
	} else if self, err := os.Executable(); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: assistant connections disabled: locating agent-deck binary: %v\n", err)
	} else {
		server.SetAssistantService(assistant.NewService(store, assistant.BinaryExecutor{Path: self}, Version), connectBinaryPath())
		if resolvedToken != "" {
			warnNoOwnerAuthTokens(os.Stderr, store)
		}
	}
	if resolvedToken != "" && !web.ExposedTokenStrong(resolvedToken) {
		fmt.Fprintln(os.Stderr, weakOwnerTokenWarning)
	}
	if resolvedToken == "" && !options.noAuth {
		fmt.Fprintln(os.Stderr, "Warning: web server runs without an owner token: any local process or user on this machine can drive your sessions. Use --token-file to require one.")
	}

	return server, startup, nil
}

// warnNoOwnerAuthTokens names assistant tokens this owner-token server
// refuses (minted over the web API while it had no owner token) and legacy
// ones from an older release that did not record where they were minted,
// which are still accepted for now. The warning says how to re-issue or
// revoke them.
func warnNoOwnerAuthTokens(w io.Writer, store *assistant.Store) {
	recs, err := store.List()
	if err != nil {
		return
	}
	for _, rec := range recs {
		switch {
		case rec.NoOwnerAuth:
			fmt.Fprintf(w, "Warning: assistant token %q was created while the web server had no owner token; it is refused here. Re-issue it with `%s` or revoke it with `agent-deck connect revoke %s`.\n", rec.Name, assistant.ReissueCommand(rec), rec.Name)
		case rec.NeedsReissue():
			fmt.Fprintf(w, "Warning: assistant token %q was created by an older agent-deck that did not record whether an owner token authorized it; it is still accepted, but a later release will refuse it. If you created it, re-issue this token with `%s`; otherwise revoke it with `agent-deck connect revoke %s`.\n", rec.Name, assistant.ReissueCommand(rec), rec.Name)
		}
	}
}

// weakOwnerTokenWarning is printed at startup (and shown in the TUI footer)
// when the owner token would be refused on a non-loopback bind. It is
// accepted on loopback, but a proxy (Tailscale Serve or Funnel) exposes it.
const weakOwnerTokenWarning = "Warning: the owner token is short or repetitive. That is fine on this machine only: if you reach this server through Tailscale Serve, Funnel or another proxy, use a long random token: (umask 077; openssl rand -hex 32 > ~/.config/agent-deck/web-token) and --token-file ~/.config/agent-deck/web-token."

// legacyTokenNotice is the TUI footer notice for assistant tokens from an
// older release that the web server still accepts ("" when there are none).
func legacyTokenNotice(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("Re-issue this token: assistant token %q is from an older agent-deck and a later release will refuse it (see agent-deck connect list)", names[0])
	default:
		return fmt.Sprintf("Re-issue these tokens: %d assistant tokens are from an older agent-deck and a later release will refuse them (see agent-deck connect list)", len(names))
	}
}

// refusedTokenNotice is the TUI footer notice for assistant tokens this
// owner-token web server refuses: minted while it had no owner token.
func refusedTokenNotice(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("Refused: assistant token %q was created while the web server had no owner token; re-issue it (see agent-deck connect list)", names[0])
	default:
		return fmt.Sprintf("Refused: %d assistant tokens were created while the web server had no owner token; re-issue them (see agent-deck connect list)", len(names))
	}
}

// maxWebTokenFileSize bounds a --token-file read. A bearer token is a short
// single-line secret; refusing to slurp an arbitrarily large file keeps a
// mistyped path (a log, a core dump, /dev/zero) from being read into memory
// and silently installed as the credential.
const maxWebTokenFileSize = 4096

// resolveWebToken folds --token and --token-file into the single bearer token
// the server authorizes against. Every failure path returns an error rather
// than an empty token: an empty token disables authorization entirely
// (Server.authorize allows everything when Config.Token is ""), so anything
// less than a clean read has to fail closed and stop the server from booting.
// Errors name the offending path but never echo file contents.
// validateInlineWebToken applies to --token the checks --token-file already
// performs. The two inputs feed the same field and deserve the same floor: a
// token carrying whitespace or control bytes can never match a Bearer header,
// so it boots a server nobody can authenticate to while still satisfying the
// non-loopback bind check — a lockout that looks like working auth.
//
// An empty token is the documented "authorization disabled" setting and passes
// through untouched. A token that TRIMS to empty is deliberately an error
// rather than a fall-through to that setting: `--token "   "` is an operator
// setting a token, and silently converting it into no-auth would be the one
// outcome this function exists to prevent.
func validateInlineWebToken(token string) (string, error) {
	if token == "" {
		return "", nil
	}
	resolved := strings.TrimSpace(token)
	if resolved == "" {
		return "", fmt.Errorf("--token is only whitespace; pass a real token, or omit the flag to run without authorization")
	}
	if strings.ContainsFunc(resolved, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return "", fmt.Errorf("--token must be a single value with no whitespace or control characters")
	}
	return resolved, nil
}

func resolveWebToken(token, tokenFile string) (string, error) {
	if token != "" && tokenFile != "" {
		return "", fmt.Errorf("--token and --token-file are mutually exclusive")
	}
	if tokenFile == "" {
		return validateInlineWebToken(token)
	}

	f, err := os.Open(tokenFile)
	if err != nil {
		return "", fmt.Errorf("read --token-file: %w", err)
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("read --token-file: %w", err)
	}
	// Reject directories, devices and FIFOs: a non-regular source has no
	// stable contents to authorize against, and reading one can block the
	// whole boot.
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("--token-file %s is not a regular file", tokenFile)
	}
	// The point of --token-file is to keep the secret off argv, where any
	// local user can read it from /proc. A group- or world-accessible file
	// gives that away again, so refuse it with an actionable fix.
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return "", fmt.Errorf("--token-file %s is group- or world-accessible (mode %#o); restrict it with: chmod 600 %s", tokenFile, perm, tokenFile)
	}
	if info.Size() > maxWebTokenFileSize {
		return "", fmt.Errorf("--token-file %s is larger than %d bytes; expected a single-line bearer token", tokenFile, maxWebTokenFileSize)
	}

	data, err := io.ReadAll(io.LimitReader(f, maxWebTokenFileSize+1))
	if err != nil {
		return "", fmt.Errorf("read --token-file: %w", err)
	}
	if len(data) > maxWebTokenFileSize {
		return "", fmt.Errorf("--token-file %s is larger than %d bytes; expected a single-line bearer token", tokenFile, maxWebTokenFileSize)
	}

	resolved := strings.TrimSpace(string(data))
	if resolved == "" {
		return "", fmt.Errorf("--token-file %s is empty", tokenFile)
	}
	// A token carrying interior whitespace or control bytes can never match a
	// Bearer header (headers cannot carry them), so it would boot a server
	// nobody can authenticate to while still satisfying the non-loopback bind
	// check — a lockout that looks like working auth. Reject it up front.
	if strings.ContainsFunc(resolved, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return "", fmt.Errorf("--token-file %s must contain a single line with no whitespace or control characters", tokenFile)
	}
	return resolved, nil
}

// resolveMutationsEnabled applies precedence: --read-only forces mutations off;
// otherwise the value comes from config.toml `[web].mutations_enabled`, which
// defaults to true when unset.
func resolveMutationsEnabled(readOnly bool) bool {
	if readOnly {
		return false
	}
	return session.GetWebMutationsEnabled()
}

// extractNoTuiFlag pulls --no-tui out of args before buildWebServer's flag
// set sees it. The TUI-vs-headless decision is made at the bootstrap layer
// in main.go (it controls whether bubbletea ever boots), so it lives outside
// the per-server flag set.
//
// Supports: --no-tui, --no-tui=true, --no-tui=false. Returns the parsed
// boolean and args with all --no-tui tokens removed (always a non-nil slice).
func extractNoTuiFlag(args []string) (bool, []string) {
	noTui := false
	remaining := make([]string, 0, len(args))
	for _, a := range args {
		switch {
		case a == "--no-tui":
			noTui = true
		case strings.HasPrefix(a, "--no-tui="):
			v := strings.TrimPrefix(a, "--no-tui=")
			noTui = v == "true" || v == "1"
		default:
			remaining = append(remaining, a)
		}
	}
	return noTui, remaining
}

// webOSC52ClipboardMode is the effective `[web] osc52_clipboard` (WUI-1). An
// unknown value is reported on stderr and served as "gesture".
func webOSC52ClipboardMode(stderr io.Writer) string {
	mode, warning := session.GetWebOSC52ClipboardChecked()
	if warning != "" {
		fmt.Fprintf(stderr, "Warning: %s\n", warning)
	}
	return mode
}

// resolvePhoneView is --phone-view when given, else [web] phone_view.
func resolvePhoneView(options webCommandOptions) bool {
	if options.phoneViewSet {
		return options.phoneView
	}
	return session.GetWebPhoneView()
}

// streamRemoteNames is --stream-remotes, else [web] stream_remotes, each
// checked against the configured remotes.
func streamRemoteNames(raw string) ([]string, error) {
	cfg, err := session.LoadUserConfig()
	if err != nil {
		return nil, fmt.Errorf("loading config for stream remotes: %w", err)
	}
	return resolveStreamRemotes(raw, cfg)
}

// resolveStreamRemotes: the flag wins over the config key; an unknown
// remote name is an error naming where it came from.
func resolveStreamRemotes(flagValue string, cfg *session.UserConfig) ([]string, error) {
	source := "--stream-remotes"
	var raw []string
	if strings.TrimSpace(flagValue) != "" {
		raw = strings.Split(flagValue, ",")
	} else if cfg != nil {
		raw, source = cfg.Web.StreamRemotes, "[web] stream_remotes"
	}
	var names []string
	for _, n := range raw {
		if n = strings.TrimSpace(n); n == "" {
			continue
		}
		if cfg == nil {
			return nil, fmt.Errorf("%s: remote %q not found", source, n)
		}
		if _, ok := cfg.Remotes[n]; !ok {
			return nil, fmt.Errorf("%s: remote %q not found", source, n)
		}
		names = append(names, n)
	}
	return names, nil
}

// webRemoteStatusRunner is the ssh runner for one --stream-remotes name.
func webRemoteStatusRunner(name string) web.RemoteStatusRunner {
	cfg, err := session.LoadUserConfig()
	if err != nil {
		return nil
	}
	rc, ok := cfg.Remotes[name]
	if !ok {
		return nil
	}
	return streamRemoteRunner(name, rc)
}

// streamRemoteRunner is the runner of one --stream-remotes follow: the
// relay's fast keepalive, so a dead link is said (session.link down) in
// seconds rather than after ~60 s.
func streamRemoteRunner(name string, rc session.RemoteConfig) *session.SSHRunner {
	return session.NewSSHRunner(name, rc).WithFastKeepalive()
}
