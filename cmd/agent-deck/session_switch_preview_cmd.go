package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// handleSessionSwitchPreview is a read-only command that shows what switching
// a session's account or harness would do — capability level, fidelity
// preservation, and any preflight refusals — without performing any mutation.
//
// It is the canonical preflight surface for:
//   - TUI: shown in the confirmation step before committing an account change
//   - CLI: user-visible preview before running switch-account or handoff
//   - Programmatic: --json for scripted switch workflows
//
// No sessions are stopped, no files are copied, no credentials are read.
func handleSessionSwitchPreview(profile string, args []string) {
	fs := flag.NewFlagSet("session switch-preview", flag.ContinueOnError)
	toHarness := fs.String("to-harness", "", "Target harness (claude, codex, pi, antigravity or agy). Defaults to source harness.")
	toAccount := fs.String("to-account", "", "Target named account slot (must have a config_dir in config.toml)")
	maxChars := fs.Int("max-chars", session.DefaultHandoffMaxChars,
		"Character budget for transcript-tail capability display (bytes for multi-byte Unicode)")
	message := fs.String("message", "", "Optional next request used for preview selection; the request text is not printed (host-local)")
	includeToolOutput := fs.Bool("include-tool-output", false, "Preview with redacted command/tool output tails included (omitted by default)")
	jsonOutput := fs.Bool("json", false, "Output as JSON")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck session switch-preview <id|title> [options]")
		fmt.Println()
		fmt.Println("Show a read-only preview of what switching a session's account or harness")
		fmt.Println("would do: capability level, context fidelity, and any preflight refusals.")
		fmt.Println("This command is read-only. Use session switch to execute a confirmed transfer.")
		fmt.Println()
		fmt.Println("Capability levels:")
		fmt.Println("  native-resume    Same-harness Claude→Claude: exact copy + claude --resume")
		fmt.Println("  transcript-tail  Cross-harness Claude/Codex/Pi/Antigravity/Gemini/OpenCode (legacy JSON storage) → fresh Claude/Codex/Pi/Antigravity: budgeted structured handoff (lossy)")
		fmt.Println("                  Tool output is omitted unless --include-tool-output; --message/--include-tool-output are host-local and not forwarded by remote switch-preview.")
		fmt.Println("  unsupported      No switch path (Hermes, bare --ssh shell sessions, …)")
		fmt.Println()
		fmt.Println("Execution labels:")
		fmt.Println("  supported        Native same-harness executor exists")
		fmt.Println("  handoff-only     Use Claude→Codex handoff; this is not native resume")
		fmt.Println("  planned          Fresh target plan requiring confirmation and native readiness evidence")
		fmt.Println("  unsupported      No executor exists")
		fmt.Println()
		fmt.Println("Account status labels:")
		fmt.Println("  configured  Slot present in config.toml (live auth not checked)")
		fmt.Println("  unknown     Missing named slot or unverified default identity for Pi and Antigravity")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
		fmt.Println()
		fmt.Println("Examples:")
		fmt.Println("  agent-deck session switch-preview my-project --to-account work")
		fmt.Println("  agent-deck session switch-preview my-project --to-harness codex")
		fmt.Println("  agent-deck session switch-preview my-project --to-account work --json")
	}

	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}

	identifier := fs.Arg(0)
	out := NewCLIOutput(*jsonOutput, false)

	if identifier == "" {
		fs.Usage()
		exitCLI(1)
	}

	cfg, _ := session.LoadUserConfig()

	instances, releaseStore, err := openSessionInstances(profile)
	defer releaseStore()
	if err != nil {
		out.Error(err.Error(), ErrCodeNotFound)
		exitCLI(1)
	}

	inst, errMsg, errCode := ResolveSession(identifier, instances)
	if inst == nil {
		out.Error(errMsg, errCode)
		exitCLI(1)
	}

	target := session.SwitchPreviewTarget{
		Harness: strings.TrimSpace(*toHarness),
		Account: strings.TrimSpace(*toAccount),
	}

	sourceSnapshot := switchSourceSnapshot(inst, instances)
	preview := session.PreviewSwitchWithOptions(cfg, inst, target, session.SwitchPreviewOptions{
		MaxBytes: *maxChars, CurrentPrompt: *message, IncludeToolOutput: *includeToolOutput,
	}, &sourceSnapshot)

	if *jsonOutput {
		printSwitchPreviewJSON(preview, *maxChars)
		if preview.Refusal != nil {
			exitCLI(1)
		}
		return
	}

	printSwitchPreviewHuman(preview, *maxChars)

	// Exit 1 when there is a refusal so callers can check $?
	if preview.Refusal != nil {
		exitCLI(1)
	}
}

// switchPreviewJSONOutput is the JSON representation of a SwitchPreview.
// It is a stable public contract — field names must not change.
type switchPreviewJSONOutput struct {
	SourceTitle         string `json:"source_title"`
	SourceTool          string `json:"source_tool"`
	SourceAccount       string `json:"source_account"`
	SourceAccountDir    string `json:"source_account_dir"`
	SourceAccountStatus string `json:"source_account_status"`
	SourceSessionID     string `json:"source_session_id"`
	SourceProjectPath   string `json:"source_project_path"`
	SourceIsRemote      bool   `json:"source_is_remote"`

	TargetHarness       string `json:"target_harness"`
	TargetAccount       string `json:"target_account"`
	TargetAccountDir    string `json:"target_account_dir"`
	TargetAccountStatus string `json:"target_account_status"`

	Capability string                         `json:"capability"`
	Execution  string                         `json:"execution"`
	Inclusions []string                       `json:"fidelity_inclusions"`
	Exclusions []string                       `json:"fidelity_exclusions"`
	LaunchPlan *session.FreshTargetLaunchPlan `json:"launch_plan,omitempty"`

	Refusal  *switchPreviewRefusalJSON `json:"refusal,omitempty"`
	Warnings []string                  `json:"warnings,omitempty"`

	// Informational: not a limit applied to the actual switch, only shown here.
	TranscriptBudgetBytes int `json:"transcript_budget_bytes"`
}

