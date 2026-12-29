package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/asheshgoplani/agent-deck/internal/update"
)

const homeUnsupported = "not supported with AGENT_DECK_HOME yet"

func prepareCustomHome(raw []string) error {
	if os.Getenv(agentpaths.HomeEnv) == "" {
		return nil
	}
	if !filepath.IsAbs(os.Getenv(agentpaths.HomeEnv)) {
		return fmt.Errorf("AGENT_DECK_HOME must be absolute. Set it with export AGENT_DECK_HOME=\"$HOME/my-deck\"")
	}
	_, args := extractProfileFlag(raw)
	_, _, args = extractAllowRepoScriptsFlag(args)
	if os.Getenv(dashboardHostedEnv) != "" {
		return fmt.Errorf("hosted dashboard %s", homeUnsupported)
	}
	if len(args) > 0 && !commandRegistry[args[0]] {
		_, args = extractGroupFlag(args)
		_, args = extractSelectFlag(args)
	}
	if len(args) > 0 {
		switch args[0] {
		case "help", "--help", "-h", "-help", "--h", "version", "--version", "-v":
			if args[0] == "help" || flagHelpRequested(args[:1]) {
				printHelp()
			} else if len(args) > 1 && args[1] == "--json" {
				writeVersionJSONWith(os.Stdout, Version, func(string) (*update.UpdateInfo, error) { return nil, nil })
			} else {
				fmt.Printf("Agent Deck v%s\n", Version)
			}
			os.Exit(0)
		case "launch":
			if launchProviderRequested(args[1:]) {
				return fmt.Errorf("provider launch is %s", homeUnsupported)
			}
		case "voice", "secret", "secrets", "recall", "provider":
			if len(args) > 1 {
				switch args[0] + " " + args[1] {
				case "voice relay", "voice mirror-in", "secret push", "secrets push", "recall pull", "provider connect", "provider disconnect", "provider test":
					return fmt.Errorf("remote work is %s", homeUnsupported)
				}
			}
		case "agents":
			fs, _, noRemote := agentsFlags()
			if err := fs.Parse(normalizeArgs(fs, args[1:])); err != nil {
				if err == flag.ErrHelp {
					os.Exit(0)
				}
				return err
			}
			if !*noRemote {
				return fmt.Errorf("remote work is %s. Use agents --no-remote", homeUnsupported)
			}
		case "hooks", "codex-hooks", "gemini-hooks", "hermes-hooks", "kimi-hooks", "cursor-hooks", "pi-hooks":
			if len(args) > 1 && (args[1] == "install" || args[1] == "uninstall") {
				return fmt.Errorf("shared hook changes are %s", homeUnsupported)
			}
		case "needs-me", "update", "uninstall", "migrate-paths", "remote", "remote-agent", "daemon", "conductor", "notify-daemon", "watcher", "orders", "system", "web", "connect":
			return fmt.Errorf("%s is %s", args[0], homeUnsupported)
		}
	}
	if len(args) > 0 && !commandRegistry[args[0]] {
		return fmt.Errorf("unknown command %q", args[0])
	}
	// Inspect options only. A title or prompt can itself look like a flag.
	if len(args) > 0 {
		values := make(map[string]bool)
		for _, field := range creationCommandFields(args[0]) {
			values[field.Name] = field.TakesValue
		}
		if args[0] == "session" && len(args) > 1 {
			switch args[1] {
			case "start":
				values = map[string]bool{"m": true, "message": true, "message-file": true}
			case "fork":
				values = map[string]bool{"t": true, "title": true, "g": true, "group": true, "w": true, "worktree": true}
			}
		}
		var options []string
		for i := 0; i < len(args); i++ {
			arg := args[i]
			if arg == "--" {
				break
			}
			options = append(options, arg)
			if strings.HasPrefix(arg, "-") && values[strings.TrimLeft(arg, "-")] {
				i++
			}
		}
		args = options
	}
	help := flagHelpRequested(args)
	create := !help
	for _, arg := range args {
		if arg == "--" {
			break
		}
		flag, _, _ := strings.Cut(arg, "=")
		switch flag {
		case "--dry-run", "-dry-run":
			create = false
		case "--host", "-host", "--remote-path", "-remote-path", "--sandbox-image", "-sandbox-image",
			"--to-remote", "-to-remote", "--from-remote", "-from-remote", "--all-remotes", "-all-remotes",
			"--install-codex-hooks", "-install-codex-hooks", "--sandbox", "-sandbox", "--ssh", "-ssh",
			"--remote", "-remote", "--tmux-socket", "-tmux-socket", "--socket-name", "-socket-name":
			return fmt.Errorf("%s is %s", flag, homeUnsupported)
		}
	}
	// A missing deck has no binary overrides. Probe before creating its root.
	_, statErr := os.Lstat(os.Getenv(agentpaths.HomeEnv))
	newDeck := create && os.IsNotExist(statErr)
	probe := create && deckMayStartPane(args)
	if probe && newDeck {
		if err := tmux.CheckDeckTmux(""); err != nil {
			return err
		}
	}
	if err := agentpaths.PrepareHome(create); err != nil {
		if os.IsNotExist(err) && help {
			switch args[0] {
			case "status":
				handleStatus("", []string{"--help"})
			case "list", "ls":
				handleList("", []string{"--help"})
			case "session":
				printSessionHelp()
			default:
				printHelp()
			}
			os.Exit(0)
		}
		return fmt.Errorf("AGENT_DECK_HOME %v. Choose a separate folder with export AGENT_DECK_HOME=\"$HOME/my-deck\"", err)
	}
	cfg, err := session.LoadUserConfig()
	if err != nil {
		return fmt.Errorf("cannot load AGENT_DECK_HOME configuration: %w", err)
	}
	if len(cfg.Remotes) > 0 {
		return fmt.Errorf("configured remotes are %s", homeUnsupported)
	}
	if cfg.Tmux.GetLaunchAs() == "service" || cfg.Tmux.SocketName != "" || cfg.Instances.GetDashboardInTmux() {
		return fmt.Errorf("service mode, explicit tmux sockets and hosted dashboards are %s", homeUnsupported)
	}
	tmux.SetSocketBinaries(cfg.Tmux.Binaries)
	if probe && (!newDeck || len(cfg.Tmux.Binaries) > 0) {
		if err := tmux.CheckDeckTmux(agentpaths.HomeSocket()); err != nil {
			return err
		}
	}
	tmux.SetDefaultSocketName(agentpaths.HomeSocket())
	return nil
}

// args excludes flag values, which may themselves look like --attach.
func deckMayStartPane(args []string) bool {
	if len(args) == 0 {
		return true
	}
	enabled := func(name string) bool {
		active := false
		for _, arg := range args[1:] {
			key, value, has := strings.Cut(arg, "=")
			if key == "-"+name || key == "--"+name {
				active, _ = strconv.ParseBool(value)
				active = !has || active
			}
		}
		return active
	}
	switch args[0] {
	case "launch", "try":
		return true
	case "add":
		return enabled("attach")
	case "mcp", "skill", "plugin":
		return len(args) > 1 && (args[1] == "attach" || args[1] == "detach") && enabled("restart")
	case "session":
		if len(args) > 1 {
			switch args[1] {
			case "start", "restart", "revive", "fork":
				return true
			case "move", "mv", "switch-account":
				return !enabled("no-restart")
			case "switch":
				return !enabled("no-start")
			case "switch-settle":
				return enabled("restart")
			}
		}
	}
	return false
}
