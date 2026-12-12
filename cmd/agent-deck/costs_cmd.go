package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/costs"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

const costsUsage = "Usage: agent-deck costs <sync|summary|projects|accounts|recompute|daily|sessions|models|groups|budgets>"

func handleCosts(profile string, args []string) {
	if len(args) > 0 && (args[0] == "help" || args[0] == "--help" || args[0] == "-h") {
		fmt.Println(costsUsage)
		return
	}
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, costsUsage)
		exitCLI(1)
	}

	switch args[0] {
	case "daily", "sessions", "models", "groups", "budgets":
		if err := runCostsDashboard(profile, args[0], args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			exitCLI(1)
		}
	case "sync":
		handleCostsSync(profile, args[1:])
	case "projects":
		handleCostsUsageBy(profile, costs.DimProject, args[1:])
	case "accounts":
		handleCostsUsageBy(profile, costs.DimAccount, args[1:])
	case "summary":
		handleCostsSummary(profile, args[1:])
	case "recompute":
		handleCostsRecompute(profile, args[1:])
	default:
		fmt.Fprintf(os.Stderr, "Unknown costs subcommand: %s\n", args[0])
		fmt.Fprintln(os.Stderr, costsUsage)
		exitCLI(1)
	}
}

// openCostStore creates a cost store from the profile's database.
func openCostStore(profile string) (*costs.Store, *session.Storage) {
	if !session.GetCostTrackingEnabled(profile) {
		fmt.Fprintln(os.Stderr, "cost tracking is off in this profile")
		exitCLI(1)
	}
	storage, err := session.NewStorageWithProfile(profile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: failed to open storage: %v\n", err)
		exitCLI(1)
	}
	db := storage.GetDB()
	if db == nil {
		fmt.Fprintln(os.Stderr, "Error: database not available")
		exitCLI(1)
	}
	return costs.NewStore(db.DB()), storage
}

// newPricerFromConfig creates a Pricer using the user's config overrides.
func newPricerFromConfig() *costs.Pricer {
	cfg, _ := session.LoadUserConfig()
	pricerCfg := costs.PricerConfig{}
	if cfg != nil && len(cfg.Costs.Pricing.Overrides) > 0 {
		pricerCfg.Overrides = make(map[string]costs.PriceOverride)
		for model, ov := range cfg.Costs.Pricing.Overrides {
			pricerCfg.Overrides[model] = costs.PriceOverride{
				InputPerMtok:      ov.InputPerMtok,
				OutputPerMtok:     ov.OutputPerMtok,
				CacheReadPerMtok:  ov.CacheReadPerMtok,
				CacheWritePerMtok: ov.CacheWritePerMtok,
			}
		}
	}
	return costs.NewPricer(pricerCfg)
}

const costsSyncUsage = "Usage: agent-deck costs sync [--days N]"

// handleCostsSync records the token use of every Claude transcript of every
// account on this machine (deck sessions and plain claude runs alike),
// reading transcripts only, plus the usage records of deck sessions running
// Kimi Code CLI. Re-runs add only new messages.
func handleCostsSync(profile string, args []string) {
	fs := flag.NewFlagSet("costs sync", flag.ContinueOnError)
	days := fs.Int("days", 30, "only transcripts changed in the last N days (0: all)")
	fs.Usage = func() {
		fmt.Println(costsSyncUsage)
		fmt.Println()
		fmt.Println("Reads the Claude transcripts of every config dir (~/.claude, ~/.claude-<slot>,")
		fmt.Println("configured account slots) and records input, output, cache read and cache write")
		fmt.Println("tokens per message, model, session, project and account. Read-only on transcripts.")
	}
	if len(args) == 1 && args[0] == "help" {
		fs.Usage()
		return
	}
	if err := parseCLIFlags(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		exitCLI(1)
	}
	if fs.NArg() > 0 || *days < 0 {
		fmt.Fprintln(os.Stderr, costsSyncUsage)
		exitCLI(1)
	}
	costStore, storage := openCostStore(profile)
	defer storage.Close()
	pricer := newPricerFromConfig()

	instances, err := storage.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: failed to load sessions: %v\n", err)
		exitCLI(1)
	}
	owners := map[string]string{}
	for _, inst := range instances {
		if inst.Tool == "claude" && inst.ClaudeSessionID != "" {
			owners[inst.ClaudeSessionID] = inst.ID
		}
	}
	roots := discoverClaudeCostRoots()
	opts := costs.SyncAllOptions{Instances: owners}
	window := "all time"
	if *days > 0 {
		opts.Since = time.Now().AddDate(0, 0, -*days)
		window = fmt.Sprintf("last %d days", *days)
	}
	var result costs.SyncResult
	if len(roots) == 0 {
		fmt.Println("No Claude transcripts found.")
	} else {
		fmt.Printf("Syncing token usage from %d Claude config dir(s), %s...\n", len(roots), window)
		result = costs.SyncAllTranscripts(context.Background(), costStore, pricer, roots, opts)
	}
	// Deck sessions running Kimi Code CLI: the usage records of their agent
	// journals, from where the last sync stopped.
	kimi := costs.SyncKimiCodeOwned(context.Background(), costStore, pricer, session.GetKimiConfigDir(), costs.KimiCodeSyncOptions{})
	result.SessionsScanned += kimi.SessionsScanned
	result.EventsImported += kimi.EventsImported
	result.EventsSkipped += kimi.EventsSkipped
	result.EventsRejected += kimi.EventsRejected
	result.Errors = append(result.Errors, kimi.Errors...)

	fmt.Printf("\nResults:\n")
	fmt.Printf("  Transcripts scanned: %d\n", result.SessionsScanned)
	fmt.Printf("  Messages imported:   %d\n", result.EventsImported)
	fmt.Printf("  Messages skipped:    %d (already tracked)\n", result.EventsSkipped)
	if result.EventsRejected > 0 {
		fmt.Printf("  Records rejected:    %d (invalid token counts)\n", result.EventsRejected)
	}
	if len(result.Errors) > 0 {
		fmt.Printf("  Errors:              %d\n", len(result.Errors))
		for i, e := range result.Errors {
			if i == 10 {
				fmt.Printf("    ... %d more\n", len(result.Errors)-10)
				break
			}
			fmt.Printf("    - %s\n", e)
		}
	}
}

