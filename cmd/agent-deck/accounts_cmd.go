package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

type accountListEntry struct {
	Name      string `json:"name"`
	ConfigDir string `json:"config_dir"`
	// Exists reports whether ConfigDir is present on disk. A configured
	// account whose directory has never been created is not logged in yet:
	// `CLAUDE_CONFIG_DIR=<dir> claude` then `/login` creates it.
	Exists bool `json:"exists"`
}

// accountsHarnessOK canonicalises the --harness value to the harness families
// that have named account slots (a config_dir / codex_home binding).
func accountsHarnessOK(harness string) (string, error) {
	switch canonical := session.CanonicalSwitchHarnessForUI(harness); canonical {
	case "claude", "codex", "antigravity", "deepseek":
		return canonical, nil
	default:
		return "", fmt.Errorf("harness %q has no named account slots (supported: claude, codex, antigravity, deepseek)", harness)
	}
}

// configuredAccountSlotsForHarness lists the slots bound for one harness
// family, e.g. [profiles.<name>.claude].config_dir.
func configuredAccountSlotsForHarness(config *session.UserConfig, harness string) []accountListEntry {
	accounts := make([]accountListEntry, 0)
	if config == nil {
		return accounts
	}
	dirFor := config.GetProfileClaudeConfigDir
	switch harness {
	case "codex":
		dirFor = config.GetProfileCodexConfigDir
	case "antigravity":
		dirFor = config.GetProfileAntigravityDataDir
	case "deepseek":
		dirFor = config.GetProfileDeepSeekConfigDir
	}
	for name := range config.Profiles {
		if dir := dirFor(name); dir != "" {
			info, statErr := os.Stat(dir)
			accounts = append(accounts, accountListEntry{
				Name:      name,
				ConfigDir: dir,
				Exists:    statErr == nil && info.IsDir(),
			})
		}
	}
	sort.Slice(accounts, func(i, j int) bool { return accounts[i].Name < accounts[j].Name })
	return accounts
}

func handleAccounts(args []string) {
	fs := flag.NewFlagSet("accounts", flag.ContinueOnError)
	fs.SetOutput(helpOutput(args, os.Stdout, os.Stderr))
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	harness := fs.String("harness", "claude", "Harness family whose slots to list: claude ([profiles.<name>.claude].config_dir) codex ([profiles.<name>.codex].config_dir), antigravity ([profiles.<name>.antigravity].data_dir) or deepseek ([profiles.<name>.deepseek].config_dir)")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: agent-deck accounts [--harness claude|codex|antigravity|deepseek] [--json]")
		fmt.Fprintln(fs.Output())
		fmt.Fprintln(fs.Output(), "List named account slots configured as [profiles.<name>.claude].config_dir")
		fmt.Fprintln(fs.Output(), "(or the slots of the harness given with --harness).")
		fmt.Fprintln(fs.Output())
		fmt.Fprintln(fs.Output(), "These names are the valid values for `launch --account`, `session set <id>")
		fmt.Fprintln(fs.Output(), "account` and `session switch-account`, and for the account row in the TUI's")
		fmt.Fprintln(fs.Output(), "New Session and Edit Session dialogs.")
		fmt.Fprintln(fs.Output())
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return
		}
		exitCLI(2)
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(os.Stderr, "accounts does not accept positional arguments: %s\n", strings.Join(fs.Args(), " "))
		exitCLI(2)
	}

	harnessFamily, err := accountsHarnessOK(*harness)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(2)
	}
	config, err := session.LoadUserConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: load config: %v\n", err)
		exitCLI(1)
	}
	accounts := configuredAccountSlotsForHarness(config, harnessFamily)
	if *jsonOutput {
		if err := json.NewEncoder(os.Stdout).Encode(accounts); err != nil {
			fmt.Fprintf(os.Stderr, "Error: encode accounts: %v\n", err)
			exitCLI(1)
		}
		return
	}
	if len(accounts) == 0 {
		fmt.Println("No named account slots configured.")
		key := "config_dir"
		if harnessFamily == "antigravity" {
			key = "data_dir"
		}
		fmt.Printf("Add one as [profiles.<name>.%s].%s in %s.\n", harnessFamily, key, effectiveUserConfigPathForHelp())
		return
	}
	for _, account := range accounts {
		status := "ok"
		if !account.Exists {
			status = "not created — log in with: CLAUDE_CONFIG_DIR=" + account.ConfigDir + " claude"
			switch harnessFamily {
			case "codex":
				status = "not created — log in with: CODEX_HOME=" + account.ConfigDir + " codex"
			case "antigravity", "deepseek":
				status = "not created"
			}
		}
		fmt.Printf("%-20s %-40s %s\n", account.Name, account.ConfigDir, status)
	}
}
