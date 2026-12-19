package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/docker"
	"github.com/asheshgoplani/agent-deck/internal/openclaw"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

// handleOpenClaw dispatches openclaw subcommands.
func handleOpenClaw(profile string, args []string) {
	if len(args) == 0 {
		printOpenClawHelp()
		return
	}

	switch args[0] {
	case "sync":
		handleOpenClawSync(profile, args[1:])
	case "bridge":
		handleOpenClawBridge(args[1:])
	case "status":
		handleOpenClawStatus(args[1:])
	case "list":
		handleOpenClawList(args[1:])
	case "send":
		handleOpenClawSend(args[1:])
	case "help", "--help", "-h":
		printOpenClawHelp()
	default:
		fmt.Fprintf(os.Stderr, "Unknown openclaw command: %s\n", args[0])
		fmt.Fprintln(os.Stderr)
		printOpenClawHelp()
		exitCLI(1)
	}
}

func printOpenClawHelp() {
	fmt.Println("Usage: agent-deck openclaw <command> [options]")
	fmt.Println()
	fmt.Println("Commands:")
	fmt.Println("  sync           Sync OpenClaw agents as agent-deck sessions")
	fmt.Println("  bridge         Launch bridge TUI for an agent (runs inside tmux)")
	fmt.Println("  status         Show gateway health and agent summary")
	fmt.Println("  list           List agents from gateway")
	fmt.Println("  send           Send a message to an agent")
	fmt.Println("  help           Show this help")
	fmt.Println()
	fmt.Println("The gateway password is sent in the clear over ws://, so a ws:// gateway_url")
	fmt.Println("must be loopback (127.0.0.0/8, ::1, localhost) or tailnet (100.64.0.0/10,")
	fmt.Println("fd7a:115c:a1e0::/48, *.ts.net). Use wss:// for any other host, or pass")
	fmt.Println("--insecure (or set allow_insecure = true under [openclaw]) to allow it anyway.")
	fmt.Println()
	fmt.Println("Aliases: openclaw, oc")
}

// --- sync ---

func handleOpenClawSync(profile string, args []string) {
	fs := flag.NewFlagSet("openclaw sync", flag.ContinueOnError)
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	insecure := addOpenClawInsecureFlag(fs)
	if err := parseCLIFlags(fs, args); err != nil {
		exitCLI(2)
	}

	cfg := loadOpenClawConfig()
	clientOpts := openClawClientOptions(cfg, *insecure)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	client := openclaw.NewClient(cfg.GatewayURL, cfg.Password, clientOpts...)
	if err := client.Connect(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to connect to gateway: %v\n", err)
		exitCLI(1)
	}
	defer client.Close()

	agentsResult, err := client.ListAgents(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to list agents: %v\n", err)
		exitCLI(1)
	}

	// Load existing sessions
	storage, instances, groupsData, err := loadSessionDataFor(profile, session.MayCreateProfile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to load sessions: %v\n", err)
		exitCLI(1)
	}

	groupName := cfg.GroupName
	if groupName == "" {
		groupName = "openclaw"
	}

	var created, updated int
	for _, agent := range agentsResult.Agents {
		existing := findOpenClawSession(instances, agent.ID)
		agentDisplayName := resolveAgentName(agent)

		if existing == nil {
			// Create new session
			command := buildOpenClawBridgeCommand(agent.ID, *insecure)
			inst := session.NewInstanceWithGroupAndTool(agentDisplayName, os.Getenv("HOME"), groupName, "openclaw")
			inst.Command = command

			// Store agent ID in tool options
			opts := openclaw.OpenClawOptions{
				AgentID:   agent.ID,
				AgentName: agentDisplayName,
			}
			optsJSON, _ := json.Marshal(opts)
			wrapper := struct {
				Tool    string          `json:"tool"`
				Options json.RawMessage `json:"options"`
			}{
				Tool:    "openclaw",
				Options: optsJSON,
			}
			wrapperJSON, _ := json.Marshal(wrapper)
			inst.ToolOptionsJSON = wrapperJSON

			instances = append(instances, inst)
			created++
		} else {
			// Update title if agent name changed
			if existing.Title != agentDisplayName {
				existing.Title = agentDisplayName
				updated++
			}
			existing.SetAutoName(false) // openclaw assigns a real agent name
		}
	}

	// Save
	groupTree := session.NewGroupTree(instances)
	_ = groupsData // unused but loaded for completeness
	userCfg, _ := session.LoadUserConfig()
	groupTree.DefaultMaxConcurrent = userCfg.GroupDefaults.MaxConcurrent
	groupTree.CreateGroup(groupName)
	if err := storage.SaveWithGroups(instances, groupTree); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to save sessions: %v\n", err)
		exitCLI(1)
	}

	if *jsonOutput {
		result := map[string]any{
			"total":   len(agentsResult.Agents),
			"created": created,
			"updated": updated,
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(result); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to write JSON output: %v\n", err)
			exitCLI(1)
		}
	} else {
		fmt.Printf("Synced %d agents (%d new, %d updated)\n", len(agentsResult.Agents), created, updated)
	}
}