// claudeAccountSlots maps each configured Claude slot's config dir to the
// slot name, so costs names an account as stats and sessions do.
func claudeAccountSlots() map[string]string {
	cfg, _ := session.LoadUserConfig()
	return session.ClaudeAccountSlotsByDir(cfg)
}

// discoverClaudeCostRoots is every Claude config dir costs reads, each
// named after the configured slot that owns it, else its dir name.
func discoverClaudeCostRoots() []costs.ClaudeRoot {
	home, _ := os.UserHomeDir()
	return costs.NameClaudeRoots(costs.DiscoverClaudeRoots(home, session.ClaudeConfigDirs()), claudeAccountSlots())
}

// handleCostsUsageBy prints token use per project or per account.
func handleCostsUsageBy(profile string, dim costs.UsageDim, args []string) {
	name := string(dim) + "s"
	fs := flag.NewFlagSet("costs "+name, flag.ContinueOnError)
	days := fs.Int("days", 7, "last N days (0: all)")
	limit := fs.Int("limit", 0, "show at most N rows (0: all)")
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	fs.Usage = func() {
		fmt.Printf("Usage: agent-deck costs %s [--days N] [--limit N] [--json]\n\n", name)
		fmt.Printf("Tokens per %s (input, output, cache read, cache write) and an estimated cost\n", dim)
		fmt.Println("at API list prices. Subscription logins are not billed per token: read the")
		fmt.Println("estimate as API-equivalent spend. Run `agent-deck costs sync` first.")
	}
	if len(args) == 1 && args[0] == "help" {
		fs.Usage()
		return
	}
	if err := parseCLIFlags(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		exitCLI(1)
	}
	if fs.NArg() > 0 || *days < 0 || *limit < 0 {
		fs.Usage()
		exitCLI(1)
	}
	costStore, storage := openCostStore(profile)
	defer storage.Close()
	pricer := newPricerFromConfig()
	var since time.Time
	if *days > 0 {
		since = time.Now().AddDate(0, 0, -*days)
	}
	var aliases map[string]string
	if dim == costs.DimAccount {
		// Rows an older version stored under a slot dir's base name
		// ("teamdir") belong to the slot ("team"), unless a dir no slot
		// owns still goes by that name.
		var inUse []string
		for _, r := range discoverClaudeCostRoots() {
			inUse = append(inUse, r.Account)
		}
		aliases = costs.LegacyAccountAliases(claudeAccountSlots(), inUse)
	}
	rows, err := costStore.UsageByAliased(dim, since, pricer, aliases)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}
	if *limit > 0 && len(rows) > *limit {
		rows = rows[:*limit]
	}
	limits := map[string]string{}
	if dim == costs.DimAccount {
		limits = claudeLimitsByAccount()
	}
	if *jsonOutput {
		type rowJSON struct {
			costs.UsageTotal
			TotalTokens    int64  `json:"total_tokens"`
			BillableTokens int64  `json:"input_output_cache_write_tokens"`
			Limits         string `json:"limits,omitempty"`
		}
		out := struct {
			Dimension string    `json:"dimension"`
			Days      int       `json:"days"`
			Rows      []rowJSON `json:"rows"`
		}{Dimension: string(dim), Days: *days, Rows: []rowJSON{}}
		for _, r := range rows {
			out.Rows = append(out.Rows, rowJSON{UsageTotal: r, TotalTokens: r.TotalTokens(), BillableTokens: r.BillableTokens(), Limits: limits[r.Key]})
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
		return
	}
	if len(rows) == 0 {
		fmt.Println("No token usage recorded. Run `agent-deck costs sync` first.")
		return
	}
	window := "all time"
	if *days > 0 {
		window = fmt.Sprintf("last %d days", *days)
	}
	fmt.Printf("Tokens by %s, %s (est. $ = API list price; subscriptions are not billed per token)\n\n", dim, window)
	fmt.Printf("%-44s %9s %9s %9s %9s %9s %10s %5s", strings.ToUpper(string(dim)), "INPUT", "OUTPUT", "CACHE-R", "CACHE-W", "TOTAL", "EST. $", "SESS")
	if dim == costs.DimAccount {
		fmt.Printf("  %s", "LIMITS")
	}
	fmt.Println()
	for _, r := range rows {
		est := costs.FormatUSD(r.CostMicrodollars)
		if r.UnpricedTokens > 0 {
			est += "*"
		}
		fmt.Printf("%-44s %9s %9s %9s %9s %9s %10s %5d", shortenKey(r.Key, 44),
			costs.FormatTokens(r.InputTokens), costs.FormatTokens(r.OutputTokens),
			costs.FormatTokens(r.CacheReadTokens), costs.FormatTokens(r.CacheWriteTokens),
			costs.FormatTokens(r.TotalTokens()), est, r.Sessions)
		if dim == costs.DimAccount {
			l := limits[r.Key]
			if l == "" {
				l = "- (agent-deck limits)"
			}
			fmt.Printf("  %s", l)
		}
		fmt.Println()
	}
	for _, r := range rows {
		if r.UnpricedTokens > 0 {
			fmt.Println("\n* the estimate leaves out tokens of models with no known price (set [costs.pricing.overrides]).")
			break
		}
	}
}

