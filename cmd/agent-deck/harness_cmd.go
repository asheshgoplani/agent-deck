package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/childenv"
	"github.com/asheshgoplani/agent-deck/internal/harness"
	"github.com/asheshgoplani/agent-deck/internal/quota"
	"github.com/asheshgoplani/agent-deck/internal/sandboxguard"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// harnessAccountJSON is one named account of a harness.
type harnessAccountJSON struct {
	Name      string `json:"name"`
	ConfigDir string `json:"config_dir"`
	LoggedIn  *bool  `json:"logged_in"`
}

// harnessJSON is one `harness list --json` entry (macapp-core-needs §5).
type harnessJSON struct {
	harness.Entry
	Installed      bool                 `json:"installed"`
	Path           string               `json:"path,omitempty"`
	Version        string               `json:"version,omitempty"`
	LoggedIn       *bool                `json:"logged_in"`
	Accounts       []harnessAccountJSON `json:"accounts"`
	HooksInstalled *bool                `json:"hooks_installed"`
	LastUsed       string               `json:"last_used,omitempty"`
	Sessions       int                  `json:"sessions"`
	LimitReached   bool                 `json:"limit_reached"`
	State          string               `json:"state"` // ready, not_logged_in, not_installed, limit_reached
}

func boolPtr(b bool) *bool { return &b }

var versionRe = regexp.MustCompile(`\d+\.\d+(?:\.\d+)?(?:[-+][0-9A-Za-z.-]+)?`)

// harnessVersion runs `<binary> --version` with a short timeout.
func harnessVersion(path string, args []string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = append(childenv.ForLaunch(""), "NO_COLOR=1", "CI=1")
	out, _ := cmd.CombinedOutput()
	if m := versionRe.Find(out); m != nil {
		return string(m)
	}
	return strings.TrimSpace(firstLineOf(string(out)))
}

func firstLineOf(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func nonEmptyFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir() && info.Size() > 0
}

// claudeLoggedIn reads the account marker Claude Code keeps next to its
// config: .claude.json in the config dir (or ~/.claude.json for the default
// dir) carries oauthAccount after /login. The token itself may live in the
// keychain, which this never reads.
func claudeLoggedIn(configDir string) *bool {
	home, _ := os.UserHomeDir()
	candidates := []string{filepath.Join(configDir, ".claude.json")}
	if def := filepath.Join(home, ".claude"); filepath.Clean(configDir) == def || configDir == "" {
		candidates = append(candidates, sandboxguard.Must("Claude root config (~/.claude.json)", filepath.Join(home, ".claude.json")))
	}
	for _, c := range candidates {
		b, err := os.ReadFile(c)
		if err != nil {
			continue
		}
		var v struct {
			OAuth map[string]any `json:"oauthAccount"`
		}
		if json.Unmarshal(b, &v) == nil {
			return boolPtr(len(v.OAuth) > 0 || nonEmptyFile(filepath.Join(configDir, ".credentials.json")))
		}
	}
	if nonEmptyFile(filepath.Join(configDir, ".credentials.json")) {
		return boolPtr(true)
	}
	if os.Getenv("ANTHROPIC_API_KEY") != "" {
		return boolPtr(true)
	}
	return boolPtr(false)
}

func codexLoggedIn(codexHome string) *bool {
	return boolPtr(nonEmptyFile(filepath.Join(codexHome, "auth.json")) || os.Getenv("OPENAI_API_KEY") != "")
}

