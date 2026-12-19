package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"al.essio.dev/pkg/shellescape"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// envVarFlags implements flag.Value for repeatable -env KEY=VALUE flags.
//
// The flag package prints a rejected value verbatim ("invalid value %q for
// flag -env"), and a malformed entry ('API_KEY sk-…' with no '=') is the
// secret itself. So Set never rejects: it records the first problem, with no
// value in it, and the caller reports it after parsing (exitOnEnvFlagError).
type envVarFlags struct {
	vals map[string]string
	err  error
}

func newEnvVarFlags() *envVarFlags { return &envVarFlags{vals: make(map[string]string)} }

func (e *envVarFlags) String() string { return "" }

func (e *envVarFlags) Set(val string) error {
	if err := e.add(val); err != nil && e.err == nil {
		e.err = err
	}
	return nil
}

// add validates and stores one KEY=VALUE. Its errors never quote any part of
// the entry: without an '=' the whole entry may be a bare token ('ghp_…'), and
// a rejected name may be one too, so they carry only a reason.
func (e *envVarFlags) add(val string) error {
	key, value, ok := strings.Cut(val, "=")
	if !ok {
		return fmt.Errorf("invalid env format: missing '=' (expected KEY=VALUE)")
	}
	if reason := session.EnvKeyRejectReason(key); reason != "" {
		return fmt.Errorf("invalid environment variable name (%s, %d bytes), expected KEY=VALUE", reason, len(key))
	}
	e.vals[key] = value
	return nil
}

// Err reports the first rejected -env entry, or nil.
func (e *envVarFlags) Err() error { return e.err }

// Map returns the accepted KEY=VALUE pairs.
func (e *envVarFlags) Map() map[string]string { return e.vals }

// exitOnEnvFlagError reports a rejected -env entry the way a flag parse error
// is reported (message, usage, exit 2) but without echoing the value.
func exitOnEnvFlagError(fs *flag.FlagSet, e *envVarFlags) {
	if e == nil || e.Err() == nil {
		return
	}
	fmt.Fprintf(fs.Output(), "invalid value for flag -env: %v\n", e.Err())
	if fs.Usage != nil {
		fs.Usage()
	}
	exitCLI(2)
}

// handleConductor dispatches conductor subcommands
func handleConductor(profile string, args []string) {
	if len(args) == 0 {
		printConductorHelp()
		return
	}

	switch args[0] {
	case "setup":
		handleConductorSetup(profile, args[1:])
	case "teardown":
		handleConductorTeardown(profile, args[1:])
	case "status":
		handleConductorStatus(profile, args[1:])
	case "list":
		handleConductorList(profile, args[1:])
	case "move":
		handleConductorMove(profile, args[1:])
	case "migrate-dir":
		handleConductorMigrateDir(profile, args[1:])
	case "heartbeat-tick":
		handleConductorHeartbeatTick(profile, args[1:])
	case "notify":
		handleConductorNotify(profile, args[1:])
	case "outbox":
		handleConductorOutbox(profile, args[1:])
	case "tier-filter":
		handleConductorTierFilter(profile, args[1:])
	case "help", "--help", "-h":
		printConductorHelp()
	default:
		fmt.Fprintf(os.Stderr, "Unknown conductor command: %s\n", args[0])
		fmt.Fprintln(os.Stderr)
		printConductorHelp()
		exitCLI(1)
	}
}

// exitUnlessDefaultDeck refuses a conductor command that installs, repoints
// or removes the host's conductor services (bridge, heartbeat, notifier and
// standing-orders units have one fixed name or label per user and serve the
// default deck) while AGENT_DECK_HOME is set: it prints why and exits 1
// before anything is written.
func exitUnlessDefaultDeck(what string) {
	if err := agentpaths.DefaultDeckOnly(what); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}
}

// runAutoMigration runs legacy conductor migration and prints results
func runAutoMigration(jsonOutput bool) {
	migratedLegacy, err := session.MigrateLegacyConductors()
	if err != nil && !jsonOutput {
		fmt.Fprintf(os.Stderr, "Warning: migration check failed: %v\n", err)
	}

	migratedPolicy, err := session.MigrateConductorPolicySplit()
	if err != nil && !jsonOutput {
		fmt.Fprintf(os.Stderr, "Warning: policy migration check failed: %v\n", err)
	}

	migratedLearnings, err := session.MigrateConductorLearnings()
	if err != nil && !jsonOutput {
		fmt.Fprintf(os.Stderr, "Warning: learnings migration check failed: %v\n", err)
	}

	migratedHeartbeatScripts, err := session.MigrateConductorHeartbeatScripts()
	if err != nil && !jsonOutput {
		fmt.Fprintf(os.Stderr, "Warning: heartbeat script migration check failed: %v\n", err)
	}

	if !jsonOutput {
		for _, name := range migratedLegacy {
			fmt.Printf("  [migrated] Legacy conductor: %s\n", name)
		}
		for _, name := range migratedPolicy {
			fmt.Printf("  [migrated] Updated policy split: %s\n", name)
		}
		for _, name := range migratedLearnings {
			fmt.Printf("  [migrated] Added learnings: %s\n", name)
		}
		for _, name := range migratedHeartbeatScripts {
			// The rendered script self-heals here, but the launchd plist /
			// systemd unit bakes the old absolute paths and is only
			// regenerated by 'conductor setup'. Warn instead of implying full
			// reconciliation. Detection is side-effect-free (no launchctl).
			if session.HeartbeatDaemonStale(name) {
				fmt.Printf("  [migrated] Refreshed heartbeat script: %s (heartbeat daemon may be stale — run 'agent-deck conductor setup %s' to reload)\n", name, name)
			} else {
				fmt.Printf("  [migrated] Refreshed heartbeat script: %s\n", name)
			}
		}
	}
}

// parseConductorSetupArgs parses setup flags and returns the conductor name and any extra positional args.
func parseConductorSetupArgs(fs *flag.FlagSet, args []string) (string, []string, error) {
	if err := fs.Parse(normalizeArgs(fs, args)); err != nil {
		return "", nil, err
	}
	remaining := fs.Args()
	if len(remaining) == 0 {
		return "", nil, nil
	}
	return remaining[0], remaining[1:], nil
}

func yesAnswer(s string) bool { return s == "y" || s == "yes" }

// resolveConductorSetupAgent picks the agent `conductor setup` runs with. An
// explicit --agent always wins: that is how a conductor switches runtimes.
// Without one, an existing conductor keeps the agent stored in its meta.json,
// so a bare re-run (the documented way to add channels later) does not reset
// it to the claude default and then clean up its instructions file as a stale
// sibling (#2434). A brand-new conductor gets the flag default. When the stored
// meta cannot be trusted (unreadable, or an agent this build does not know) a
// bare re-run refuses rather than guessing, since a wrong guess is the same
// clobber.
func resolveConductorSetupAgent(fs *flag.FlagSet, name string) (string, error) {
	requested := fs.Lookup("agent").Value.String()
	explicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "agent" {
			explicit = true
		}
	})
	if explicit {
		return requested, nil
	}
	existing, err := session.LoadConductorMeta(name)
	if errors.Is(err, os.ErrNotExist) {
		return requested, nil
	}
	if err != nil {
		return "", fmt.Errorf("cannot read the existing agent of conductor %q (%v); pass --agent explicitly", name, err)
	}
	if existing.Warning != "" {
		return "", fmt.Errorf("conductor %q uses agent %q, which this build does not recognize; pass --agent explicitly", name, existing.Agent)
	}
	return existing.GetAgent(), nil
}