// claudeLimitsByAccount renders each Claude account slot's 5h/7d used % from
// the quota cache, keyed by the account name costs uses (config dir slot).
func claudeLimitsByAccount() map[string]string {
	out := map[string]string{}
	cfg, _ := session.LoadUserConfig()
	// Same consent as `agent-deck limits`: off unless [macapp] plugins.
	if cfg == nil || !cfg.Macapp.Plugins {
		return out
	}
	now := time.Now()
	slots := session.ClaudeAccountSlotsByDir(cfg)
	for _, acc := range claudeLimits(cfg, now) {
		if acc.ConfigDir == "" {
			continue
		}
		var parts []string
		for _, w := range acc.Windows {
			if w.Expired {
				continue
			}
			parts = append(parts, fmt.Sprintf("%s %.0f%%", w.Window, w.UsedPct))
		}
		if len(parts) > 0 {
			out[costs.AccountForConfigDirIn(session.ExpandPath(acc.ConfigDir), slots)] = strings.Join(parts, " ")
		}
	}
	return out
}

// shortenKey keeps the tail of a long project path, where its name is.
func shortenKey(k string, n int) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(k, home+"/") {
		k = "~" + strings.TrimPrefix(k, home)
	}
	if len(k) <= n {
		return k
	}
	return "..." + k[len(k)-(n-3):]
}