// loginFacts answers logged_in and the per-account list for one harness.
func loginFacts(name string, cfg *session.UserConfig) (*bool, []harnessAccountJSON) {
	home, _ := os.UserHomeDir()
	accounts := []harnessAccountJSON{}
	switch name {
	case "claude":
		return accountLogins(cfg, name, session.GetClaudeConfigDir(), claudeLoggedIn)
	case "codex":
		defHome := os.Getenv("CODEX_HOME")
		if defHome == "" {
			if cfg != nil && cfg.Codex.ConfigDir != "" {
				defHome = session.ExpandPath(cfg.Codex.ConfigDir)
			} else {
				defHome = sandboxguard.MustHome("Codex home (~/.codex)", filepath.Join(home, ".codex"))
			}
		}
		return accountLogins(cfg, name, defHome, codexLoggedIn)
	case "gemini":
		dir := session.GetGeminiConfigDir()
		return boolPtr(nonEmptyFile(filepath.Join(dir, "oauth_creds.json")) || os.Getenv("GEMINI_API_KEY") != "" || os.Getenv("GOOGLE_API_KEY") != ""), accounts
	case "opencode":
		data := os.Getenv("XDG_DATA_HOME")
		if data == "" {
			data = sandboxguard.Must("XDG data dir (~/.local/share)", filepath.Join(home, ".local", "share"))
		}
		return boolPtr(nonEmptyFile(filepath.Join(data, "opencode", "auth.json"))), accounts
	case "pi":
		return boolPtr(nonEmptyFile(sandboxguard.Must("Pi auth file (~/.pi)", filepath.Join(home, ".pi", "agent", "auth.json")))), accounts
	case "hermes":
		dir := session.GetHermesConfigDir()
		return boolPtr(nonEmptyFile(filepath.Join(dir, ".env")) || nonEmptyFile(filepath.Join(dir, "auth.json"))), accounts
	}
	return nil, accounts
}

// accountLogins checks the default config dir and every configured account
// slot; the harness counts as logged in when any of them is.
func accountLogins(cfg *session.UserConfig, name, defDir string, loggedIn func(string) *bool) (*bool, []harnessAccountJSON) {
	logged := loggedIn(defDir)
	accounts := []harnessAccountJSON{}
	for _, a := range configuredAccountSlotsForHarness(cfg, name) {
		li := loggedIn(a.ConfigDir)
		accounts = append(accounts, harnessAccountJSON{Name: a.Name, ConfigDir: a.ConfigDir, LoggedIn: li})
		if *li {
			logged = li
		}
	}
	return logged, accounts
}

// hooksFacts reports whether agent-deck's status hooks are installed for the
// harness's default config (nil when the harness has no hook integration).
func hooksFacts(name string) *bool {
	home, _ := os.UserHomeDir()
	switch name {
	case "claude":
		return boolPtr(session.CheckClaudeHooksInstalled(session.GetClaudeConfigDir()))
	case "codex":
		codexHome := os.Getenv("CODEX_HOME")
		if codexHome == "" {
			codexHome = sandboxguard.Must("Codex home (~/.codex)", filepath.Join(home, ".codex"))
		}
		return boolPtr(codexHooksStateForConfig(filepath.Join(codexHome, "config.toml")) == codexHooksInstalled)
	case "gemini":
		return boolPtr(session.CheckGeminiHooksInstalled(session.GetGeminiConfigDir()))
	case "hermes":
		return boolPtr(session.CheckHermesHooksInstalled(session.GetHermesConfigDir()))
	case "kimi":
		return boolPtr(session.CheckKimiHooksInstalled(session.GetKimiConfigDir()))
	case "pi":
		return boolPtr(session.CheckPiHooksInstalled(session.PiExtensionsDir()))
	}
	return nil
}

// harnessUsage is the last time a session of each harness was used and how
// many sessions exist, from the profile's store.
func harnessUsage(profile string) (map[string]time.Time, map[string]int) {
	last, count := map[string]time.Time{}, map[string]int{}
	instances, releaseStore, err := openSessionInstances(profile)
	defer releaseStore()
	if err != nil {
		return last, count
	}
	for _, inst := range instances {
		name := session.RowsHarness(inst.Tool)
		count[name]++
		t := inst.LastAccessedAt
		if t.IsZero() {
			t = inst.CreatedAt
		}
		if t.After(last[name]) {
			last[name] = t
		}
	}
	return last, count
}