// handleConductorSetup sets up a named conductor with directories, sessions, and optionally the Telegram bridge
func handleConductorSetup(profile string, args []string) {
	fs := flag.NewFlagSet("conductor setup", flag.ContinueOnError)
	fs.String("agent", session.ConductorAgentClaude, "Conductor agent runtime (claude, codex, hermes, or pi); a re-run without it keeps the conductor's current agent")
	noClearOnCompact := fs.Bool("no-clear-on-compact", false, "Claude-only: allow normal compaction instead of /clear when context fills up (the /clear only arms on an established context window: AGENTDECK_CONTEXT_WINDOW or a harness-reported size)")
	description := fs.String("description", "", "Description for this conductor")
	heartbeat := fs.Bool("heartbeat", false, "Enable heartbeat for this conductor (default)")
	noHeartbeat := fs.Bool("no-heartbeat", false, "Disable heartbeat for this conductor")
	noOrders := fs.Bool("no-orders", false, "Do not install this host's standing-orders timer (agent-deck orders)")
	heartbeatIdleMinutes := fs.Int("heartbeat-idle-minutes", 0, "Minutes of idle time before pausing heartbeats (default 0=disabled, negative also disabled)")
	instructionsMD := fs.String("instructions-md", "", "Custom instructions file for this conductor (agent-specific, e.g., ~/docs/conductor-ops.md)")
	sharedInstructionsMD := fs.String("shared-instructions-md", "", "Custom shared instructions file for all conductors of this agent")
	claudeMD := fs.String("claude-md", "", "Custom CLAUDE.md for this conductor (e.g., ~/docs/conductor-ryan.md)")
	policyMD := fs.String("policy-md", "", "Custom POLICY.md for this conductor (e.g., ~/docs/my-policy.md)")
	heartbeatRulesMD := fs.String("heartbeat-rules-md", "", "Custom HEARTBEAT_RULES.md for this conductor (e.g., ~/docs/my-heartbeat-rules.md)")
	sharedClaudeMD := fs.String("shared-claude-md", "", "Custom path for shared CLAUDE.md (e.g., ~/docs/conductor-shared.md)")
	sharedPolicyMD := fs.String("shared-policy-md", "", "Custom path for shared POLICY.md (e.g., ~/docs/conductor-policy.md)")
	envFile := fs.String("env-file", "", "Path to .env file to source before conductor starts (e.g., ~/.conductor.env)")
	envFlags := newEnvVarFlags()
	fs.Var(envFlags, "env", "Environment variable in KEY=VALUE format (can be repeated)")
	jsonOutput := fs.Bool("json", false, "Output as JSON")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck [-p profile] conductor setup <name> [options]")
		fmt.Println()
		fmt.Println("Set up a named conductor: creates its directory, instructions file, meta.json, and session registration.")
		fmt.Println("Multiple conductors can exist per profile.")
		fmt.Println()
		fmt.Println("Arguments:")
		fmt.Println("  <name>    Conductor name (e.g., ryan, infra, monitor)")
		fmt.Println()
		fmt.Println("Options:")
		fmt.Println("  -agent string")
		fmt.Println("        Conductor agent runtime: claude, codex, hermes, or pi (default \"claude\")")
		fmt.Println("        A re-run without -agent keeps the conductor's current agent")
		fmt.Println("  -description string")
		fmt.Println("        Description for this conductor")
		fmt.Println("  -heartbeat")
		fmt.Println("        Enable heartbeat for this conductor (default)")
		fmt.Println("  -no-heartbeat")
		fmt.Println("        Disable heartbeat for this conductor")
		fmt.Println("  -no-orders")
		fmt.Println("        Do not install this host's one-minute standing-orders timer (agent-deck orders)")
		fmt.Println("  -heartbeat-idle-minutes int")
		fmt.Println("        Minutes of idle time before pausing heartbeats (default 0=disabled, negative also disabled)")
		fmt.Println("  -no-clear-on-compact")
		fmt.Println("        Claude-only: allow normal compaction instead of /clear when context fills up")
		fmt.Println("        The /clear only arms on an established context window (AGENTDECK_CONTEXT_WINDOW")
		fmt.Println("        or a harness-reported size); a window inferred from the model id leaves it off.")
		fmt.Println()
		fmt.Println("Conductor-specific files:")
		fmt.Println("  -instructions-md string")
		fmt.Println("        Custom instructions file for this conductor (agent-specific)")
		fmt.Println("  -claude-md string")
		fmt.Println("        Deprecated Claude-only alias for -instructions-md")
		fmt.Println("  -policy-md string")
		fmt.Println("        Custom POLICY.md for this conductor (e.g., ~/docs/my-policy.md)")
		fmt.Println("  -heartbeat-rules-md string")
		fmt.Println("        Custom HEARTBEAT_RULES.md for this conductor (e.g., ~/docs/my-heartbeat-rules.md)")
		fmt.Println()
		fmt.Println("Shared files (all conductors):")
		fmt.Println("  -shared-instructions-md string")
		fmt.Println("        Custom shared instructions file for all conductors of this agent")
		fmt.Println("  -shared-claude-md string")
		fmt.Println("        Deprecated Claude-only alias for -shared-instructions-md")
		fmt.Println("  -shared-policy-md string")
		fmt.Println("        Custom path for shared POLICY.md (e.g., ~/docs/conductor-policy.md)")
		fmt.Println()
		fmt.Println("Environment:")
		fmt.Println("  -env KEY=VALUE")
		fmt.Println("        Environment variable for the conductor session (can be repeated)")
		fmt.Println("  -env-file string")
		fmt.Println("        Path to .env file to source before conductor starts")
		fmt.Println()
		fmt.Println("Output:")
		fmt.Println("  -json")
		fmt.Println("        Output as JSON")
	}

	name, extras, err := parseConductorSetupArgs(fs, args)
	exitOnFlagError(err)
	exitOnEnvFlagError(fs, envFlags)
	exitUnlessDefaultDeck("conductor setup")

	if name == "" {
		fmt.Fprintln(os.Stderr, "Error: conductor name is required")
		fmt.Fprintln(os.Stderr, "Usage: agent-deck [-p profile] conductor setup <name>")
		exitCLI(1)
	}
	if len(extras) > 0 {
		fmt.Fprintf(os.Stderr, "Error: unexpected arguments: %s\n", strings.Join(extras, " "))
		exitCLI(1)
	}

	if err := session.ValidateConductorName(name); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}
	resolvedAgent, err := resolveConductorSetupAgent(fs, name)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}
	spec, err := session.GetConductorAgentSpec(resolvedAgent)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}
	if *instructionsMD != "" && *claudeMD != "" {
		fmt.Fprintln(os.Stderr, "Error: use only one of -instructions-md or -claude-md")
		exitCLI(1)
	}
	if *sharedInstructionsMD != "" && *sharedClaudeMD != "" {
		fmt.Fprintln(os.Stderr, "Error: use only one of -shared-instructions-md or -shared-claude-md")
		exitCLI(1)
	}
	resolvedInstructionsMD := *instructionsMD
	if resolvedInstructionsMD == "" {
		resolvedInstructionsMD = *claudeMD
	}
	resolvedSharedInstructionsMD := *sharedInstructionsMD
	if resolvedSharedInstructionsMD == "" {
		resolvedSharedInstructionsMD = *sharedClaudeMD
	}
	if spec.Agent != session.ConductorAgentClaude && (*claudeMD != "" || *sharedClaudeMD != "") {
		fmt.Fprintln(os.Stderr, "Error: -claude-md and -shared-claude-md are only valid with --agent=claude")
		exitCLI(1)
	}
	// #1790/#1822 F2: route through the guarded resolver, not a bare
	// GetEffectiveProfile — this value goes on to SetupConductorWithAgent
	// and NewStorageWithProfile below, both of which create on-disk state.
	// A bare GetEffectiveProfile would let a CLAUDE_CONFIG_DIR-inferred name
	// that doesn't match an existing profile look like an explicit -p
	// selection once resolved here, bypassing the #1790 guard a second hop
	// downstream.
	resolvedProfile, err := session.ResolveProfileForStorage(profile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: failed to resolve profile: %v\n", err)
		exitCLI(1)
	}

	// Auto-migrate legacy conductors
	runAutoMigration(*jsonOutput)

	// Determine heartbeat setting (on by default; --no-heartbeat disables, --heartbeat re-confirms)
	heartbeatEnabled := !*noHeartbeat || *heartbeat

	// Step 1: Load config and check if conductor system is enabled
	config, err := session.LoadUserConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error loading config: %v\n", err)
		exitCLI(1)
	}

	settings := config.Conductor
	// Token presence is sufficient: the wizard saves atomically after collecting
	// all fields, so a token implies a complete config for that channel.
	telegramConfigured := settings.Telegram.Token != ""
	slackConfigured := settings.Slack.BotToken != ""
	discordConfigured := settings.Discord.BotToken != ""
	mattermostConfigured := settings.Mattermost.BotToken != ""

	// v1.7.22: warn on the "global telegram enabled in profile settings.json"
	// anti-pattern that silently leaks pollers to every claude session under
	// this profile. We detect but do not auto-mutate settings.json (#658).
	cfgDir := config.GetProfileClaudeConfigDir(resolvedProfile)
	if cfgDir == "" {
		cfgDir = session.GetClaudeConfigDirForGroup("")
	}
	if globalTelegramEnabled, _ := readTelegramGloballyEnabled(cfgDir); globalTelegramEnabled {
		emitTelegramWarnings(os.Stderr, session.TelegramValidatorInput{
			GlobalEnabled: true,
		})
		// Issue #666: the v1.7.22 warn-only path was insufficient. Users
		// missed the warning and kept losing generic child sessions to 409
		// crashes. Auto-remediate so every profile that setup touches is
		// left safe.
		if changed, err := disableTelegramGlobally(cfgDir); err != nil {
			fmt.Fprintf(os.Stderr, "⚠  could not auto-disable enabledPlugins.telegram in %s/settings.json: %v\n", cfgDir, err)
		} else if changed {
			fmt.Fprintf(os.Stdout, "✓ Auto-disabled enabledPlugins.\"%s\" in %s/settings.json (issue #666 remediation)\n", "telegram@claude-plugins-official", cfgDir)
		}
	}

	// Step 2a: First-time intro (only shown when no conductors exist yet).
	if !*jsonOutput && !session.ConductorSystemActive() {
		fmt.Println("Conductor Setup")
		fmt.Println("===============")
		fmt.Println()
		fmt.Printf("The conductor system lets you create named persistent %s conductor sessions that\n", spec.DisplayName)
		fmt.Println("monitor and orchestrate all your agent-deck sessions.")
		fmt.Println()
		fmt.Println("Conductors work locally by default — interact via the TUI or CLI.")
		fmt.Println("You can optionally connect remote channels (Telegram, Slack, Discord, Mattermost)")
		fmt.Println("for mobile and remote access.")
		fmt.Println()
	}

	// An install from before the Slack allow-list was required: the wizard
	// below skips configured channels, so say here why the bot refuses.
	if msg := slackAccessWarning(settings.Slack); msg != "" {
		fmt.Fprintln(os.Stderr, msg)
	}

	// Step 2b: Offer channel configuration for any unconfigured channels.
	// Runs on first setup and on re-runs, so users can add channels later.
	// Skipped in --json mode: interactive prompts would hang on stdin.
	if !*jsonOutput && (!telegramConfigured || !slackConfigured || !discordConfigured || !mattermostConfigured) {
		reader := bufio.NewReader(os.Stdin)

		fmt.Print("Add remote channels for mobile/remote access? (y/N): ")
		channelAnswer, _ := reader.ReadString('\n')
		channelAnswer = strings.TrimSpace(strings.ToLower(channelAnswer))

		if yesAnswer(channelAnswer) {
			configChanged := false

			if !telegramConfigured {
				fmt.Print("Connect Telegram bot for mobile control? (y/N): ")
				tgAnswer, _ := reader.ReadString('\n')
				tgAnswer = strings.TrimSpace(strings.ToLower(tgAnswer))

				if yesAnswer(tgAnswer) {
					fmt.Println()
					fmt.Println("  1. Message @BotFather on Telegram -> /newbot -> copy the token")
					fmt.Println("  2. Message @userinfobot on Telegram -> copy your user ID")
					fmt.Println()

					fmt.Print("Telegram bot token: ")
					token, _ := reader.ReadString('\n')
					token = strings.TrimSpace(token)
					if token == "" {
						fmt.Fprintln(os.Stderr, "Error: token is required")
						exitCLI(1)
					}

					fmt.Print("Your Telegram user ID: ")
					userIDStr, _ := reader.ReadString('\n')
					userIDStr = strings.TrimSpace(userIDStr)
					userID, err := strconv.ParseInt(userIDStr, 10, 64)
					if err != nil || userID == 0 {
						fmt.Fprintln(os.Stderr, "Error: valid user ID is required")
						exitCLI(1)
					}

					settings.Telegram = session.TelegramSettings{Token: token, UserID: session.NewConductorID(userID)}
					configChanged = true
				}
			}

			if !slackConfigured {
				fmt.Print("Connect Slack bot for channel-based control? (y/N): ")
				slackAnswer, _ := reader.ReadString('\n')
				slackAnswer = strings.TrimSpace(strings.ToLower(slackAnswer))

				if yesAnswer(slackAnswer) {
					fmt.Println()
					fmt.Println("  1. Create a Slack app at https://api.slack.com/apps")
					fmt.Println("  2. Enable Socket Mode -> generate an app-level token (xapp-...)")
					fmt.Println("  3. Add bot scopes: chat:write, channels:history, channels:read, app_mentions:read")
					fmt.Println("  4. Enable Event Subscriptions -> subscribe to bot events: message.channels, app_mention")
					fmt.Println("  5. Install the app to your workspace")
					fmt.Println("  6. Invite the bot to your channel (/invite @botname)")
					fmt.Println()

					fmt.Print("Slack bot token (xoxb-...): ")
					botToken, _ := reader.ReadString('\n')
					botToken = strings.TrimSpace(botToken)
					if botToken == "" {
						fmt.Fprintln(os.Stderr, "Error: bot token is required")
						exitCLI(1)
					}

					fmt.Print("Slack app token (xapp-...): ")
					appToken, _ := reader.ReadString('\n')
					appToken = strings.TrimSpace(appToken)
					if appToken == "" {
						fmt.Fprintln(os.Stderr, "Error: app token is required")
						exitCLI(1)
					}

					fmt.Print("Slack channel ID (C01234...): ")
					channelID, _ := reader.ReadString('\n')
					channelID = strings.TrimSpace(channelID)
					if channelID == "" {
						fmt.Fprintln(os.Stderr, "Error: channel ID is required")
						exitCLI(1)
					}

					settings.Slack = withSlackCredentials(settings.Slack, botToken, appToken, channelID)
					if len(settings.Slack.AllowedUserIDs) == 0 && !settings.Slack.AllowAllUsers {
						slack, err := promptSlackAccess(reader, os.Stdout, settings.Slack)
						if err != nil {
							fmt.Fprintf(os.Stderr, "Error: %v\n", err)
							exitCLI(1)
						}
						settings.Slack = slack
					}
					configChanged = true
				}
			}

			if !discordConfigured {
				fmt.Print("Connect Discord bot for channel-based control? (y/N): ")
				dcAnswer, _ := reader.ReadString('\n')
				dcAnswer = strings.TrimSpace(strings.ToLower(dcAnswer))

				if yesAnswer(dcAnswer) {
					fmt.Println()
					fmt.Println("  1. Create an application at https://discord.com/developers/applications")
					fmt.Println("  2. Bot tab -> create bot, copy the token")
					fmt.Println("  3. Enable MESSAGE CONTENT intent in the Bot tab")
					fmt.Println("  4. OAuth2 -> URL Generator: scopes=[bot, applications.commands],")
					fmt.Println("     permissions=[Send Messages, Read Message History]")
					fmt.Println("  5. Invite bot to your server using the generated URL")
					fmt.Println()

					fmt.Print("Discord bot token: ")
					dcBotToken, _ := reader.ReadString('\n')
					dcBotToken = strings.TrimSpace(dcBotToken)
					if dcBotToken == "" {
						fmt.Fprintln(os.Stderr, "Error: bot token is required")
						exitCLI(1)
					}

					fmt.Print("Discord guild (server) ID: ")
					dcGuildIDStr, _ := reader.ReadString('\n')
					dcGuildIDStr = strings.TrimSpace(dcGuildIDStr)
					dcGuildID, err := strconv.ParseInt(dcGuildIDStr, 10, 64)
					if err != nil || dcGuildID == 0 {
						fmt.Fprintln(os.Stderr, "Error: valid guild ID is required")
						exitCLI(1)
					}

					fmt.Print("Discord channel ID: ")
					dcChannelIDStr, _ := reader.ReadString('\n')
					dcChannelIDStr = strings.TrimSpace(dcChannelIDStr)
					dcChannelID, err := strconv.ParseInt(dcChannelIDStr, 10, 64)
					if err != nil || dcChannelID == 0 {
						fmt.Fprintln(os.Stderr, "Error: valid channel ID is required")
						exitCLI(1)
					}

					fmt.Print("Your Discord user ID: ")
					dcUserIDStr, _ := reader.ReadString('\n')
					dcUserIDStr = strings.TrimSpace(dcUserIDStr)
					dcUserID, err := strconv.ParseInt(dcUserIDStr, 10, 64)
					if err != nil || dcUserID == 0 {
						fmt.Fprintln(os.Stderr, "Error: valid user ID is required")
						exitCLI(1)
					}

					settings.Discord = session.DiscordSettings{BotToken: dcBotToken, GuildID: session.NewConductorID(dcGuildID), ChannelID: session.NewConductorID(dcChannelID), UserID: session.NewConductorID(dcUserID)}
					configChanged = true
				}
			}

			if !mattermostConfigured {
				fmt.Print("Connect Mattermost bot for chat-based control? (y/N): ")
				mmAnswer, _ := reader.ReadString('\n')
				mmAnswer = strings.TrimSpace(strings.ToLower(mmAnswer))

				if yesAnswer(mmAnswer) {
					mm, err := promptMattermostSettings(reader, os.Stdout)
					if err != nil {
						fmt.Fprintf(os.Stderr, "Error: %v\n", err)
						exitCLI(1)
					}
					settings.Mattermost = mm
					configChanged = true
				}
			}

			if configChanged {
				if settings.HeartbeatInterval == nil {
					heartbeatDefault := 15
					settings.HeartbeatInterval = &heartbeatDefault
				}
				config.Conductor = settings

				telegramConfigured = settings.Telegram.Token != ""
				slackConfigured = settings.Slack.BotToken != ""
				discordConfigured = settings.Discord.BotToken != ""
				mattermostConfigured = settings.Mattermost.BotToken != ""

				if err := session.SaveUserConfig(config); err != nil {
					fmt.Fprintf(os.Stderr, "Error saving config: %v\n", err)
					exitCLI(1)
				}
				fmt.Println()
				fmt.Println("[ok] Conductor config saved to config.toml")
			}
		}
	}

	// Ensure heartbeat interval is defaulted regardless of channel config path.
	if heartbeatEnabled && settings.HeartbeatInterval == nil {
		heartbeatDefault := 15
		settings.HeartbeatInterval = &heartbeatDefault
		config.Conductor = settings
		if err := session.SaveUserConfig(config); err != nil {
			fmt.Fprintf(os.Stderr, "Error saving config: %v\n", err)
			exitCLI(1)
		}
	}

	// Step 3: Install/update shared instructions file for the selected agent
	if err := session.InstallSharedConductorInstructions(spec.Agent, resolvedSharedInstructionsMD); err != nil {
		fmt.Fprintf(os.Stderr, "Error installing shared %s: %v\n", spec.InstructionsFileName, err)
		exitCLI(1)
	}
	if !*jsonOutput {
		fmt.Printf("[ok] Shared %s installed/updated\n", spec.InstructionsFileName)
	}

	// Step 3b: Install/update shared POLICY.md
	if err := session.InstallPolicyMD(*sharedPolicyMD); err != nil {
		fmt.Fprintf(os.Stderr, "Error installing POLICY.md: %v\n", err)
		exitCLI(1)
	}
	if !*jsonOutput {
		fmt.Println("[ok] Shared POLICY.md installed/updated")
	}

	// Step 3c: Install shared LEARNINGS.md (don't overwrite existing)
	if err := session.InstallLearningsMD(); err != nil {
		fmt.Fprintf(os.Stderr, "Error installing LEARNINGS.md: %v\n", err)
		exitCLI(1)
	}
	if !*jsonOutput {
		fmt.Println("[ok] Shared LEARNINGS.md installed")
	}

	// Step 4: Set up the named conductor
	if !*jsonOutput {
		fmt.Printf("\nSetting up conductor: %s (profile: %s)\n", name, resolvedProfile)
	}

	clearOnCompact := !*noClearOnCompact
	if !spec.SupportsClearOnCompact {
		clearOnCompact = false
	}
	var envMap map[string]string
	if len(envFlags.Map()) > 0 {
		envMap = envFlags.Map()
	}
	if err := session.SetupConductorWithAgent(name, resolvedProfile, spec.Agent, heartbeatEnabled, clearOnCompact, *description, resolvedInstructionsMD, *policyMD, *heartbeatRulesMD, envMap, *envFile, *heartbeatIdleMinutes); err != nil {
		fmt.Fprintf(os.Stderr, "Error setting up conductor %s: %v\n", name, err)
		exitCLI(1)
	}
	if !*jsonOutput {
		fmt.Printf("  [ok] Directory, %s, and meta.json created\n", spec.InstructionsFileName)
	}

	// Step 5: Register session in the profile's storage
	sessionTitle := session.ConductorSessionTitle(name)
	storage, err := session.OpenStorage(resolvedProfile, session.MayCreateProfile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error loading storage for %s: %v\n", resolvedProfile, err)
		exitCLI(1)
	}

	instances, groups, err := storage.LoadWithGroups()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error loading sessions for %s: %v\n", resolvedProfile, err)
		exitCLI(1)
	}

	instances, conductorInst, existed := registerConductorSession(instances, name, spec)
	sessionID := conductorInst.ID
	if !*jsonOutput {
		if existed {
			fmt.Printf("  [ok] Session '%s' already registered and synced to %s (ID: %s)\n", conductorInst.Title, spec.Agent, sessionID[:8])
		} else {
			fmt.Printf("  [ok] Session '%s' registered as %s (ID: %s)\n", sessionTitle, spec.Agent, sessionID[:8])
		}
	}

	// Always ensure conductor group is pinned to top
	groupTree := session.NewGroupTreeWithGroups(instances, groups)
	groupTree.DefaultMaxConcurrent = config.GroupDefaults.MaxConcurrent
	conductorGroup := groupTree.CreateGroup("conductor")
	conductorGroup.Order = -1

	if err := storage.SaveWithGroups(instances, groupTree); err != nil {
		fmt.Fprintf(os.Stderr, "Error saving session for %s: %v\n", resolvedProfile, err)
		exitCLI(1)
	}
	// Recall phase 1: a conductor session carries its purpose as a durable
	// hint from the start (docs/recall.md), so the hint corpus does not
	// depend on anyone typing --hint on the high-volume creation path.
	if db := storage.GetDB(); db != nil && !existed {
		if err := db.SetSessionHint(statedb.HintScopeInstance, sessionID, hintKeyPurpose, "conductor "+name, statedb.HintSourceConductor, ""); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: recall hint: %v\n", err)
		}
	}

	// Step 6: Install heartbeat timer (if heartbeat enabled and interval > 0)
	if heartbeatEnabled {
		interval := settings.GetHeartbeatInterval()
		if interval <= 0 {
			if !*jsonOutput {
				fmt.Println("  [skip] Heartbeat disabled (interval = 0)")
			}
		} else {
			if err := session.InstallHeartbeatScript(name, resolvedProfile); err != nil {
				fmt.Fprintf(os.Stderr, "Warning: failed to install heartbeat script: %v\n", err)
			} else if err := session.InstallHeartbeatDaemon(name, resolvedProfile, interval); err != nil {
				fmt.Fprintf(os.Stderr, "Warning: failed to install heartbeat daemon: %v\n", err)
			} else if !*jsonOutput {
				fmt.Printf("  [ok] Heartbeat timer installed (every %d min)\n", interval)
			}
		}
	}

	// Step 6b: Standing orders: one host-wide timer runs `orders tick --all`
	// every minute; a conductor without ORDERS.md costs it one stat.
	if !*noOrders {
		if path, err := session.InstallOrdersDaemon(); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: standing-orders timer not installed: %v\n", err)
		} else if !*jsonOutput {
			fmt.Printf("  [ok] Standing-orders timer installed (every 1 min): %s\n", path)
		}
	}

	// Step 7: Install bridge (if Telegram, Slack, Discord, or Mattermost is configured)
	var plistPath string
	if telegramConfigured || slackConfigured || discordConfigured || mattermostConfigured {
		if !*jsonOutput {
			fmt.Println()
			fmt.Println("Installing bridge...")
		}

		depsInstalled := installPythonDeps()

		if err := session.InstallBridgeScript(); err != nil {
			fmt.Fprintf(os.Stderr, "Error installing bridge.py: %v\n", err)
			exitCLI(1)
		}
		if !*jsonOutput {
			fmt.Println("[ok] bridge.py installed")
		}

		if !depsInstalled {
			// Don't register a launchd job that will crash-loop silently on
			// the missing imports. installPythonDeps() already printed an
			// actionable error block; surface a one-liner here too so the
			// final setup summary visibly mentions the gap.
			if !*jsonOutput {
				fmt.Println("[skip] Bridge daemon NOT installed (Python deps unavailable — see error above)")
				fmt.Println("       Re-run `agent-deck conductor setup <name>` after installing deps.")
			}
		} else {
			// Install daemon (platform-aware: launchd on macOS, systemd on Linux)
			daemonPath, err := session.InstallBridgeDaemon()
			if err != nil {
				fmt.Fprintf(os.Stderr, "Warning: failed to install bridge daemon: %v\n", err)
				condDir, _ := session.ConductorDir()
				fmt.Fprintf(os.Stderr, "Run manually: python3 %s/bridge.py\n", condDir)
			} else {
				plistPath = daemonPath
				if !*jsonOutput {
					fmt.Println("[ok] Bridge daemon loaded")
				}
			}
		}
	}

	// Step 8: Install transition notifier daemon (always-on status-driven notifications)
	var notifierDaemonPath string
	if daemonPath, err := session.InstallTransitionNotifierDaemon(); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: failed to install transition notifier daemon: %v\n", err)
		fmt.Fprintf(os.Stderr, "Tip: %s\n", session.TransitionNotifierDaemonHint())
	} else {
		notifierDaemonPath = daemonPath
		if !*jsonOutput {
			fmt.Println("[ok] Transition notifier daemon installed")
		}
	}

	// Output summary
	if *jsonOutput {
		data := map[string]any{
			"success":                 true,
			"agent":                   spec.Agent,
			"name":                    name,
			"profile":                 resolvedProfile,
			"session":                 sessionID,
			"existed":                 existed,
			"heartbeat":               heartbeatEnabled,
			"telegram":                telegramConfigured,
			"slack":                   slackConfigured,
			"discord":                 discordConfigured,
			"mattermost":              mattermostConfigured,
			"notifier_daemon_running": session.IsTransitionNotifierDaemonRunning(),
		}
		if plistPath != "" {
			data["daemon"] = plistPath
		}
		if notifierDaemonPath != "" {
			data["notifier_daemon"] = notifierDaemonPath
		}
		output, _ := json.MarshalIndent(data, "", "  ")
		fmt.Println(string(output))
		return
	}

	fmt.Println()
	fmt.Println("Conductor setup complete!")
	fmt.Println()
	fmt.Printf("  Name:      %s\n", name)
	fmt.Printf("  Agent:     %s\n", spec.Agent)
	fmt.Printf("  Profile:   %s\n", resolvedProfile)
	fmt.Printf("  Heartbeat: %v\n", heartbeatEnabled)
	if *description != "" {
		fmt.Printf("  Desc:      %s\n", *description)
	}
	fmt.Println()
	fmt.Println("Next steps:")
	if telegramConfigured || slackConfigured || discordConfigured || mattermostConfigured {
		condDir, _ := session.ConductorDir()
		fmt.Printf("  agent-deck -p %s session start %s\n", resolvedProfile, sessionTitle)
		fmt.Println()
		if telegramConfigured {
			fmt.Println("  Test from Telegram: send /status to your bot")
		}
		if slackConfigured {
			fmt.Println("  Test from Slack: post a message in the configured channel")
		}
		if discordConfigured {
			fmt.Println("  Test from Discord: post a message in the configured channel or use /ad-status")
		}
		if mattermostConfigured {
			fmt.Println("  Test from Mattermost: send !status to the bot (in its DM, or the configured channel)")
		}
		fmt.Printf("  View bridge logs:   tail -f %s/bridge.log\n", condDir)
	} else {
		fmt.Printf("  1. Start the conductor:  agent-deck -p %s session start %s\n", resolvedProfile, sessionTitle)
		fmt.Println("  2. Interact via the TUI: switch to the conductor session in the session list")
		fmt.Printf("  3. Or use the CLI:       agent-deck -p %s session send %s \"your message\"\n", resolvedProfile, sessionTitle)
		fmt.Println()
		fmt.Printf("  To add remote channels later: agent-deck -p %s conductor setup %s\n", resolvedProfile, name)
	}
}

