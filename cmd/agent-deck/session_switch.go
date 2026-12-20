package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/watcher"
)

// handleSessionSwitch is the mutating CLI surface for the same backend used by
// the TUI. It never infers an account or harness: both are explicit (an empty
// value means the target default only where the preview says that is valid).
func handleSessionSwitch(profile string, args []string) {
	fs := flag.NewFlagSet("session switch", flag.ContinueOnError)
	toHarness := fs.String("to-harness", "", "Target harness (claude, codex, pi, agy) or empty to keep the source harness")
	toAccount := fs.String("to-account", "", "Target configured account slot; empty means the target default")
	maxBytes := fs.Int("max-bytes", session.DefaultHandoffMaxChars, "Maximum transferred context bytes for cross-harness handoff")
	handoffOut := fs.String("handoff-out", "", "Write a private prompt file for agy (Antigravity). Requires a new file and --confirm-context-loss")
	noStart := fs.Bool("no-start", false, "Create the distinct target without starting it")
	confirmContextLoss := fs.Bool("confirm-context-loss", false, "Required for lossy cross-harness transfer after reviewing switch-preview")
	archiveDestination := fs.Bool("archive-destination", false, "Install the source conversation even when the destination holds a newer or undated copy; the destination copy is archived next to it, never deleted")
	jsonOutput := fs.Bool("json", false, "Output the switch result as JSON")
	noSettle := fs.Bool("no-settle", false, "After a native restart, do not run switch-settle (ready, known prompts, plugins, kick, verify)")
	settleStrict := fs.Bool("settle-strict", false, "Exit 4 (3: stopped at a prompt) when the switch succeeded but the settle did not end healthy")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck session switch <id|title> --to-harness <harness> [--to-account <account>]")
		fmt.Println()
		fmt.Println("Switch a session through the common source-preserving backend.")
		fmt.Println("Cross-harness switches among Claude, Codex and Pi create fresh targets and wait for readiness evidence.")
		fmt.Println("For agy or antigravity, use --handoff-out FILE --confirm-context-loss. Only a file is created. The source stays unchanged.")
		fmt.Println("Configured account presence is reported; OAuth authentication is never verified here.")
		fmt.Println("Pi cross-harness plans use the default account only; named Pi accounts fail explicitly.")
		fmt.Println("A switch that restarts the calling session runs in a detached")
		fmt.Println("agent-deck (the restart ends the calling pane): the command prints that")
		fmt.Println("process's pid and log file and exits 0; the switch's own result is in the log.")
		fmt.Println()
		fs.PrintDefaults()
	}
	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}
	if fs.NArg() < 1 {
		fs.Usage()
		exitCLI(1)
	}
	out := NewCLIOutput(*jsonOutput, false)
	storage, instances, groups, err := loadSessionData(profile)
	if err != nil {
		out.Error(err.Error(), ErrCodeNotFound)
		exitCLI(1)
	}
	inst, errMsg, errCode := ResolveSession(fs.Arg(0), instances)
	if inst == nil {
		out.Error(errMsg, errCode)
		exitCLI(1)
	}
	target := session.SwitchPreviewTarget{Harness: strings.TrimSpace(*toHarness), Account: strings.TrimSpace(*toAccount)}
	// File-only exports never stop the calling pane, so the caller can
	// wait for the real result even when exporting its own conversation.
	fileHandoff := session.IsAntigravityHandoff(target.Harness) || cliFlagWasSet(fs, "handoff-out")
	// #2897: a native switch stops the pane this process runs in when it
	// targets the calling session; hand it to a detached child.
	if !fileHandoff && handOffIfSelfTarget(out, profile, "switch", args, inst) {
		return
	}
	cfg, cfgErr := session.LoadUserConfig()
	if cfgErr != nil {
		out.Error(fmt.Sprintf("load config: %v", cfgErr), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	if fileHandoff {
		switch {
		case !session.IsAntigravityHandoff(target.Harness):
			err = errors.New("--handoff-out requires --to-harness agy or antigravity")
		case fs.NArg() != 1 || strings.TrimSpace(*handoffOut) == "" || *handoffOut == "-" || !*confirmContextLoss:
			err = errors.New("Antigravity requires one session and --handoff-out FILE --confirm-context-loss")
		case cliFlagWasSet(fs, "no-start", "archive-destination", "no-settle", "settle-strict"):
			err = errors.New("--handoff-out cannot be combined with launch, archive or settle flags")
		case *maxBytes <= 0:
			err = errors.New("--max-bytes must be positive for a file handoff")
		}
		if err != nil {
			out.Error(err.Error(), ErrCodeInvalidOperation)
			exitCLI(1)
			return
		}
		artifact, err := session.WriteAntigravityHandoff(cfg, inst, target, *maxBytes, *handoffOut, switchSourceOwnershipValidator(storage))
		if err != nil {
			out.Error(err.Error(), ErrCodeInvalidOperation)
			exitCLI(1)
			return
		}
		out.Success(fmt.Sprintf("Wrote Antigravity handoff to %q (truncated=%t). Source unchanged. No target started.", *handoffOut, artifact.Truncated), map[string]any{
			"status": "handoff-written", "handoff_out": *handoffOut, "source_id": inst.ID, "source_sha256": artifact.SourceSHA256,
			"payload_bytes": artifact.PayloadBytes, "truncated": artifact.Truncated, "target_created": false, "target_ready": false, "source_archived": false,
		})
		return
	}
	sourceSnapshot := switchSourceSnapshot(inst, instances)
	preview := session.PreviewSwitchWithMaxBytesAndSnapshot(cfg, inst, target, *maxBytes, &sourceSnapshot)
	var result *session.HarnessSwitchResult
	var crossResult *session.CrossHarnessSwitchResult
	var oldPIDs []int
	var switchErr error
	if preview.Execution == session.ExecutionPlanned && preview.Refusal == nil {
		if !*confirmContextLoss {
			out.Error("cross-harness transfer is lossy; review `session switch-preview` and repeat with --confirm-context-loss", ErrCodeInvalidOperation)
			exitCLI(1)
		}
		crossResult, switchErr = session.ExecuteCrossHarnessSwitch(context.Background(), cfg, inst, session.CrossHarnessSwitchOptions{
			Target: target, MaxBytes: *maxBytes, NoStart: *noStart, SourceSnapshot: &sourceSnapshot,
		}, session.CrossHarnessSwitchDependencies{
			Store:           session.StorageCrossHarnessTargetStore{Storage: storage},
			Lifecycle:       session.InstanceCrossHarnessLifecycle{},
			Observer:        session.NewNativeCrossHarnessTargetObserver(),
			SourceOwnership: switchSourceOwnershipValidator(storage),
		})
	} else {
		if !*noStart && !*noSettle {
			oldPIDs = session.SnapshotPaneProcesses(inst)
		}
		result, switchErr = session.ExecuteHarnessSwitch(cfg, inst, session.HarnessSwitchOptions{
			Target: target, MaxBytes: *maxBytes, NoStart: *noStart,
			Storage: storage, ArchiveDestination: *archiveDestination,
		})
	}
	if result == nil && crossResult == nil {
		if switchErr == nil {
			switchErr = fmt.Errorf("switch failed without a result")
		}
		out.Error(switchErr.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	if switchErr != nil {
		// A normal lack of readiness remains pending. A journal failure after a
		// committed target/account write is instead failed and recovery-required;
		// never present either as a successful switch.
		if crossResult != nil && crossResult.Pending && !errors.Is(switchErr, session.ErrCrossHarnessRecoveryRequired) {
			payload := crossHarnessPendingPayload(inst, crossResult)
			if *jsonOutput {
				enc := json.NewEncoder(os.Stdout)
				enc.SetEscapeHTML(false)
				_ = enc.Encode(payload)
			} else {
				fmt.Printf("Created distinct %s target %s; status=pending; readiness=%s (%s)\\n", crossHarnessTargetTool(crossResult, preview.TargetHarness), crossHarnessTargetID(crossResult), readinessPresentation(crossResult.TargetReady), crossResult.MissingContract)
			}
			return
		}
		if crossResult != nil {
			data := crossHarnessFailurePayload(inst, crossResult, switchErr)
			recoveryRequired := data["recovery_required"].(bool)
			if *jsonOutput {
				out.ErrorWithData(switchErr.Error(), ErrCodeInvalidOperation, data)
			} else {
				fmt.Fprintf(os.Stderr, "Switch failed; status=failed; recovery-required=%t; target_id=%s; target_created=%t; target_ready=%t; source_archived=%t: %v\n", recoveryRequired, crossHarnessTargetID(crossResult), crossResult.TargetCreated, crossResult.TargetReady, crossResult.TargetReady, switchErr)
			}
		} else if *jsonOutput {
			out.ErrorWithData(switchErr.Error(), ErrCodeInvalidOperation, map[string]interface{}{"status": switchPresentationStatus(false, false), "pending": false, "committed": result != nil && result.Committed, "recovery_required": result != nil && result.Committed, "archive_destination_available": errors.Is(switchErr, session.ErrSwitchDestinationDivergent)})
		} else {
			message := switchErr.Error()
			if errors.Is(switchErr, session.ErrSwitchDestinationDivergent) {
				message += "; re-run with --archive-destination to archive it and switch anyway"
			}
			fmt.Fprintf(os.Stderr, "Switch failed; status=failed; recovery-required=%t: %v\n", result != nil && result.Committed, message)
		}
		// Native lifecycle work may have completed before a later journal/error
		// boundary. Persist that exact bounded mutation without replaying the
		// stale registry snapshot or the lifecycle operation.
		if result != nil && result.Committed {
			if saveErr := storage.CommitNativeHarnessSwitch(inst, result); saveErr != nil {
				fmt.Fprintf(os.Stderr, "warning: persist native switch recovery failed: %v\n", saveErr)
			}
		}
		exitCLI(1)
	}
	if crossResult != nil {
		payload := crossHarnessSuccessPayload(inst, crossResult)
		if *jsonOutput {
			enc := json.NewEncoder(os.Stdout)
			enc.SetEscapeHTML(false)
			_ = enc.Encode(payload)
			return
		}
		fmt.Printf("Created distinct %s target %s; status=%s; readiness=%s; source_archived=%t\n", crossHarnessTargetTool(crossResult, preview.TargetHarness), crossHarnessTargetID(crossResult), crossHarnessPresentationStatus(crossResult), readinessPresentation(crossResult.TargetReady), crossResult.TargetReady)
		return
	}
	if err := storage.CommitNativeHarnessSwitch(inst, result); err != nil {
		out.Error(fmt.Sprintf("save switched session: %v", err), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	var settle *session.SettleReport
	var settleErr error
	if result.Restarted && !*noSettle && result.OldAccount != result.NewAccount && session.IsClaudeCompatible(inst.Tool) {
		settle, settleErr = settleAfterSwitch(inst, *jsonOutput, oldPIDs, func() error { return saveSessionData(storage, instances, groups) })
	}
	defer func() {
		if code := switchSettleExit(*settleStrict, settle, settleErr); code != 0 {
			exitCLI(code)
		}
	}()
	payload := map[string]any{
		"settle":  settle,
		"success": result.Committed && result.DestinationReady, "status": switchPresentationStatus(result.Committed, result.DestinationReady), "pending": result.Committed && !result.DestinationReady,
		"id": inst.ID, "title": inst.Title,
		"old_tool": result.OldTool, "new_tool": result.NewTool,
		"old_account": result.OldAccount, "new_account": result.NewAccount,
		"continuity": result.Continuity, "source_sha256": result.SourceArtifactSHA256,
		"destination_path": result.DestinationPath, "destination_ready": result.DestinationReady,
		"source_archived":      false,
		"destination_archived": result.DestinationArchived,
		"transcript":           result.Transcript,
		"restarted":            result.Restarted, "loss_disclosure": result.LossDisclosure,
	}
	if *jsonOutput {
		enc := json.NewEncoder(os.Stdout)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(payload)
		return
	}
	status := switchPresentationStatus(result.Committed, result.DestinationReady)
	fmt.Printf("Switch %s: %s/%q -> %s/%q (%s); status=%s; readiness=%s\n", inst.Title, result.OldTool, result.OldAccount, result.NewTool, result.NewAccount, result.Continuity, status, readinessPresentation(result.DestinationReady))
	if len(result.LossDisclosure) > 0 {
		fmt.Printf("Not preserved: %s\n", strings.Join(result.LossDisclosure, "; "))
	}
	if settle != nil {
		fmt.Println(settle.Receipt())
	}
}

// switchPresentationStatus is shared by the native and cross-harness command
// surfaces. A durable account assignment without native readiness evidence is
// pending, not a successful ready switch.
// switchSourceSnapshot reads only public watcher route metadata. A missing
// clients.json means no routes are configured; an unreadable or malformed file
// is fail-closed for cross-harness replacement because routing ownership cannot
// be safely inferred or copied.
// switchSourceOwnershipValidator obtains a fresh registry graph and watcher
// routing state for each executor validation. The executor calls it before
// staging and final commit; watcher files remain external to the DB transaction
// and therefore cannot be proven atomic with that final CAS.
func switchSourceOwnershipValidator(storage *session.Storage) session.CrossHarnessSourceOwnershipValidator {
	return session.CrossHarnessSourceOwnershipValidatorFunc(func(source *session.Instance) (session.SwitchSourceSnapshot, error) {
		if storage == nil {
			return session.SwitchSourceSnapshot{ManagementUnknown: true}, fmt.Errorf("session storage is unavailable")
		}
		instances, err := storage.Load()
		if err != nil {
			return session.SwitchSourceSnapshot{ManagementUnknown: true}, fmt.Errorf("load current session graph: %w", err)
		}
		var current *session.Instance
		for _, candidate := range instances {
			if candidate != nil && source != nil && candidate.ID == source.ID {
				current = candidate
				break
			}
		}
		if current == nil {
			return session.AuthoritativeSwitchSourceSnapshot(source, instances, false, true)
		}
		snapshot := switchSourceSnapshot(current, instances)
		return session.AuthoritativeSwitchSourceSnapshot(source, instances, snapshot.WatcherBridgeTarget, snapshot.ManagementUnknown)
	})
}

func switchSourceSnapshot(inst *session.Instance, instances []*session.Instance) session.SwitchSourceSnapshot {
	watcherTarget, managementUnknown := false, false
	watcherDir, err := session.WatcherDir()
	if err != nil {
		managementUnknown = true
	} else {
		clientsPath := filepath.Join(watcherDir, "clients.json")
		if _, statErr := os.Stat(clientsPath); statErr == nil {
			clients, loadErr := watcher.LoadClientsJSON(clientsPath)
			if loadErr != nil {
				managementUnknown = true
			} else {
				for _, client := range clients {
					if client.Conductor == inst.ID || client.Conductor == inst.Title || session.ConductorSessionTitle(client.Conductor) == inst.Title || inst.IsConductorNamed(client.Conductor, inst.Title) {
						watcherTarget = true
						break
					}
				}
			}
		} else if !os.IsNotExist(statErr) {
			managementUnknown = true
		}
	}
	return session.SnapshotSwitchSource(inst, instances, watcherTarget, managementUnknown)
}

func switchPresentationStatus(committed, destinationReady bool) string {
	if !committed {
		return "failed"
	}
	if !destinationReady {
		return "pending"
	}
	return "success"
}

func crossHarnessTargetID(result *session.CrossHarnessSwitchResult) string {
	if result == nil || result.Target == nil {
		return ""
	}
	return result.Target.ID
}

// crossHarnessResultFields are the receipt fields every cross-harness JSON
// shape carries. source_archived / source_superseded_by describe what the
// engine has already committed: the source is superseded the moment the
// target is verified ready, which happens BEFORE the final journal write, so
// a recovery-required failure after that point still reports the archive.
func crossHarnessResultFields(inst *session.Instance, r *session.CrossHarnessSwitchResult) map[string]any {
	return map[string]any{
		"operation_id": r.OperationID, "target_id": crossHarnessTargetID(r),
		"target_created": r.TargetCreated, "target_ready": r.TargetReady,
		"missing_contract": r.MissingContract, "configured_account": r.ConfiguredAccount,
		"authentication": r.Authentication, "context_delivery": r.ContextDelivery,
		"semantic_acceptance": r.SemanticAcceptance, "source_sha256": r.SourceSHA256,
		"loss_disclosure": r.LossDisclosure,
		"source_archived": r.TargetReady, "source_superseded_by": crossHarnessSupersededBy(inst, r),
	}
}

func crossHarnessPendingPayload(inst *session.Instance, r *session.CrossHarnessSwitchResult) map[string]any {
	payload := crossHarnessResultFields(inst, r)
	payload["success"], payload["status"], payload["pending"] = false, "pending", true
	return payload
}

func crossHarnessSuccessPayload(inst *session.Instance, r *session.CrossHarnessSwitchResult) map[string]any {
	payload := crossHarnessResultFields(inst, r)
	payload["success"], payload["status"], payload["pending"] = r.TargetReady, crossHarnessPresentationStatus(r), r.Pending
	return payload
}

func crossHarnessFailurePayload(inst *session.Instance, r *session.CrossHarnessSwitchResult, switchErr error) map[string]any {
	payload := crossHarnessResultFields(inst, r)
	payload["status"], payload["pending"] = "failed", r.Pending
	payload["recovery_required"] = r.TargetCreated || errors.Is(switchErr, session.ErrCrossHarnessRecoveryRequired)
	return payload
}

func crossHarnessSupersededBy(inst *session.Instance, result *session.CrossHarnessSwitchResult) string {
	if inst == nil || result == nil || !result.TargetReady {
		return ""
	}
	if inst.SupersededByThreadSafe() != "" {
		return inst.SupersededByThreadSafe()
	}
	return crossHarnessTargetID(result)
}

func crossHarnessTargetTool(result *session.CrossHarnessSwitchResult, fallback string) string {
	if result == nil || result.Target == nil {
		return fallback
	}
	return result.Target.Tool
}

func crossHarnessPresentationStatus(result *session.CrossHarnessSwitchResult) string {
	if result == nil {
		return "failed"
	}
	if result.Pending {
		return "pending"
	}
	return switchPresentationStatus(result.TargetCreated, result.TargetReady)
}

func readinessPresentation(ready bool) string {
	if ready {
		return "ready"
	}
	return "pending"
}