func collectHarnesses(profile string, only string) []harnessJSON {
	cfg, _ := session.LoadUserConfig()
	var overrides map[string]harness.Override
	if cfg != nil {
		overrides = cfg.Harnesses
	}
	last, count := harnessUsage(profile)
	limited := limitReachedByHarness()
	var out []harnessJSON
	for _, e := range harness.All(overrides) {
		if only != "" && e.Name != only {
			continue
		}
		h := harnessJSON{Entry: e, Accounts: []harnessAccountJSON{}}
		if p, err := exec.LookPath(e.Binary); err == nil {
			h.Installed, h.Path = true, p
			h.Version = harnessVersion(p, e.VersionArgs)
		}
		h.LoggedIn, h.Accounts = loginFacts(e.Name, cfg)
		h.HooksInstalled = hooksFacts(e.Name)
		if t, ok := last[e.Name]; ok && !t.IsZero() {
			h.LastUsed = t.UTC().Format(time.RFC3339)
		}
		h.Sessions = count[e.Name]
		h.LimitReached = limited[e.Name]
		switch {
		case !h.Installed:
			h.State = "not_installed"
		case h.LoggedIn != nil && !*h.LoggedIn:
			h.State = "not_logged_in"
		case h.LimitReached:
			h.State = "limit_reached"
		default:
			h.State = "ready"
		}
		out = append(out, h)
	}
	return out
}

func handleHarness(profile string, args []string) {
	usage := func() {
		fmt.Println("Usage: agent-deck harness list [--json]")
		fmt.Println("       agent-deck harness status <name> [--json]")
		fmt.Println()
		fmt.Printf("Registered harnesses (%s) with:\n", strings.Join(harness.Names(), ", "))
		fmt.Println("installed, path, version, logged_in, accounts, hooks_installed, last_used, sessions,")
		fmt.Println("state (ready | not_logged_in | not_installed | limit_reached) and the official")
		fmt.Println("install_command, login_command and docs_url from the core table (internal/harness),")
		fmt.Println("overridable under [harnesses.<name>] in config.toml. Read-only.")
	}
	// Bare `harness --json` is the list form.
	if len(args) > 0 && (args[0] == "--json" || args[0] == "-json") {
		args = append([]string{"list"}, args...)
	}
	if len(args) == 0 || helpRequested(args[:1]) {
		usage()
		if len(args) == 0 {
			exitCLI(2)
		}
		return
	}
	fs := flag.NewFlagSet("harness "+args[0], flag.ContinueOnError)
	fs.SetOutput(os.Stdout)
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	fs.Usage = usage
	if err := fs.Parse(normalizeArgs(fs, args[1:])); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		exitCLI(2)
	}
	switch args[0] {
	case "list":
		list := collectHarnesses(profile, "")
		if *jsonOutput {
			printJSONValue(list)
			return
		}
		for _, h := range list {
			fmt.Printf("%-9s %-14s %-10s %s\n", h.Name, h.State, h.Version, firstNonEmpty(h.Path, h.InstallCommand))
		}
	case "status":
		if fs.NArg() != 1 {
			usage()
			exitCLI(2)
		}
		list := collectHarnesses(profile, fs.Arg(0))
		if len(list) == 0 {
			NewCLIOutput(*jsonOutput, false).Error(fmt.Sprintf("unknown harness %q (known: %s)", fs.Arg(0), strings.Join(harness.Names(), ", ")), ErrCodeNotFound)
			exitCLI(2)
		}
		h := list[0]
		if *jsonOutput {
			printJSONValue(h)
			return
		}
		fmt.Printf("%s: %s\n", h.DisplayName, h.State)
		fmt.Printf("  path:    %s\n  version: %s\n", h.Path, h.Version)
		if !h.Installed {
			fmt.Printf("  install: %s\n", h.InstallCommand)
		}
		if h.LoggedIn != nil && !*h.LoggedIn {
			fmt.Printf("  login:   %s\n", h.LoginCommand)
		}
	default:
		usage()
		exitCLI(2)
	}
}

func printJSONValue(v any) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: encode JSON: %v\n", err)
		exitCLI(1)
	}
	fmt.Println(string(b))
}

// ---- limits ------------------------------------------------------------

type limitWindowJSON struct {
	Window   string  `json:"window"`
	UsedPct  float64 `json:"used_pct"`
	ResetsAt string  `json:"resets_at,omitempty"`
	// Expired marks a window whose resets_at has passed: its used_pct is the
	// last value seen for a window that is over, so it never drives a limit.
	Expired bool `json:"expired,omitempty"`
}

// limitWindowText renders one window for the text output of `limits`.
func limitWindowText(w limitWindowJSON) string {
	if w.Expired {
		return fmt.Sprintf("%s expired (was %.0f%%)", w.Window, w.UsedPct)
	}
	return fmt.Sprintf("%s %.0f%%", w.Window, w.UsedPct)
}