// registerConductorSession finds the named conductor's session in instances
// (by stable name, then title, tolerating decoration; see
// session.FindConductorInstance) or creates it, syncing its tool/command to
// spec. Either way it stamps the stable conductor identity so settings keep
// resolving after the title is decorated or renamed. Returns the (possibly
// extended) slice, the conductor's instance, and whether it already existed.
func registerConductorSession(instances []*session.Instance, name string, spec session.ConductorAgentSpec) ([]*session.Instance, *session.Instance, bool) {
	if inst := session.FindConductorInstance(instances, name); inst != nil {
		inst.Tool = spec.Agent
		inst.Command = spec.DefaultCommand
		inst.IsConductor = true
		inst.ConductorName = name
		return instances, inst, true
	}
	dir, _ := session.ConductorNameDir(name)
	newInst := session.NewInstanceWithGroupAndTool(session.ConductorSessionTitle(name), dir, "conductor", spec.Agent)
	newInst.Command = spec.DefaultCommand
	newInst.IsConductor = true
	newInst.ConductorName = name
	return append(instances, newInst), newInst, false
}

// handleConductorTeardown stops conductors and optionally removes directories
func handleConductorTeardown(_ string, args []string) {
	fs := flag.NewFlagSet("conductor teardown", flag.ContinueOnError)
	removeAll := fs.Bool("remove", false, "Remove conductor directories and sessions")
	allConductors := fs.Bool("all", false, "Teardown all conductors")
	jsonOutput := fs.Bool("json", false, "Output as JSON")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck conductor teardown <name> [options]")
		fmt.Println("       agent-deck conductor teardown --all [options]")
		fmt.Println()
		fmt.Println("Stop a conductor session and optionally remove its directory.")
		fmt.Println()
		fmt.Println("Arguments:")
		fmt.Println("  <name>    Conductor name to tear down")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
	}

	// Extract positional arg before flags
	var name string
	var flagArgs []string
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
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
	exitUnlessDefaultDeck("conductor teardown")

	if !*allConductors && name == "" {
		fmt.Fprintln(os.Stderr, "Error: conductor name or --all is required")
		fmt.Fprintln(os.Stderr, "Usage: agent-deck conductor teardown <name> or --all")
		exitCLI(1)
	}

	// Auto-migrate before teardown so we can find legacy conductors
	runAutoMigration(*jsonOutput)

	// Determine which conductors to tear down
	var targets []session.ConductorMeta
	if *allConductors {
		var err error
		targets, err = session.ListConductors()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error listing conductors: %v\n", err)
			exitCLI(1)
		}
		if len(targets) == 0 {
			if *jsonOutput {
				fmt.Println(`{"success": true, "removed": 0}`)
			} else {
				fmt.Println("No conductors found.")
			}
			return
		}
	} else {
		meta, err := session.LoadConductorMeta(name)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: conductor %q not found: %v\n", name, err)
			exitCLI(1)
		}
		targets = []session.ConductorMeta{*meta}
	}

	// Step 1: Stop bridge daemon (only when tearing down all)
	if *allConductors {
		if session.IsBridgeDaemonRunning() {
			if !*jsonOutput {
				fmt.Println("Stopping bridge daemon...")
			}
			_ = session.UninstallBridgeDaemon()
			if !*jsonOutput {
				fmt.Println("[ok] Daemon stopped and removed")
			}
		}
		if session.OrdersDaemonInstalled() {
			if err := session.UninstallOrdersDaemon(); err != nil {
				fmt.Fprintf(os.Stderr, "Warning: standing-orders timer not removed: %v\n", err)
			} else if !*jsonOutput {
				fmt.Println("[ok] Standing-orders timer stopped and removed")
			}
		}
		if session.IsTransitionNotifierDaemonRunning() {
			if !*jsonOutput {
				fmt.Println("Stopping transition notifier daemon...")
			}
			_ = session.UninstallTransitionNotifierDaemon()
			if !*jsonOutput {
				fmt.Println("[ok] Transition notifier daemon stopped and removed")
			}
		}
	}

	// Step 2: Stop and optionally remove each conductor
	var removed []string
	for _, meta := range targets {
		sessionTitle := session.ConductorSessionTitle(meta.Name)
		if !*jsonOutput {
			fmt.Printf("Stopping conductor: %s (profile: %s)\n", meta.Name, meta.Profile)
		}

		// Stop the session. A conductor whose profile no longer exists has
		// no session to stop; never recreate the profile to look.
		storage, err := session.OpenStorage(meta.Profile, session.ExistingProfileOnly)
		if err == nil {
			instances, _, err := storage.LoadWithGroups()
			if err == nil {
				if inst := session.FindConductorInstance(instances, meta.Name); inst != nil {
					sessionTitle = inst.Title
					if inst.Exists() {
						if err := inst.KillAndWait(); err != nil {
							NewCLIOutput(*jsonOutput, false).Error(
								fmt.Sprintf("failed to stop conductor %s: %v", meta.Name, err), ErrCodeInvalidOperation)
							exitCLI(1)
							return
						}
					}
					if !*jsonOutput {
						fmt.Printf("  [ok] %s stopped\n", sessionTitle)
					}
				}
			}
		}

		// Remove heartbeat timer
		if err := session.UninstallHeartbeatDaemon(meta.Name); err != nil {
			fmt.Fprintf(os.Stderr, "Error disabling heartbeat for %s: %v\n", meta.Name, err)
			exitCLI(1)
		}

		// Optionally remove directory and session
		if *removeAll {
			if err := session.TeardownConductor(meta.Name); err != nil {
				if !*jsonOutput {
					fmt.Fprintf(os.Stderr, "  Warning: failed to remove dir for %s: %v\n", meta.Name, err)
				}
			} else if !*jsonOutput {
				fmt.Printf("  [ok] Removed directory for %s\n", meta.Name)
			}

			// Remove session from storage. #1550: SaveWithGroups is upsert-only
			// (saving a filtered list no longer drops the missing rows), so
			// removal goes through the targeted verify path (#909).
			if storage != nil {
				instances, groups, err := storage.LoadWithGroups()
				if err == nil {
					removedIDs := conductorRowIDsToRemove(instances, meta.Name)
					remove := make(map[string]bool, len(removedIDs))
					for _, id := range removedIDs {
						remove[id] = true
					}
					var filtered []*session.Instance
					for _, inst := range instances {
						if !remove[inst.ID] {
							filtered = append(filtered, inst)
						}
					}
					if len(removedIDs) > 0 {
						groupTree := session.NewGroupTreeWithGroups(filtered, groups)
						removeFailed := false
						for _, id := range removedIDs {
							if rmErr := storage.RemoveSessionAndVerify(id, filtered, groupTree); rmErr != nil {
								removeFailed = true
								if !*jsonOutput {
									fmt.Fprintf(os.Stderr, "  Warning: failed to remove session '%s' (%s) from %s: %v\n", sessionTitle, id, meta.Profile, rmErr)
								}
								continue
							}
							// Inbox / notify-state sweep and macapp.session.closed.
							session.CleanupRemovedSession(storage.Profile(), id)
						}
						if !removeFailed && !*jsonOutput {
							fmt.Printf("  [ok] Removed session '%s' from %s\n", sessionTitle, meta.Profile)
						}
					}
				}
			}
		}

		removed = append(removed, meta.Name)
	}

	// Clean up shared files if removing all
	if *allConductors && *removeAll {
		condDir, _ := session.ConductorDir()
		if condDir != "" {
			_ = os.Remove(filepath.Join(condDir, "bridge.py"))
			_ = os.Remove(filepath.Join(condDir, "bridge.log"))
			_ = os.Remove(filepath.Join(condDir, "CLAUDE.md"))
			_ = os.Remove(filepath.Join(condDir, "AGENTS.md"))
			_ = os.Remove(filepath.Join(condDir, "POLICY.md"))
			_ = os.Remove(filepath.Join(condDir, "LEARNINGS.md"))
			_ = os.Remove(condDir) // Remove dir if empty
		}
	}

	if *jsonOutput {
		output, _ := json.MarshalIndent(map[string]any{
			"success":  true,
			"removed":  *removeAll,
			"teardown": removed,
		}, "", "  ")
		fmt.Println(string(output))
		return
	}

	fmt.Println()
	fmt.Println("Teardown complete.")
	if !*removeAll {
		fmt.Println()
		fmt.Println("Conductor directories were kept. To remove them:")
		if *allConductors {
			fmt.Println("  agent-deck conductor teardown --all --remove")
		} else {
			fmt.Printf("  agent-deck conductor teardown %s --remove\n", name)
		}
	}
}