type switchPreviewRefusalJSON struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func printSwitchPreviewJSON(preview *session.SwitchPreview, maxChars int) {
	out := &switchPreviewJSONOutput{
		SourceTitle:         preview.SourceTitle,
		SourceTool:          preview.SourceTool,
		SourceAccount:       preview.SourceAccount,
		SourceAccountDir:    preview.SourceAccountDir,
		SourceAccountStatus: string(preview.SourceAccountStat),
		SourceSessionID:     preview.SourceSessionID,
		SourceProjectPath:   preview.SourceProjectPath,
		SourceIsRemote:      preview.SourceIsRemote,

		TargetHarness:       preview.TargetHarness,
		TargetAccount:       preview.TargetAccount,
		TargetAccountDir:    preview.TargetAccountDir,
		TargetAccountStatus: string(preview.TargetAccountStat),

		Capability: string(preview.Capability),
		Execution:  string(preview.Execution),
		Inclusions: preview.Fidelity.Inclusions,
		Exclusions: preview.Fidelity.Exclusions,
		LaunchPlan: preview.LaunchPlan,

		Warnings: preview.Warnings,

		TranscriptBudgetBytes: maxChars,
	}
	if preview.Refusal != nil {
		out.Refusal = &switchPreviewRefusalJSON{
			Code:    preview.Refusal.Code,
			Message: preview.Refusal.Message,
		}
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(out)
}

func printSwitchPreviewHuman(preview *session.SwitchPreview, maxChars int) {
	fmt.Printf("Session:  %s\n", preview.SourceTitle)
	fmt.Printf("Source:   %s / account:%q [%s]\n",
		preview.SourceTool, preview.SourceAccount, preview.SourceAccountStat)
	if preview.SourceAccountDir != "" {
		fmt.Printf("          config dir: %s\n", preview.SourceAccountDir)
	}
	if preview.SourceSessionID != "" {
		fmt.Printf("          session id: %s\n", preview.SourceSessionID)
	}
	if preview.SourceIsRemote {
		fmt.Printf("          ⚠ remote session\n")
	}

	fmt.Printf("Target:   %s / account:%q [%s]\n",
		preview.TargetHarness, preview.TargetAccount, preview.TargetAccountStat)
	if preview.TargetAccountDir != "" {
		fmt.Printf("          config dir: %s\n", preview.TargetAccountDir)
	}

	fmt.Println()
	fmt.Printf("Capability: %s\n", preview.Capability)
	fmt.Printf("Execution:  %s (preview only; this command never mutates a session)\n", preview.Execution)

	if len(preview.Fidelity.Inclusions) > 0 {
		fmt.Println("Preserved:")
		for _, item := range preview.Fidelity.Inclusions {
			fmt.Printf("  ✓ %s\n", item)
		}
	}
	if len(preview.Fidelity.Exclusions) > 0 {
		fmt.Println("Not preserved:")
		for _, item := range preview.Fidelity.Exclusions {
			fmt.Printf("  ✗ %s\n", item)
		}
	}
	if preview.Capability == session.CapabilityTranscriptTail {
		fmt.Printf("  (transcript budget: %d bytes; bytes, not Unicode grapheme clusters)\n", maxChars)
	}
	if preview.LaunchPlan != nil {
		fmt.Printf("Launch plan: fresh %s target %s (executable=%t, ready=%t)\n", preview.LaunchPlan.Target.Tool, preview.LaunchPlan.Target.InstanceID, preview.LaunchPlan.Executable, preview.LaunchPlan.Ready)
		fmt.Printf("  native launch: %s %s\n", preview.LaunchPlan.NativeCommand, strings.Join(preview.LaunchPlan.NativeArgs, " "))
		if preview.LaunchPlan.Handoff != nil {
			fmt.Printf("  handoff: selected %d of %d items; omitted %d (budget %d bytes)\n", preview.LaunchPlan.Handoff.Selected, preview.LaunchPlan.Handoff.Total, preview.LaunchPlan.Handoff.Omitted, preview.LaunchPlan.Handoff.BudgetBytes)
		}
		fmt.Println("  The source remains active until the fresh target provides native readiness evidence.")
	}

	if len(preview.Warnings) > 0 {
		fmt.Println()
		for _, w := range preview.Warnings {
			fmt.Printf("warning: %s\n", w)
		}
	}

	fmt.Println()
	if preview.Refusal != nil {
		fmt.Printf("REFUSED [%s]: %s\n", preview.Refusal.Code, preview.Refusal.Message)
		fmt.Println()
		fmt.Println("Switch cannot proceed — resolve the above before running switch-account or handoff.")
	} else {
		switch preview.Execution {
		case session.ExecutionSupported:
			fmt.Println("Preflight passed — the native switch executor supports this path.")
		case session.ExecutionHandoffOnly:
			fmt.Println("Preflight passed — legacy handoff label; this is not native resume.")
		case session.ExecutionPlanned:
			if preview.LaunchPlan == nil {
				fmt.Println("No launch plan is available. Review the warnings before switching.")
			} else {
				fmt.Println("Review the context loss before running session switch with --confirm-context-loss.")
			}
		default:
			fmt.Println("No refusal was found, but no mutating executor is available.")
		}
	}
}