type limitAccountJSON struct {
	Harness   string            `json:"harness"`
	Name      string            `json:"name"`
	Windows   []limitWindowJSON `json:"windows"`
	Source    string            `json:"source"`
	UpdatedAt string            `json:"updated_at,omitempty"`
	Stale     bool              `json:"stale"`
	Error     string            `json:"error,omitempty"`
	// Default marks the active default Claude login (~/.claude or the
	// resolved CLAUDE_CONFIG_DIR) that no [profiles.<name>.claude] slot owns.
	Default bool `json:"default,omitempty"`
	// Blocked marks a Claude account a live session reports account-blocked
	// (the organization disabled subscription access): not a limit that
	// resets, so its sessions must move (limit-guard bug 2).
	Blocked       bool   `json:"blocked,omitempty"`
	BlockedReason string `json:"blocked_reason,omitempty"`
	// Sessions lists the live sessions on this account that are
	// account-blocked, model-limited or usage-limited, each with its fix.
	Sessions []limitSessionJSON `json:"sessions,omitempty"`
	// ConfigDir is the slot's Claude config dir, used to match sessions to
	// the account they run on. Not part of the JSON report.
	ConfigDir string `json:"-"`
}

func epochRFC3339(sec *int64) string {
	if sec == nil || *sec <= 0 {
		return ""
	}
	return time.Unix(*sec, 0).UTC().Format(time.RFC3339)
}

// claudeLimits reads each Claude account's quota cache (fed by the
// statusLine ingester `agent-deck hooks install` wires): every configured
// slot, then the active default login when no slot owns its config directory
// (CORE-CHANGES 9), under the name hooks install wires its feed with, so the
// same quota cache is read. The default login is never made a slot.
func claudeLimits(cfg *session.UserConfig, now time.Time) []limitAccountJSON {
	var out []limitAccountJSON
	slots := []session.ClaudeAccountSlot{}
	named := map[string]bool{}
	for _, a := range configuredAccountSlotsForHarness(cfg, "claude") {
		slots = append(slots, session.ClaudeAccountSlot{Name: a.Name, ConfigDir: a.ConfigDir})
		named[a.Name] = true
	}
	for _, s := range session.ClaudeUsageFeedSlots(cfg) {
		if !named[s.Name] {
			slots = append(slots, s)
		}
	}
	for _, a := range slots {
		acc := limitAccountJSON{Harness: "claude", Name: a.Name, Windows: []limitWindowJSON{}, Source: "quota cache (statusLine ingester)", Default: !named[a.Name], ConfigDir: a.ConfigDir}
		store, err := quota.NewStore(a.Name)
		if err == nil {
			snaps, _ := store.Load()
			for _, s := range snaps {
				if s.ID != quota.ProviderClaude {
					continue
				}
				acc.Error = s.Error
				if s.UpdatedAt > 0 {
					acc.UpdatedAt = time.Unix(s.UpdatedAt, 0).UTC().Format(time.RFC3339)
					acc.Stale = session.AccountUsageStale(true, time.Unix(s.UpdatedAt, 0), now)
				}
				for _, w := range s.Windows {
					label := map[quota.WindowKind]string{quota.WindowFiveHour: "5h", quota.WindowSevenDay: "7d"}[w.Kind]
					if label == "" {
						label = w.Label
					}
					acc.Windows = append(acc.Windows, limitWindowJSON{Window: label, UsedPct: w.UsedPercentage, ResetsAt: epochRFC3339(w.ResetsAt), Expired: w.Expired(now)})
				}
			}
		}
		if len(acc.Windows) == 0 && acc.Error == "" {
			if !session.UsageFeedStatus(a.ConfigDir, a.Name).Wired {
				acc.Error = "no feed: run agent-deck hooks install"
			} else {
				acc.Error = "no data yet"
			}
		}
		out = append(out, acc)
	}
	return out
}