// conductorRowIDsToRemove returns the state.db rows `conductor teardown
// --remove` deletes for the named conductor: the session found by identity
// (session.FindConductorInstance — the same one teardown stopped, even when
// renamed or decorated) plus any other row still titled exactly
// conductor-<name> that is not stamped as a different conductor (the
// historical behavior, which also swept up duplicates).
func conductorRowIDsToRemove(instances []*session.Instance, name string) []string {
	var ids []string
	found := session.FindConductorInstance(instances, name)
	if found != nil {
		ids = append(ids, found.ID)
	}
	title := session.ConductorSessionTitle(name)
	for _, inst := range instances {
		if inst == nil || inst == found || inst.Title != title {
			continue
		}
		if stored := inst.ConductorName; inst.IsConductor && stored != "" && stored != name {
			continue
		}
		ids = append(ids, inst.ID)
	}
	return ids
}

// handleConductorStatus shows conductor health
func handleConductorStatus(_ string, args []string) {
	fs := flag.NewFlagSet("conductor status", flag.ContinueOnError)
	jsonOutput := fs.Bool("json", false, "Output as JSON")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck conductor status [name] [options]")
		fmt.Println()
		fmt.Println("Show conductor health status. If name is given, show that conductor only.")
		fmt.Println("Otherwise show all conductors.")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
	}

	// Extract positional arg before flags
	var name string
	var flagArgs []string
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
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

	// Auto-migrate before status check so stale heartbeat scripts self-heal even
	// when conductors are globally disabled in config.
	runAutoMigration(*jsonOutput)
	printConductorSplitBrainWarning(*jsonOutput)

	// Enabled-state is derived from conductor presence (#1361), not a config
	// flag. When no conductors exist, report disabled exactly as before so the
	// generated heartbeat.sh (which greps for `"enabled".*true`) and any other
	// consumers keep the same byte-stable contract.
	if !session.ConductorSystemActive() {
		if *jsonOutput {
			fmt.Println(`{"enabled": false}`)
		} else {
			fmt.Println("Conductor is not enabled.")
			fmt.Println("Run 'agent-deck conductor setup <name>' to configure it.")
		}
		return
	}

	// Get conductors to display
	var conductors []session.ConductorMeta
	if name != "" {
		meta, err := session.LoadConductorMeta(name)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: conductor %q not found: %v\n", name, err)
			exitCLI(1)
		}
		conductors = []session.ConductorMeta{*meta}
	} else {
		var err error
		conductors, err = session.ListConductors()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error listing conductors: %v\n", err)
			exitCLI(1)
		}
	}

	type conductorStatus struct {
		Name                 string `json:"name"`
		Agent                string `json:"agent"`
		Profile              string `json:"profile"`
		DirExists            bool   `json:"dir_exists"`
		SessionID            string `json:"session_id,omitempty"`
		SessionDone          bool   `json:"session_registered"`
		Running              bool   `json:"running"`
		Heartbeat            bool   `json:"heartbeat"`
		Description          string `json:"description,omitempty"`
		LastActivityAt       string `json:"last_activity_at,omitempty"`
		HeartbeatIdleMinutes int    `json:"heartbeat_idle_minutes"`
		// SessionTitle and TitleMismatch surface a conductor whose session
		// title no longer names it (renamed); settings still resolve by the
		// stored conductor name.
		SessionTitle  string `json:"session_title,omitempty"`
		TitleMismatch bool   `json:"title_mismatch,omitempty"`
		// ChannelWarnings names channel plugins with no state (no token),
		// e.g. after an account switch.
		ChannelWarnings []string `json:"channel_warnings,omitempty"`
		// DuplicateSessionIDs lists every session resolving as this
		// conductor when there is more than one (two bot owners).
		DuplicateSessionIDs []string `json:"duplicate_session_ids,omitempty"`
		// ProfileMissing reports a conductor whose profile has no store.
		ProfileMissing bool `json:"profile_missing,omitempty"`
	}
	var statuses []conductorStatus

	for _, meta := range conductors {
		cs := conductorStatus{
			Name:                 meta.Name,
			Agent:                meta.GetAgent(),
			Profile:              meta.Profile,
			DirExists:            session.IsConductorSetup(meta.Name),
			Heartbeat:            meta.HeartbeatEnabled,
			Description:          meta.Description,
			HeartbeatIdleMinutes: meta.GetHeartbeatIdleMinutes(),
		}

		// Get last activity time across managed sessions (excludes conductor window).
		// Zero time means no data — omit rather than emit a spurious ancient timestamp.
		if lastActivity, err := session.GetConductorLastActivity(meta.Name, meta.Profile); err == nil && !lastActivity.IsZero() {
			cs.LastActivityAt = lastActivity.UTC().Format("2006-01-02T15:04:05Z07:00")
		}

		// Check session. The metadata may name a profile that was deleted:
		// report it, never recreate it.
		storage, err := session.OpenStorage(meta.Profile, session.ExistingProfileOnly)
		cs.ProfileMissing = errors.Is(err, session.ErrUnknownProfile)
		if err == nil {
			instances, _, err := storage.LoadWithGroups()
			if err == nil {
				// Warm tmux + hook caches before UpdateStatus so we match
				// what the TUI and /api/menu show (issue #610).
				session.RefreshInstancesForCLIStatus(instances)
				if inst := session.FindConductorInstance(instances, meta.Name); inst != nil {
					cs.SessionID = inst.ID
					cs.SessionDone = true
					cs.SessionTitle = inst.Title
					_, cs.TitleMismatch = inst.ConductorTitleDrift()
					cs.ChannelWarnings = inst.ChannelStateWarnings()
					if ids := session.ConductorSessionIDs(instances, meta.Name); len(ids) > 1 {
						cs.DuplicateSessionIDs = ids
					}
					_ = inst.UpdateStatus()
					cs.Running = conductorSessionRunning(inst)
				}
			}
		}

		statuses = append(statuses, cs)
	}

	// Check bridge daemon
	daemonRunning := session.IsBridgeDaemonRunning()
	notifierRunning := session.IsTransitionNotifierDaemonRunning()

	if *jsonOutput {
		output, _ := json.MarshalIndent(map[string]any{
			"enabled":                 true,
			"conductors":              statuses,
			"daemon_running":          daemonRunning,
			"notifier_daemon_running": notifierRunning,
		}, "", "  ")
		fmt.Println(string(output))
		return
	}

	// Human-readable output
	fmt.Println("Conductor Status")
	fmt.Println("================")
	fmt.Println()

	if daemonRunning {
		fmt.Println("Bridge daemon: RUNNING")
	} else {
		fmt.Println("Bridge daemon: STOPPED")
	}
	if notifierRunning {
		fmt.Println("Notifier daemon: RUNNING")
	} else {
		fmt.Println("Notifier daemon: STOPPED")
	}
	fmt.Println()

	if len(statuses) == 0 {
		fmt.Println("  No conductors configured.")
		fmt.Println("  Run 'agent-deck conductor setup <name>' to create one.")
	}

	for _, cs := range statuses {
		var statusIcon, statusText string

		switch {
		case cs.ProfileMissing:
			statusIcon = "!"
			statusText = "profile missing"
		case !cs.DirExists:
			statusIcon = "!"
			statusText = "not setup"
		case !cs.SessionDone:
			statusIcon = "!"
			statusText = "no session"
		case cs.Running:
			statusIcon = "●"
			statusText = "running"
		default:
			statusIcon = "○"
			statusText = "stopped"
		}

		hb := "on"
		if !cs.Heartbeat {
			hb = "off"
		}

		desc := ""
		if cs.Description != "" {
			desc = fmt.Sprintf("  %q", cs.Description)
		}

		fmt.Printf("  %s %s [%s] agent:%s heartbeat:%s  (%s)%s\n", statusIcon, cs.Name, cs.Profile, cs.Agent, hb, statusText, desc)
		if cs.TitleMismatch {
			fmt.Printf("    warning: session title %q no longer matches conductor %q (settings still resolve by the stored name)\n", cs.SessionTitle, cs.Name)
		}
		if len(cs.DuplicateSessionIDs) > 1 {
			fmt.Printf("    ⚠ WARNING: %d sessions resolve as conductor %q (%s); run only one, or two pollers share the bot\n", len(cs.DuplicateSessionIDs), cs.Name, strings.Join(cs.DuplicateSessionIDs, ", "))
		}
		for _, w := range cs.ChannelWarnings {
			fmt.Printf("    ⚠ WARNING: %s\n", w)
		}
	}
	fmt.Println()

	// Hints
	if !daemonRunning {
		fmt.Printf("Tip: %s\n", session.BridgeDaemonHint())
	}
	if !notifierRunning {
		fmt.Printf("Tip: %s\n", session.TransitionNotifierDaemonHint())
	}
}