func handleCostsSummary(profile string, args []string) {
	// #1101: --json output so a remote agent-deck can be queried over SSH and
	// its cost totals merged into the local TUI's status-line cost segment.
	fs := flag.NewFlagSet("costs summary", flag.ContinueOnError)
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	if err := parseCLIFlags(fs, args); err != nil {
		exitCLI(1)
	}

	costStore, storage := openCostStore(profile)
	defer storage.Close()

	today, _ := costStore.TotalToday()
	yesterday, _ := costStore.TotalYesterday()
	week, _ := costStore.TotalThisWeek()
	lastWeek, _ := costStore.TotalLastWeek()
	month, _ := costStore.TotalThisMonth()
	lastMonth, _ := costStore.TotalLastMonth()
	projected, _ := costStore.ProjectedMonthly()

	if *jsonOutput {
		// Wire shape mirrors costs.RemoteCostSummary so SSHRunner can json.Unmarshal directly.
		payload := map[string]interface{}{
			"cost_today_microdollars":      today.TotalCostMicrodollars,
			"cost_yesterday_microdollars":  yesterday.TotalCostMicrodollars,
			"cost_this_week_microdollars":  week.TotalCostMicrodollars,
			"cost_last_week_microdollars":  lastWeek.TotalCostMicrodollars,
			"cost_this_month_microdollars": month.TotalCostMicrodollars,
			"cost_last_month_microdollars": lastMonth.TotalCostMicrodollars,
			"cost_projected_microdollars":  projected,
			"events_today":                 today.EventCount,
			"events_this_week":             week.EventCount,
			"events_this_month":            month.EventCount,
			"tokens_today":                 tokenTotal(today),
			"tokens_this_week":             tokenTotal(week),
			"tokens_this_month":            tokenTotal(month),
		}
		enc := json.NewEncoder(os.Stdout)
		_ = enc.Encode(payload)
		return
	}

	if today.EventCount+week.EventCount+month.EventCount == 0 {
		fmt.Println("No token usage recorded yet. Run `agent-deck costs sync` to read the")
		fmt.Println("Claude transcripts of every account on this machine.")
		return
	}
	tok := func(c costs.CostSummary) string {
		total := c.TotalInputTokens + c.TotalOutputTokens + c.TotalCacheReadTokens + c.TotalCacheWriteTokens
		return fmt.Sprintf("%s tokens (in %s, out %s, cache read %s, cache write %s)", costs.FormatTokens(total),
			costs.FormatTokens(c.TotalInputTokens), costs.FormatTokens(c.TotalOutputTokens),
			costs.FormatTokens(c.TotalCacheReadTokens), costs.FormatTokens(c.TotalCacheWriteTokens))
	}
	fmt.Printf("Token Summary (est. $ at API list prices; subscription logins are not billed per token):\n")
	fmt.Printf("  Today:      %s, est. %s (%d messages)\n", tok(today), costs.FormatUSD(today.TotalCostMicrodollars), today.EventCount)
	fmt.Printf("  This week:  %s, est. %s (%d messages)\n", tok(week), costs.FormatUSD(week.TotalCostMicrodollars), week.EventCount)
	fmt.Printf("  This month: %s, est. %s (%d messages)\n", tok(month), costs.FormatUSD(month.TotalCostMicrodollars), month.EventCount)
	fmt.Printf("  Projected:  est. %s/mo\n", costs.FormatUSD(projected))
	fmt.Println("  Per project: agent-deck costs projects   Per account: agent-deck costs accounts")

	top, _ := costStore.TopSessionsByCost(5)
	if len(top) > 0 {
		fmt.Printf("\nTop Sessions:\n")
		for i, sc := range top {
			title := sc.SessionTitle
			if title == "" {
				title = sc.SessionID
			}
			fmt.Printf("  %d. %-30s %s (%d events)\n", i+1, title, costs.FormatUSD(sc.CostMicrodollars), sc.EventCount)
		}
	}

	// A model with no known price is "unpriced", never $0 (#3438 docs).
	byModel, _ := costStore.ModelCosts(newPricerFromConfig())
	if len(byModel) > 0 {
		fmt.Printf("\nCost by Model:\n")
		unpriced := false
		for _, m := range byModel {
			fmt.Printf("  %-30s %s\n", m.Model, costs.FormatModelCost(m))
			unpriced = unpriced || m.Unpriced
		}
		if unpriced {
			fmt.Println("  unpriced: no known price for the model; its tokens are not in any estimate (set [costs.pricing.overrides]).")
		}
	}
}

// tokenTotal is input + output + cache read + cache write.
func tokenTotal(c costs.CostSummary) int64 {
	return c.TotalInputTokens + c.TotalOutputTokens + c.TotalCacheReadTokens + c.TotalCacheWriteTokens
}

func handleCostsRecompute(profile string, args []string) {
	dryRun := false
	for _, a := range args {
		switch a {
		case "--dry-run", "-n":
			dryRun = true
		case "-h", "--help":
			fmt.Println("Usage: agent-deck costs recompute [--dry-run]")
			fmt.Println("\nRecalculate cost_microdollars for every cost_events row using current")
			fmt.Println("pricing data (defaults + user overrides). Rows whose model is unknown to")
			fmt.Println("the pricer are left untouched. Idempotent.")
			return
		default:
			fmt.Fprintf(os.Stderr, "Unknown flag: %s\n", a)
			fmt.Fprintln(os.Stderr, "Usage: agent-deck costs recompute [--dry-run]")
			exitCLI(1)
		}
	}

	costStore, storage := openCostStore(profile)
	defer storage.Close()
	pricer := newPricerFromConfig()

	if dryRun {
		fmt.Println("Recomputing cost_events (dry-run, no rows will be modified)...")
	} else {
		fmt.Println("Recomputing cost_events...")
	}

	updated, skipped, err := costs.Recompute(context.Background(), costStore, pricer, dryRun)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}

	fmt.Printf("\nResults:\n")
	if dryRun {
		fmt.Printf("  Would update: %d\n", updated)
	} else {
		fmt.Printf("  Updated:      %d\n", updated)
	}
	fmt.Printf("  Skipped:      %d (already correct or unknown model)\n", skipped)
	if dryRun && updated > 0 {
		fmt.Println("\nRe-run without --dry-run to apply changes.")
	}
}