// codexRateLimits finds the newest `token_count` frame with rate_limits in
// a Codex home's most recently written rollouts. That frame is where Codex
// itself reads the weekly figure its footer shows.
func codexRateLimits(codexHome string) (windows []limitWindowJSON, updated time.Time, found bool) {
	files, _ := filepath.Glob(filepath.Join(codexHome, "sessions", "*", "*", "*", "rollout-*.jsonl"))
	type fi struct {
		p string
		t time.Time
	}
	var list []fi
	for _, f := range files {
		if info, err := os.Stat(f); err == nil && info.Mode().IsRegular() {
			list = append(list, fi{f, info.ModTime()})
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].t.After(list[j].t) })
	// Keep the per-file tail bound and reuse its storage across empty rollouts.
	var buf []byte
	for _, f := range list {
		if len(buf) == 0 {
			buf = make([]byte, 1<<20)
		}
		if w, t := lastRateLimits(f.p, buf); len(w) > 0 {
			if t.IsZero() {
				t = f.t
			} // Older rollouts may not carry a timestamp.
			return w, t, true
		}
	}
	return nil, time.Time{}, false
}

func lastRateLimits(path string, buf []byte) ([]limitWindowJSON, time.Time) {
	file, err := os.Open(path)
	if err != nil {
		return nil, time.Time{}
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, time.Time{}
	}
	start := max(int64(0), info.Size()-int64(len(buf)))
	tail := buf[:info.Size()-start]
	if _, err := file.ReadAt(tail, start); err != nil {
		return nil, time.Time{}
	}
	// A later token_count can report credits alone, without replacing the windows.
	for len(tail) > 0 {
		i := bytes.LastIndexByte(tail, '\n')
		line := tail[i+1:]
		if bytes.Contains(line, []byte(`"rate_limits"`)) {
			if w, t := codexWindowFrame(line); len(w) > 0 {
				return w, t
			}
		}
		if i < 0 {
			break
		}
		tail = tail[:i]
	}
	return nil, time.Time{}
}