// handleConductorList lists all conductors
// conductorSessionRunning reports whether the conductor's session is really
// up: a live status AND an existing tmux pane. A conductor that was only set
// up is stored as idle with no pane, and must read as stopped, not running.
func conductorSessionRunning(inst *session.Instance) bool {
	switch inst.Status {
	case session.StatusRunning, session.StatusWaiting, session.StatusIdle:
		return inst.Exists()
	}
	return false
}

func handleConductorList(profile string, args []string) {
	fs := flag.NewFlagSet("conductor list", flag.ContinueOnError)
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	filterProfile := fs.String("profile", "", "Filter by profile")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck conductor list [options]")
		fmt.Println()
		fmt.Println("List all configured conductors.")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
	}

	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}

	// Auto-migrate
	runAutoMigration(*jsonOutput)
	printConductorSplitBrainWarning(*jsonOutput)

	var conductors []session.ConductorMeta
	var err error

	targetProfile := *filterProfile

	if targetProfile != "" {
		conductors, err = session.ListConductorsForProfile(targetProfile)
	} else {
		conductors, err = session.ListConductors()
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error listing conductors: %v\n", err)
		exitCLI(1)
	}

	if *jsonOutput {
		output, _ := json.MarshalIndent(map[string]any{
			"conductors": conductors,
		}, "", "  ")
		fmt.Println(string(output))
		return
	}

	if len(conductors) == 0 {
		fmt.Println("No conductors configured.")
		fmt.Println("Run 'agent-deck conductor setup <name>' to create one.")
		return
	}

	fmt.Println("Conductors:")
	fmt.Println()

	for _, meta := range conductors {
		// Check session status
		var statusText string
		storage, err := session.OpenStorage(meta.Profile, session.ExistingProfileOnly)
		if errors.Is(err, session.ErrUnknownProfile) {
			statusText = "profile missing"
		}
		if err == nil {
			instances, _, err := storage.LoadWithGroups()
			if err == nil {
				// Warm tmux + hook caches before UpdateStatus so conductor
				// list matches the TUI and /api/menu view (issue #610).
				session.RefreshInstancesForCLIStatus(instances)
				if inst := session.FindConductorInstance(instances, meta.Name); inst != nil {
					_ = inst.UpdateStatus()
					if conductorSessionRunning(inst) {
						statusText = "running"
					} else {
						statusText = "stopped"
					}
				} else {
					statusText = "no session"
				}
			}
		}

		hb := "on"
		if !meta.HeartbeatEnabled {
			hb = "off"
		}

		desc := ""
		if meta.Description != "" {
			desc = fmt.Sprintf("  %q", meta.Description)
		}

		fmt.Printf("  %-12s [%s]  agent:%-6s heartbeat:%-3s  %-10s%s\n", meta.Name, meta.Profile, meta.GetAgent(), hb, statusText, desc)
	}
	fmt.Println()
}