// buildOpenClawBridgeCommand is the command of a synced bridge session. With
// insecure (sync ran with --insecure) the bridge gets --insecure too, so it can
// reach the same plain ws:// gateway that sync just used.
func buildOpenClawBridgeCommand(agentID string, insecure bool) string {
	args := []string{"agent-deck", "openclaw", "bridge"}
	if insecure {
		args = append(args, "--insecure")
	}
	return docker.ShellJoinArgs(append(args, "--agent", agentID))
}

// --- bridge ---

func handleOpenClawBridge(args []string) {
	fs := flag.NewFlagSet("openclaw bridge", flag.ContinueOnError)
	agentID := fs.String("agent", "", "Agent ID to bridge")
	agentName := fs.String("name", "", "Agent display name (optional)")
	insecure := addOpenClawInsecureFlag(fs)
	if err := parseCLIFlags(fs, args); err != nil {
		exitCLI(2)
	}

	if *agentID == "" {
		fmt.Fprintln(os.Stderr, "Usage: agent-deck openclaw bridge --agent <id>")
		exitCLI(1)
	}

	cfg := loadOpenClawConfig()
	clientOpts := openClawClientOptions(cfg, *insecure)

	if err := openclaw.RunBridge(cfg.GatewayURL, cfg.Password, *agentID, *agentName, clientOpts...); err != nil {
		fmt.Fprintf(os.Stderr, "Bridge error: %v\n", err)
		exitCLI(1)
	}
}

// --- status ---

// displayRemote makes a string reported by the OpenClaw gateway safe to print
// on one terminal line (see termtext.Clean).
func displayRemote(s string) string { return termtext.Clean(s) }

