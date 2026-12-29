package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

const homeUnsupported = "not supported with AGENT_DECK_HOME yet"

func prepareCustomHome(raw []string) error {
	if os.Getenv(agentpaths.HomeEnv) == "" {
		return nil
	}
	_, args := extractProfileFlag(raw)
	_, _, args = extractAllowRepoScriptsFlag(args)
	if os.Getenv(dashboardHostedEnv) != "" {
		return fmt.Errorf("hosted dashboard %s", homeUnsupported)
	}
	if len(args) > 0 {
		switch args[0] {
		case "update", "uninstall", "migrate-paths", "remote", "remote-agent", "daemon", "conductor", "notify-daemon", "watcher", "orders", "system", "web", "connect":
			return fmt.Errorf("%s is %s", args[0], homeUnsupported)
		}
	}
	create := true
	for _, arg := range args {
		if arg == "--" {
			break
		}
		flag, _, _ := strings.Cut(arg, "=")
		switch flag {
		case "--dry-run", "-dry-run", "--help", "-h":
			create = false
		case "--sandbox", "-sandbox", "--ssh", "-ssh", "--remote", "-remote", "--tmux-socket", "-tmux-socket", "--socket-name":
			return fmt.Errorf("%s is %s", flag, homeUnsupported)
		}
	}
	if err := agentpaths.PrepareHome(create); err != nil {
		return fmt.Errorf("AGENT_DECK_HOME %v. Choose a separate folder with export AGENT_DECK_HOME=\"$HOME/my-deck\"", err)
	}
	cfg, err := session.LoadUserConfig()
	if err != nil {
		return fmt.Errorf("cannot load AGENT_DECK_HOME configuration: %w", err)
	}
	if cfg.Tmux.GetLaunchAs() == "service" || cfg.Tmux.SocketName != "" || cfg.Instances.GetDashboardInTmux() {
		return fmt.Errorf("service mode, explicit tmux sockets and hosted dashboards are %s", homeUnsupported)
	}
	tmux.SetDefaultSocketName(agentpaths.HomeSocket())
	return nil
}