// pipFailureKind classifies why a `pip install` invocation failed, so
// installPythonDeps() can emit an actionable error rather than the historical
// single-line stderr note that silently masked the PEP 668 case.
type pipFailureKind string

const (
	pipFailureNone   pipFailureKind = ""
	pipFailurePEP668 pipFailureKind = "pep668"
	pipFailureOther  pipFailureKind = "other"
)

// classifyPipFailure inspects captured pip stderr and returns the failure
// kind. Empty stderr maps to pipFailureNone (pip succeeded or wasn't run).
// The canonical PEP 668 marker is the literal phrase
// `externally-managed-environment`, emitted by pip on any interpreter whose
// stdlib ships an EXTERNALLY-MANAGED marker file (Homebrew, Debian/Ubuntu
// system Python).
func classifyPipFailure(stderr string) pipFailureKind {
	if stderr == "" {
		return pipFailureNone
	}
	if strings.Contains(stderr, "externally-managed-environment") {
		return pipFailurePEP668
	}
	return pipFailureOther
}

// pipFailureDiagnostic carries everything the formatter needs to render an
// actionable error block. Kept as a plain struct (no methods, no constructor)
// so tests can build instances directly.
type pipFailureDiagnostic struct {
	Kind            pipFailureKind
	InterpreterPath string   // sys.executable; empty if probing failed
	InterpreterVer  string   // sys.version.split()[0]; empty if probing failed
	Packages        []string // packages pip was asked to install
	HasMise         bool     // mise binary on PATH at install time
	RawStderr       string   // captured stderr from the failing pip call
	VenvDir         string   // conductor venv path findPython3 prefers (session.ConductorVenvDir)
}

// formatPipFailureMessage renders the user-facing error block. The PEP 668
// path lists three remediation options and labels exactly ONE as
// "recommended" — mise when available on PATH, otherwise the venv option.
// The Other path surfaces the raw pip stderr and a manual install command,
// without speculating on the cause.
func formatPipFailureMessage(d pipFailureDiagnostic) string {
	pkgs := strings.Join(d.Packages, " ")

	// Never print a venv path the resolver would not look at. Falling back to
	// the resolver keeps the message correct even when the caller forgot to
	// populate the field.
	venvDir := d.VenvDir
	if venvDir == "" {
		venvDir = session.ConductorVenvDir()
	}
	venvCommandDir := shellescape.Quote(venvDir)
	if venvDir == "" {
		venvCommandDir = `"$HOME"/.agent-deck/conductor/venv`
	}

	if d.Kind != pipFailurePEP668 {
		var b strings.Builder
		b.WriteString("⚠  Python dependencies install failed.\n\n")
		if d.RawStderr != "" {
			b.WriteString("   pip stderr:\n")
			for _, line := range strings.Split(strings.TrimRight(d.RawStderr, "\n"), "\n") {
				b.WriteString("     ")
				b.WriteString(line)
				b.WriteString("\n")
			}
			b.WriteString("\n")
		}
		b.WriteString("   Re-run `agent-deck conductor setup <name>`, or install manually:\n")
		fmt.Fprintf(&b, "     pip3 install %s\n", pkgs)
		return b.String()
	}

	pyDisplay := d.InterpreterPath
	if d.InterpreterVer != "" {
		pyDisplay = fmt.Sprintf("%s (%s)", d.InterpreterPath, d.InterpreterVer)
	}

	// Exactly one option carries the "recommended" label. mise wins when
	// detected; venv is the fallback recommendation otherwise.
	miseHeader := "1. Use a version-manager Python:"
	venvHeader := "2. Install into a dedicated venv (most isolated):"
	if d.HasMise {
		miseHeader = "1. Use a version-manager Python (recommended — mise detected on PATH):"
	} else {
		venvHeader = "2. Install into a dedicated venv (recommended — most isolated):"
	}

	var b strings.Builder
	b.WriteString("✗ Python dependencies could NOT be installed automatically.\n\n")
	b.WriteString("  Reason:  PEP 668 — externally-managed-environment\n")
	fmt.Fprintf(&b, "  Python:  %s\n", pyDisplay)
	fmt.Fprintf(&b, "  Needed:  %s\n\n", strings.Join(d.Packages, ", "))
	b.WriteString("  This Python interpreter is marked \"externally managed\" (common with\n")
	b.WriteString("  Homebrew and Debian/Ubuntu system Python), so `pip install --user`\n")
	b.WriteString("  is blocked by policy. The Telegram bridge cannot start until this\n")
	b.WriteString("  is resolved, so the launchd daemon was NOT installed.\n\n")
	b.WriteString("  Pick ONE of these and re-run `agent-deck conductor setup <name>`:\n\n")
	fmt.Fprintf(&b, "    %s\n", miseHeader)
	b.WriteString("         mise use -g python@<VERSION> && mise install\n")
	b.WriteString("         # <VERSION> is any Python 3.11+ — e.g. 3.12 or 3.13.\n")
	b.WriteString("         # agent-deck does not pin a specific version.\n\n")
	fmt.Fprintf(&b, "    %s\n", venvHeader)
	fmt.Fprintf(&b, "         python3 -m venv %s\n", venvCommandDir)
	fmt.Fprintf(&b, "         %s/bin/pip install %s\n", venvCommandDir, pkgs)
	b.WriteString("         # agent-deck prefers this interpreter automatically once it\n")
	b.WriteString("         # exists — no plist or unit file to edit by hand.\n\n")
	b.WriteString("    3. Override the policy (works, but the policy exists for a reason):\n")
	fmt.Fprintf(&b, "         python3 -m pip install --user --break-system-packages %s\n\n", pkgs)
	b.WriteString("  After fixing, verify with:  agent-deck conductor status\n")
	b.WriteString("  If the bridge still won't start: tail ~/.agent-deck/conductor/bridge.log\n")
	return b.String()
}