func handleOpenClawStatus(args []string) {
	fs := flag.NewFlagSet("openclaw status", flag.ContinueOnError)
	insecure := addOpenClawInsecureFlag(fs)
	if err := parseCLIFlags(fs, args); err != nil {
		exitCLI(2)
	}

	cfg := loadOpenClawConfig()
	clientOpts := openClawClientOptions(cfg, *insecure)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	client := openclaw.NewClient(cfg.GatewayURL, cfg.Password, clientOpts...)
	if err := client.Connect(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "Gateway: OFFLINE (%v)\n", err)
		exitCLI(1)
	}
	defer client.Close()

	hello := client.Hello()
	fmt.Printf("Gateway: ONLINE (v%s, conn=%s)\n", displayRemote(hello.Server.Version), displayRemote(hello.Server.ConnID))
	fmt.Printf("Protocol: %d\n", hello.Protocol)
	fmt.Printf("Uptime: %s\n", formatDuration(time.Duration(hello.Snapshot.UptimeMs)*time.Millisecond))

	if hello.Snapshot.AuthMode != "" {
		fmt.Printf("Auth: %s\n", displayRemote(hello.Snapshot.AuthMode))
	}

	// Show channels — the response structure varies by gateway version,
	// so we look for keys that look like channel names (e.g., "discord")
	// and skip config-like keys.
	channelsPayload, err := client.ChannelsStatus(ctx)
	if err == nil && channelsPayload != nil {
		var channels map[string]json.RawMessage
		if json.Unmarshal(channelsPayload, &channels) == nil {
			// Filter to only entries that unmarshal as ChannelStatus
			var found []string
			for name, data := range channels {
				var status openclaw.ChannelStatus
				if json.Unmarshal(data, &status) == nil && (status.Enabled || status.Connected) {
					state := "disconnected"
					if status.Connected {
						state = "connected"
					}
					entry := fmt.Sprintf("  %s: %s", displayRemote(name), state)
					if status.Guilds > 0 {
						entry += fmt.Sprintf(" (%d guilds)", status.Guilds)
					}
					if status.Error != "" {
						entry += fmt.Sprintf(" [error: %s]", displayRemote(status.Error))
					}
					found = append(found, entry)
				}
			}
			if len(found) > 0 {
				fmt.Println()
				fmt.Println("Channels:")
				for _, f := range found {
					fmt.Println(f)
				}
			}
		}
	}

	// Show agents
	agentsResult, err := client.ListAgents(ctx)
	if err == nil {
		fmt.Println()
		fmt.Printf("Agents (%d):\n", len(agentsResult.Agents))
		for _, agent := range agentsResult.Agents {
			name := resolveAgentName(agent)
			defaultMarker := ""
			if agent.ID == agentsResult.DefaultID {
				defaultMarker = " (default)"
			}
			fmt.Printf("  %s: %s%s\n", displayRemote(agent.ID), displayRemote(name), defaultMarker)
		}
	}

	// Show presence
	if len(hello.Snapshot.Presence) > 0 {
		fmt.Println()
		fmt.Printf("Connected clients (%d):\n", len(hello.Snapshot.Presence))
		for _, p := range hello.Snapshot.Presence {
			mode := p.Mode
			if mode == "" {
				mode = "unknown"
			}
			platform := p.Platform
			if platform == "" {
				platform = "?"
			}
			fmt.Printf("  %s/%s", displayRemote(mode), displayRemote(platform))
			if p.Version != "" {
				fmt.Printf(" v%s", displayRemote(p.Version))
			}
			fmt.Println()
		}
	}
}

// --- list ---

func handleOpenClawList(args []string) {
	fs := flag.NewFlagSet("openclaw list", flag.ContinueOnError)
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	insecure := addOpenClawInsecureFlag(fs)
	if err := parseCLIFlags(fs, args); err != nil {
		exitCLI(2)
	}

	cfg := loadOpenClawConfig()
	clientOpts := openClawClientOptions(cfg, *insecure)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	client := openclaw.NewClient(cfg.GatewayURL, cfg.Password, clientOpts...)
	if err := client.Connect(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to connect to gateway: %v\n", err)
		exitCLI(1)
	}
	defer client.Close()

	result, err := client.ListAgents(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to list agents: %v\n", err)
		exitCLI(1)
	}

	if *jsonOutput {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(result); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to write JSON output: %v\n", err)
			exitCLI(1)
		}
		return
	}

	for _, agent := range result.Agents {
		name := resolveAgentName(agent)
		defaultMarker := ""
		if agent.ID == result.DefaultID {
			defaultMarker = " *"
		}
		emoji := ""
		if agent.Identity != nil && agent.Identity.Emoji != "" {
			emoji = agent.Identity.Emoji + " "
		}
		fmt.Printf("  %s%s (%s)%s\n", displayRemote(emoji), displayRemote(name), displayRemote(agent.ID), defaultMarker)
	}
}

// --- send ---