func codexWindowFrame(line []byte) ([]limitWindowJSON, time.Time) {
	var rec struct {
		Timestamp string `json:"timestamp"`
		Payload   struct {
			Type       string                     `json:"type"`
			RateLimits map[string]json.RawMessage `json:"rate_limits"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &rec) != nil || rec.Payload.Type != "token_count" {
		return nil, time.Time{}
	}
	var out []limitWindowJSON
	for _, key := range []string{"primary", "secondary"} {
		var w struct {
			UsedPercent   *float64 `json:"used_percent"`
			WindowMinutes int      `json:"window_minutes"`
			ResetsAt      *int64   `json:"resets_at"`
		}
		if raw, ok := rec.Payload.RateLimits[key]; !ok || json.Unmarshal(raw, &w) != nil || w.UsedPercent == nil {
			continue
		}
		label := fmt.Sprintf("%dm", w.WindowMinutes)
		switch w.WindowMinutes {
		case 10080:
			label = "weekly"
		case 300:
			label = "5h"
		}
		out = append(out, limitWindowJSON{Window: label, UsedPct: *w.UsedPercent, ResetsAt: epochRFC3339(w.ResetsAt)})
	}
	stamp, _ := time.Parse(time.RFC3339, rec.Timestamp)
	return out, stamp
}

func codexLimits(cfg *session.UserConfig, now time.Time) []limitAccountJSON {
	home, _ := os.UserHomeDir()
	type slot struct{ name, dir string }
	slots := []slot{}
	seen := map[string]bool{}
	add := func(name, dir string) {
		if dir == "" || seen[filepath.Clean(dir)] {
			return
		}
		seen[filepath.Clean(dir)] = true
		slots = append(slots, slot{name, dir})
	}
	for _, a := range configuredAccountSlotsForHarness(cfg, "codex") {
		add(a.Name, a.ConfigDir)
	}
	if env := os.Getenv("CODEX_HOME"); env != "" {
		add("default", env)
	}
	add("default", sandboxguard.Must("Codex home (~/.codex)", filepath.Join(home, ".codex")))
	var out []limitAccountJSON
	for _, s := range slots {
		if info, err := os.Stat(s.dir); err != nil || !info.IsDir() {
			continue
		}
		acc := limitAccountJSON{Harness: "codex", Name: s.name, Windows: []limitWindowJSON{}, Source: "last token_count in " + filepath.Join(s.dir, "sessions")}
		if w, t, ok := codexRateLimits(s.dir); ok {
			for i := range w {
				if t, err := time.Parse(time.RFC3339, w[i].ResetsAt); err == nil && !t.After(now) {
					w[i].Expired = true
				}
			}
			acc.Windows = w
			acc.UpdatedAt = t.UTC().Format(time.RFC3339)
			acc.Stale = now.Sub(t) > session.AccountUsageStaleAfter
		} else {
			acc.Error = "no rate-limit frame in recent rollouts"
		}
		out = append(out, acc)
	}
	return out
}

// limitReachedByHarness marks a harness whose every account has a fresh,
// unexpired window at or above 100%.
func limitReachedByHarness() map[string]bool {
	cfg, _ := session.LoadUserConfig()
	now := time.Now()
	return limitReachedFrom([][]limitAccountJSON{claudeLimits(cfg, now), codexLimits(cfg, now)})
}

// limitReachedFrom is limitReachedByHarness over already collected accounts.
// A default Claude login with no known windows (no feed or no data yet) is
// left out, so it never masks the configured slots' verdict. An expired
// window (its resets_at has passed) no longer applies and never counts.
func limitReachedFrom(groups [][]limitAccountJSON) map[string]bool {
	out := map[string]bool{}
	for _, group := range groups {
		var accs []limitAccountJSON
		for _, a := range group {
			if a.Default && len(a.Windows) == 0 {
				continue
			}
			accs = append(accs, a)
		}
		if len(accs) == 0 {
			continue
		}
		all := true
		for _, a := range accs {
			hit := false
			for _, w := range a.Windows {
				if w.UsedPct >= 100 && !a.Stale && !w.Expired {
					hit = true
				}
			}
			all = all && hit
		}
		out[accs[0].Harness] = all
	}
	return out
}

func handleLimits(profile string, args []string) {
	fs := flag.NewFlagSet("limits", flag.ContinueOnError)
	fs.SetOutput(os.Stdout)
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	fs.Usage = func() {
		fmt.Println("Usage: agent-deck limits [--json]")
		fmt.Println()
		fmt.Println("Usage limits per account: Claude 5h and 7d windows per account slot and for the")
		fmt.Println("default login no slot owns (marked \"default\": true), from the quota cache the")
		fmt.Println("statusLine ingester fills (`agent-deck hooks install` wires it), and Codex")
		fmt.Println("weekly/5h windows per CODEX_HOME (from the newest token_count frame in its rollouts),")
		fmt.Println("each with used_pct and resets_at; \"expired\": true marks a window whose resets_at")
		fmt.Println("has passed, so its used_pct no longer applies. A Claude account a live session reports")
		fmt.Println("account-blocked (organization disabled access) carries \"blocked\": true and \"blocked_reason\";")
		fmt.Println("\"sessions\" lists the account's account-blocked, model-limit and usage-limit sessions,")
		fmt.Println("each with the command that moves it on (\"fix\"). Needs [macapp] plugins = true: run")
		fmt.Println("agent-deck config set macapp.plugins true --yes (docs/macapp-core.md).")
	}
	if err := fs.Parse(normalizeArgs(fs, args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		exitCLI(2)
	}
	out := NewCLIOutput(*jsonOutput, false)
	cfg, _ := session.LoadUserConfig()
	if cfg == nil || !cfg.Macapp.Plugins {
		exitMacappPluginsOff(out, "limits")
	}
	now := time.Now()
	claude := annotateClaudeLimits(claudeLimits(cfg, now), liveClaudeSessionRows(profile))
	accounts := append(claude, codexLimits(cfg, now)...)
	if accounts == nil {
		accounts = []limitAccountJSON{}
	}
	if *jsonOutput {
		printJSONValue(map[string]any{"accounts": accounts})
		return
	}
	for _, a := range accounts {
		var parts []string
		for _, w := range a.Windows {
			parts = append(parts, limitWindowText(w))
		}
		if a.Harness == "codex" && a.Stale {
			parts = append(parts, "(stale)")
		}
		if a.Error != "" {
			parts = append(parts, a.Error)
		}
		fmt.Printf("%-7s %-12s %s\n", a.Harness, a.Name, strings.Join(parts, "  "))
		for _, line := range limitsTextNotes(a) {
			fmt.Println(line)
		}
	}
}