// bridgePythonPins is the one exact version setup installs for each bridge
// dependency on Python 3.10 and newer, so a new upstream release never reaches
// a bridge untested. The automatic install and every printed manual-install
// command use it. The versions install together (aiogram and discord.py both
// depend on aiohttp) and ship wheels for current Pythons, including 3.14.
var bridgePythonPins = map[string]string{
	"toml":       "0.10.2",
	"aiogram":    "3.31.0",
	"slack-bolt": "1.30.0",
	"slack-sdk":  "3.45.0",
	"aiohttp":    "3.14.4",
	"discord.py": "2.7.1",
}

// bridgePythonPinsLegacy is the same table for Python 3.8 and 3.9: only
// aiogram and aiohttp differ, since their current releases need 3.10.
var bridgePythonPinsLegacy = map[string]string{
	"toml":       "0.10.2",
	"aiogram":    "3.13.1",
	"slack-bolt": "1.30.0",
	"slack-sdk":  "3.45.0",
	"aiohttp":    "3.10.11",
	"discord.py": "2.7.1",
}

// pinBridgePackages returns name==version for each named package, from the
// table that fits pyVersion (sys.version, e.g. "3.12.4"). An unknown version
// gets the current table.
func pinBridgePackages(names []string, pyVersion string) []string {
	pins := bridgePythonPins
	if pyVersion == "3.8" || pyVersion == "3.9" ||
		strings.HasPrefix(pyVersion, "3.8.") || strings.HasPrefix(pyVersion, "3.9.") {
		pins = bridgePythonPinsLegacy
	}
	pinned := make([]string, 0, len(names))
	for _, name := range names {
		pinned = append(pinned, name+"=="+pins[name])
	}
	return pinned
}

// bridgeImportProbes lists, per Python distribution, the imports the bridge
// makes. Root modules alone are not enough: aiogram 2.x and discord.py 1.x
// import fine but lack the APIs conductor_bridge.py needs, so a root-only
// probe would skip the pinned install and leave the bridge disabled at
// startup. Keep each entry in sync with conductor_bridge.py's guarded imports.
var bridgeImportProbes = map[string]string{
	"toml":       "import toml",
	"aiogram":    "from aiogram import Bot, Dispatcher, types; from aiogram.filters import Command, CommandStart; from aiogram.client.session.aiohttp import AiohttpSession",
	"slack-bolt": "from slack_bolt.async_app import AsyncApp; from slack_bolt.adapter.socket_mode.async_handler import AsyncSocketModeHandler; from slack_bolt.authorization import AuthorizeResult",
	"slack-sdk":  "from slack_sdk.web.async_client import AsyncWebClient",
	"aiohttp":    "import aiohttp",
	"discord.py": "import discord; from discord import app_commands",
}

// bridgeImportProbe returns the import statement that proves pkg is usable by
// the bridge. A distribution without an entry falls back to importing its
// root module under the same name.
func bridgeImportProbe(pkg string) string {
	if probe, ok := bridgeImportProbes[pkg]; ok {
		return probe
	}
	return "import " + pkg
}

// installPythonDeps checks for the bridge's Python dependencies and installs
// them only if needed.
// Returns true on success. On failure it prints a formatted, actionable error
// (PEP 668 gets a special-cased remediation block listing three fix options;
// other failures pass the raw pip stderr through) and returns false so the
// caller can skip the bridge daemon install rather than letting it crash-loop
// invisibly.
func installPythonDeps() bool {
	config, err := session.LoadUserConfig()
	packages := []string{"toml"}

	if err == nil && config != nil {
		if config.Conductor.Telegram.Token != "" {
			packages = append(packages, "aiogram")
		}
		if config.Conductor.Slack.BotToken != "" {
			packages = append(packages, "slack-bolt", "slack-sdk", "aiohttp")
		}
		if config.Conductor.Discord.BotToken != "" {
			packages = append(packages, "discord.py")
		}
		if config.Conductor.Mattermost.BotToken != "" && !slices.Contains(packages, "aiohttp") {
			packages = append(packages, "aiohttp")
		}
	}

	// Fallback: if no specific integration detected, install all
	if len(packages) == 1 {
		packages = append(packages, "aiogram", "slack-bolt", "slack-sdk", "aiohttp", "discord.py")
	}
	// Resolve the interpreter the generated daemon unit will actually run
	// (session.FindPython3 prefers the conductor venv).
	python := session.FindPython3()
	if python == "" {
		python = "python3"
	}

	imports := make([]string, 0, len(packages))
	for _, pkg := range packages {
		imports = append(imports, bridgeImportProbe(pkg))
	}
	// Avoid importing from the caller's working directory, which Python -c
	// adds to sys.path but the bridge daemon does not use.
	probe := "import sys; sys.path[:] = [path for path in sys.path if path]; " + strings.Join(imports, "; ")
	if err := exec.Command(python, "-c", probe).Run(); err == nil {
		return true
	}

	_, pyVersion := probePythonInterpreter(python)
	packages = pinBridgePackages(packages, pyVersion)

	// Try with --user first; fall back to no --user (venvs, containers).
	// Capture stderr on the second attempt for the remediation message.
	args := append([]string{"-m", "pip", "install", "--quiet", "--user"}, packages...)
	if err := exec.Command(python, args...).Run(); err == nil {
		return true
	}
	var stderrBuf bytes.Buffer
	args = append([]string{"-m", "pip", "install"}, packages...)
	cmd := exec.Command(python, args...)
	cmd.Stderr = &stderrBuf
	if err := cmd.Run(); err == nil {
		return true
	}

	diag := pipFailureDiagnostic{
		Kind:      classifyPipFailure(stderrBuf.String()),
		Packages:  packages,
		RawStderr: stderrBuf.String(),
	}
	diag.InterpreterPath, diag.InterpreterVer = probePythonInterpreter(python)
	diag.VenvDir = session.ConductorVenvDir()
	if _, err := exec.LookPath("mise"); err == nil {
		diag.HasMise = true
	}

	if diag.Kind == pipFailureNone {
		// Pip exited non-zero but emitted nothing on stderr — treat as Other
		// so the user at least sees the install command.
		diag.Kind = pipFailureOther
	}
	fmt.Fprint(os.Stderr, formatPipFailureMessage(diag))
	return false
}

// probePythonInterpreter returns (path, version) by asking python3 to print
// sys.executable and sys.version. Empty strings on any probe failure — the
// formatter renders gracefully without them.
func probePythonInterpreter(python string) (path, version string) {
	if python == "" {
		python = "python3"
	}
	out, err := exec.Command(python, "-c",
		"import sys; print(sys.executable); print(sys.version.split()[0])").Output()
	if err != nil {
		return "", ""
	}
	lines := strings.SplitN(strings.TrimSpace(string(out)), "\n", 2)
	if len(lines) >= 1 {
		path = strings.TrimSpace(lines[0])
	}
	if len(lines) >= 2 {
		version = strings.TrimSpace(lines[1])
	}
	return path, version
}

// printConductorHelp prints the conductor subcommand help
func printConductorHelp() {
	fmt.Println("Usage: agent-deck [-p profile] conductor <command>")
	fmt.Println()
	fmt.Println("Manage named conductor sessions for meta-agent orchestration.")
	fmt.Println("Multiple conductors can exist per profile.")
	fmt.Println()
	fmt.Println("Commands:")
	fmt.Println("  setup <name>     Set up a named conductor")
	fmt.Println("  teardown <name>  Stop and optionally remove a conductor (or --all)")
	fmt.Println("  status [name]    Show conductor health (all or specific)")
	fmt.Println("  list             List all configured conductors")
	fmt.Println("  move <name>      Move a conductor to another profile (--to-profile)")
	fmt.Println("  migrate-dir <path>  Relocate the conductor base dir (move homes + reconcile daemons)")
	fmt.Println("  heartbeat-tick <name>  Print the delta-only heartbeat message (empty when nothing changed)")
	fmt.Println("  notify --tier urgent|info \"<text>\"  Queue a message for the human (bridge forwards urgent now, info as a digest)")
	fmt.Println("  outbox [--json] [--ack <id>...]       List or ack the items queued for the human")
	fmt.Println("  tier-filter --json < reply             Apply the human tier rules to a conductor reply")
	fmt.Println("  help             Show this help")
	fmt.Println()
	fmt.Println("Examples:")
	fmt.Println("  agent-deck -p work conductor setup ryan --description \"Ryan project\"")
	fmt.Println("  agent-deck -p work conductor setup review --agent codex --description \"Codex reviewer\"")
	fmt.Println("  agent-deck -p work conductor setup infra --no-heartbeat")
	fmt.Println("  agent-deck conductor list")
	fmt.Println("  agent-deck conductor status")
	fmt.Println("  agent-deck conductor teardown infra --remove")
	fmt.Println("  agent-deck conductor teardown --all --remove")
	fmt.Println("  agent-deck conductor move ryan --to-profile march")
	fmt.Println("  agent-deck conductor migrate-dir ~/vault/conductors          # dry-run plan")
	fmt.Println("  agent-deck conductor migrate-dir ~/vault/conductors --apply  # perform")
}

// printConductorSplitBrainWarning prints a one-line warning when [conductor].dir
// resolves to an empty base while the default base still holds conductor homes
// — the declarative-flip split-brain. Detection-only; suppressed in JSON mode.
func printConductorSplitBrainWarning(jsonOutput bool) {
	if jsonOutput {
		return
	}
	if msg, ok := session.DetectConductorDirSplitBrain(); ok {
		fmt.Fprintf(os.Stderr, "⚠  %s\n", msg)
	}
}