func handleOpenClawSend(args []string) {
	fs := flag.NewFlagSet("openclaw send", flag.ContinueOnError)
	agentID := fs.String("agent", "", "Agent ID to send to")
	insecure := addOpenClawInsecureFlag(fs)
	if err := parseCLIFlags(fs, args); err != nil {
		exitCLI(2)
	}

	if *agentID == "" || fs.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "Usage: agent-deck openclaw send --agent <id> <message>")
		exitCLI(1)
	}

	message := strings.Join(fs.Args(), " ")

	cfg := loadOpenClawConfig()
	clientOpts := openClawClientOptions(cfg, *insecure)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	client := openclaw.NewClient(cfg.GatewayURL, cfg.Password, clientOpts...)
	if err := client.Connect(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to connect to gateway: %v\n", err)
		exitCLI(1)
	}
	defer client.Close()

	deliver := true
	params := openclaw.AgentParams{
		Message: message,
		AgentID: *agentID,
		Channel: "discord",
		Deliver: &deliver,
	}

	if err := client.AgentSend(ctx, params); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to send message: %v\n", err)
		exitCLI(1)
	}

	fmt.Printf("Message sent to %s\n", *agentID)
}

// --- Helpers ---

// addOpenClawInsecureFlag registers --insecure on an openclaw subcommand.
func addOpenClawInsecureFlag(fs *flag.FlagSet) *bool {
	return fs.Bool("insecure", false,
		"Allow sending the gateway password over plain ws:// to a host that is not loopback or tailnet")
}

// openClawClientOptions checks the gateway URL before anything connects: a
// plain ws:// gateway must be loopback or tailnet unless --insecure or
// allow_insecure is set, because the password would cross the network
// unencrypted. It exits with the refusal otherwise.
func openClawClientOptions(cfg *session.OpenClawSettings, insecure bool) []openclaw.ClientOption {
	allow := insecure || cfg.AllowInsecure
	if err := openclaw.CheckGatewayURL(cfg.GatewayURL, allow); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}
	return []openclaw.ClientOption{openclaw.WithAllowInsecure(allow)}
}

func loadOpenClawConfig() *session.OpenClawSettings {
	config, err := session.LoadUserConfig()
	if err != nil || config == nil {
		return &session.OpenClawSettings{
			GatewayURL: openclaw.DefaultGatewayURL,
			Password:   os.Getenv("OPENCLAW_PASSWORD"),
		}
	}
	cfg := &config.OpenClaw
	if cfg.GatewayURL == "" {
		cfg.GatewayURL = openclaw.DefaultGatewayURL
	}
	// Expand env var references in password (e.g. "$OPENCLAW_PASSWORD")
	if strings.HasPrefix(cfg.Password, "$") {
		cfg.Password = os.ExpandEnv(cfg.Password)
	}
	// Fall back to env var if password is still empty
	if cfg.Password == "" {
		cfg.Password = os.Getenv("OPENCLAW_PASSWORD")
	}
	return cfg
}

func findOpenClawSession(instances []*session.Instance, agentID string) *session.Instance {
	for _, inst := range instances {
		if inst.Tool != "openclaw" {
			continue
		}
		if inst.ToolOptionsJSON == nil {
			continue
		}
		var wrapper struct {
			Tool    string          `json:"tool"`
			Options json.RawMessage `json:"options"`
		}
		if err := json.Unmarshal(inst.ToolOptionsJSON, &wrapper); err != nil {
			continue
		}
		var opts openclaw.OpenClawOptions
		if err := json.Unmarshal(wrapper.Options, &opts); err != nil {
			continue
		}
		if opts.AgentID == agentID {
			return inst
		}
	}
	return nil
}

// resolveAgentName picks the gateway's display name for an agent. `openclaw
// sync` stores it as the session title, which `list` and the TUI print later,
// so it is cleaned here, once, before it is persisted.
func resolveAgentName(agent openclaw.AgentSummary) string {
	if agent.Identity != nil {
		if name := termtext.Clean(agent.Identity.Name); name != "" {
			return name
		}
	}
	if name := termtext.Clean(agent.Name); name != "" {
		return name
	}
	return termtext.Clean(agent.ID)
}

func formatDuration(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	hours := int(d.Hours())
	if hours < 24 {
		return fmt.Sprintf("%dh %dm", hours, int(d.Minutes())%60)
	}
	days := hours / 24
	return fmt.Sprintf("%dd %dh", days, hours%24)
}