// bridgeDaemonInstalled reports whether a conductor bridge daemon is currently
// installed (launchd plist or systemd unit present on disk).
func bridgeDaemonInstalled() bool {
	if p, err := session.LaunchdPlistPath(); err == nil {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	if p, err := session.SystemdBridgeServicePath(); err == nil {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

// handleConductorMigrateDir relocates the conductor base directory as one
// explicit transaction: move/merge homes old→new, set [conductor].dir, and
// reconcile path-baked artifacts (heartbeat scripts + daemons, bridge daemon)
// so launchd/systemd invoke the new paths. Defaults to a dry-run; --apply
// performs the move. This is the deliberate, destructive path the declarative
// [conductor].dir override intentionally avoids.
func handleConductorMigrateDir(_ string, args []string) {
	fs := flag.NewFlagSet("conductor migrate-dir", flag.ContinueOnError)
	apply := fs.Bool("apply", false, "Perform the relocation (default is a dry-run that changes nothing)")
	force := fs.Bool("force", false, "Merge into an existing destination per-file (destination wins on conflicts) instead of skipping")
	from := fs.String("from", "", "Override the auto-detected source base directory")
	jsonOutput := fs.Bool("json", false, "Output as JSON")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck conductor migrate-dir <new-path> [options]")
		fmt.Println()
		fmt.Println("Relocate the conductor base directory: move conductor homes to <new-path>,")
		fmt.Println("set [conductor].dir, and reconcile path-baked heartbeat scripts/daemons and")
		fmt.Println("the bridge daemon so the OS service managers invoke the new paths.")
		fmt.Println()
		fmt.Println("Runs as a DRY-RUN unless --apply is given.")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
	}

	// Extract positional new-path before flags (mirrors status).
	var target string
	var flagArgs []string
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			flagArgs = append(flagArgs, arg)
		} else if target == "" {
			target = arg
		} else {
			flagArgs = append(flagArgs, arg)
		}
	}
	if err := parseCLIFlags(fs, normalizeArgs(fs, flagArgs)); err != nil {
		exitCLI(1)
	}
	exitUnlessDefaultDeck("conductor migrate-dir")
	if strings.TrimSpace(target) == "" {
		fmt.Fprintln(os.Stderr, "Error: migrate-dir requires a target path")
		fmt.Fprintln(os.Stderr)
		fs.Usage()
		exitCLI(1)
	}

	res, err := session.MigrateConductorDir(session.ConductorDirMigrateOptions{
		Target: target,
		From:   *from,
		Apply:  *apply,
		Force:  *force,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: migrate-dir failed: %v\n", err)
		exitCLI(1)
	}

	// Daemon reconcile (apply only, and only when the migration actually
	// committed — a refused migration mutated nothing, so there is nothing to
	// reload). This is the one place the launchctl/systemctl reload belongs — an
	// explicit user command, not routine list/status. Each installer is
	// idempotent (unload/write/load).
	var reloadedHeartbeats []string
	bridgeReloaded := false
	if *apply && !res.Refused {
		globalInterval := 0
		if cfg, cerr := session.LoadUserConfig(); cerr == nil {
			globalInterval = cfg.Conductor.GetHeartbeatInterval()
		}
		for _, name := range res.Conductors {
			meta, merr := session.LoadConductorMeta(name)
			if merr != nil || !meta.HeartbeatEnabled {
				continue
			}
			interval := meta.HeartbeatInterval
			if interval <= 0 {
				interval = globalInterval
			}
			if interval <= 0 {
				continue
			}
			if derr := session.InstallHeartbeatDaemon(name, meta.Profile, interval); derr != nil {
				fmt.Fprintf(os.Stderr, "Warning: failed to reload heartbeat daemon for %s: %v\n", name, derr)
				continue
			}
			reloadedHeartbeats = append(reloadedHeartbeats, name)
		}
		// Reload the bridge daemon only if one is already installed.
		if bridgeDaemonInstalled() {
			if _, derr := session.InstallBridgeDaemon(); derr != nil {
				fmt.Fprintf(os.Stderr, "Warning: failed to reload bridge daemon: %v\n", derr)
			} else {
				bridgeReloaded = true
			}
		}
	}

	if *jsonOutput {
		out := map[string]any{
			"dry_run":                 res.DryRun,
			"source":                  res.Source,
			"target":                  res.Target,
			"config_written":          res.ConfigWritten,
			"bridge_reinstalled":      res.BridgeReinstalled,
			"conductors":              res.Conductors,
			"actions":                 res.Actions,
			"refused":                 res.Refused,
			"blockers":                res.Blockers,
			"source_removal_warnings": res.SourceRemovalWarnings,
			"heartbeats_reloaded":     reloadedHeartbeats,
			"bridge_reloaded":         bridgeReloaded,
		}
		b, _ := json.MarshalIndent(out, "", "  ")
		fmt.Println(string(b))
		// An apply that refused to mutate is a failure for scripting purposes.
		if *apply && res.Refused {
			exitCLI(1)
		}
		return
	}

	printMigrateDirSummary(res, reloadedHeartbeats, bridgeReloaded)

	// An apply that refused to mutate exits non-zero so the operator (or a
	// script) sees it did NOT relocate anything.
	if *apply && res.Refused {
		exitCLI(1)
	}
}

// printMigrateDirSummary renders a human-readable migrate-dir result.
func printMigrateDirSummary(res *session.ConductorDirMigrateResult, reloadedHeartbeats []string, bridgeReloaded bool) {
	switch {
	case res.DryRun:
		fmt.Println("DRY-RUN — no changes made. Re-run with --apply to perform the relocation.")
	case res.Refused:
		fmt.Println("REFUSED — nothing was moved and [conductor].dir was NOT changed.")
	default:
		fmt.Println("Conductor dir relocation complete.")
	}
	fmt.Println()
	fmt.Printf("  Source: %s\n", res.Source)
	fmt.Printf("  Target: %s\n", res.Target)
	fmt.Println()

	anySkipped := false
	anyReject := false
	if len(res.Actions) == 0 {
		fmt.Println("  (nothing to move — source and target match or source is empty)")
	} else {
		var moved, merged, skipped, rejected, transient int
		for _, a := range res.Actions {
			label := a.Name
			if a.IsHome {
				label += " (conductor)"
			}
			switch a.Action {
			case "move":
				moved++
				fmt.Printf("  [move]   %s\n", label)
			case "merge":
				merged++
				note := ""
				if a.Conflict {
					note = " — existing destination files preserved"
				}
				fmt.Printf("  [merge]  %s%s\n", label, note)
			case "skip-exists":
				skipped++
				anySkipped = true
				fmt.Printf("  [skip]   %s — destination exists (use --force to merge)\n", label)
			case "reject-conflict":
				rejected++
				anyReject = true
				fmt.Printf("  [reject] %s — %s\n", label, a.Reason)
			case "skip-transient":
				transient++
			}
		}
		fmt.Println()
		fmt.Printf("  Summary: %d moved, %d merged, %d skipped, %d rejected, %d transient ignored\n",
			moved, merged, skipped, rejected, transient)
	}

	// Blockers explain why an apply refused (or why a dry-run would refuse).
	if len(res.Blockers) > 0 {
		fmt.Println()
		fmt.Println("  Blockers (the migration cannot proceed until these are resolved):")
		for _, b := range res.Blockers {
			fmt.Printf("    - %s\n", b)
		}
	}

	if !res.DryRun && !res.Refused {
		fmt.Println()
		if res.ConfigWritten {
			fmt.Println("  [ok] [conductor].dir written to config.toml")
		}
		if res.BridgeReinstalled {
			fmt.Println("  [ok] bridge.py reinstalled at new base")
		}
		if len(reloadedHeartbeats) > 0 {
			fmt.Printf("  [ok] heartbeat daemons reloaded: %s\n", strings.Join(reloadedHeartbeats, ", "))
		}
		if bridgeReloaded {
			fmt.Println("  [ok] bridge daemon reloaded")
		}
		if len(res.SourceRemovalWarnings) > 0 {
			fmt.Println()
			fmt.Println("  Warning: config committed and durable records are at the target, but some")
			fmt.Println("  sources could not be removed (harmless duplicates at the old base):")
			for _, w := range res.SourceRemovalWarnings {
				fmt.Printf("    - %s\n", w)
			}
		}
	}

	if res.DryRun && (anySkipped || anyReject) {
		fmt.Println()
		if anySkipped && !anyReject {
			fmt.Println("  Note: some destinations already exist; re-run with --apply --force to merge them.")
		} else {
			fmt.Println("  Note: this plan would be REFUSED as-is — resolve the blockers above first.")
		}
	}
}

// handleConductorMove migrates a conductor (session row + all child sessions
// + meta.json) to another profile (issue #928).
func handleConductorMove(sourceProfile string, args []string) {
	fs := flag.NewFlagSet("conductor move", flag.ContinueOnError)
	toProfile := fs.String("to-profile", "", "Target profile (required)")
	force := fs.Bool("force", false, "Migrate even if the conductor or a worker is running")
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	quiet := fs.Bool("quiet", false, "Minimal output")
	quietShort := fs.Bool("q", false, "Minimal output (short)")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck conductor move <name> --to-profile <profile> [--force]")
		fmt.Println()
		fmt.Println("Migrate a conductor session and all its worker sessions to another")
		fmt.Println("profile's DB, and update ~/.agent-deck/conductor/<name>/meta.json in lockstep.")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
	}

	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}

	out := NewCLIOutput(*jsonOutput, *quiet || *quietShort)

	if fs.NArg() < 1 {
		out.Error("conductor move requires <name>", ErrCodeInvalidOperation)
		fs.Usage()
		exitCLI(1)
	}
	if *toProfile == "" {
		out.Error("--to-profile is required", ErrCodeInvalidOperation)
		fs.Usage()
		exitCLI(1)
	}

	name := fs.Arg(0)
	result, err := session.MigrateConductorToProfile(
		name, sourceProfile, *toProfile,
		session.ProfileMigrateOptions{Force: *force},
	)
	if err != nil {
		exitCode := ErrCodeInvalidOperation
		hint := ""
		switch {
		case errors.Is(err, session.ErrProfileMissing):
			exitCode = ErrCodeNotFound
		case errors.Is(err, session.ErrSessionRunning):
			hint = " (stop the conductor/workers first, or re-run with --force)"
		}
		out.Error(fmt.Sprintf("%v%s", err, hint), exitCode)
		exitCLI(1)
	}

	out.Success(
		fmt.Sprintf("Migrated conductor %q: profile %s → %s (%d sessions)",
			name, sourceProfile, *toProfile, len(result.MovedSessionIDs)),
		map[string]interface{}{
			"success":        true,
			"conductor":      name,
			"from_profile":   sourceProfile,
			"to_profile":     *toProfile,
			"sessions_moved": result.MovedSessionIDs,
			"cost_events":    result.MovedCostEvents,
			"watcher_events": result.MovedWatcherEvents,
			"groups_created": result.CreatedGroups,
			"meta_updated":   result.MetaUpdated,
		},
	)
}

// withSlackCredentials returns s with the tokens and channel the setup wizard
// collected, keeping every other [conductor.slack] key the user already set
// (default_conductor #2547, allowed_user_ids, allow_all_users, listen_mode) instead of
// replacing the whole table and dropping them on save.
func withSlackCredentials(s session.SlackSettings, botToken, appToken, channelID string) session.SlackSettings {
	s.BotToken = botToken
	s.AppToken = appToken
	s.ChannelID = channelID
	return s
}
