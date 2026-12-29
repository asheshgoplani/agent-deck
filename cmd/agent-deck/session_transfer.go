package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

const maxTransferImportBytes = session.MaxSessionTransferBundleBytes

func transferActivityDescription(info session.SessionTransferInfo) string {
	if info.Activity == "shell" {
		return "is running a shell command"
	}
	return "is mid-turn"
}

func transferBusyData(info session.SessionTransferInfo) map[string]interface{} {
	return map[string]interface{}{
		"session_id": info.ID,
		"id":         info.ID,
		"title":      info.Title,
		"tool":       info.Tool,
		"status":     info.Status,
		"running":    info.Running,
		"busy":       info.Busy,
		"activity":   info.Activity,
	}
}

// handleSessionTransferInfo implements the remote/local preflight query used
// before moving a session across the local/remote boundary.
func handleSessionTransferInfo(profile string, args []string) {
	fs := flag.NewFlagSet("session transfer-info", flag.ContinueOnError)
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	quiet := fs.Bool("quiet", false, "Minimal output")
	quietShort := fs.Bool("q", false, "Minimal output (short)")
	fs.Usage = func() {
		fmt.Println("Usage: agent-deck session transfer-info <id|title> [options]")
		fmt.Println()
		fmt.Println("Report whether a session is running and whether it has an active turn or shell command.")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
	}
	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}
	if fs.NArg() < 1 {
		fs.Usage()
		exitCLI(1)
	}
	out := NewCLIOutput(*jsonOutput, *quiet || *quietShort)
	storage, instances, _, err := loadSessionData(profile)
	if err != nil {
		out.Error(err.Error(), ErrCodeNotFound)
		exitCLI(1)
	}
	defer storage.Close()
	inst, errMsg, errCode := ResolveSession(fs.Arg(0), instances)
	if inst == nil {
		out.Error(errMsg, errCode)
		if errCode == ErrCodeNotFound {
			exitCLI(2)
		}
		exitCLI(1)
		return
	}
	info, err := session.ProbeTransferInfo(inst, instances)
	if err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	message := fmt.Sprintf("%s: %s", info.Title, info.Status)
	if info.Busy {
		message = fmt.Sprintf("%s: %s", info.Title, transferActivityDescription(info))
	}
	out.Success(message, info)
}

// handleSessionTransferExport writes one session's portable bundle to stdout.
func handleSessionTransferExport(profile string, args []string) {
	fs := flag.NewFlagSet("session transfer-export", flag.ContinueOnError)
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	quiet := fs.Bool("quiet", false, "Minimal output")
	quietShort := fs.Bool("q", false, "Minimal output (short)")
	stop := fs.Bool("stop", false, "Stop the source session before exporting it")
	expectedID := fs.String("expected-id", "", "Require this exact session ID before stopping or exporting")
	cancelBusy := fs.Bool("cancel-busy", false, "Confirm cancelling an active turn or shell command before stopping")
	transferIDFlag := fs.String("transfer-id", "", "Use this transfer id for import idempotency (generated when empty)")
	maxArtifacts := fs.Int("max-artifacts", 0, "Destination-approved artifact count limit (0 = source limits)")
	maxArtifactBytes := fs.Int64("max-artifact-bytes", 0, "Destination-approved per-file byte limit (0 = source limits)")
	maxTotalArtifactBytes := fs.Int64("max-total-artifact-bytes", 0, "Destination-approved total byte limit (0 = source limits)")
	fs.Usage = func() {
		fmt.Println("Usage: agent-deck session transfer-export <id|title> --json [--stop] [--cancel-busy]")
		fmt.Println()
		fmt.Println("Export a session as a portable JSON bundle for moving it to another host.")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
	}
	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}
	if fs.NArg() != 1 {
		fs.Usage()
		exitCLI(1)
	}
	out := NewCLIOutput(*jsonOutput, *quiet || *quietShort)
	if !*jsonOutput {
		out.Error("session transfer-export requires --json so the bundle is written to stdout", ErrCodeInvalidOperation)
		exitCLI(1)
	}
	transferID := strings.TrimSpace(*transferIDFlag)
	if transferID == "" {
		transferID = session.NewSessionTransferID()
	} else if err := session.ValidateSessionTransferID(transferID); err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	storage, instances, _, err := loadSessionData(profile)
	if err != nil {
		out.Error(err.Error(), ErrCodeNotFound)
		exitCLI(1)
	}
	defer storage.Close()
	inst, errMsg, errCode := ResolveSession(fs.Arg(0), instances)
	if inst == nil {
		out.Error(errMsg, errCode)
		if errCode == ErrCodeNotFound {
			exitCLI(2)
		}
		exitCLI(1)
		return
	}
	if *expectedID != "" && inst.ID != *expectedID {
		out.Error(fmt.Sprintf("expected session %q is no longer available", *expectedID), ErrCodeNotFound)
		exitCLI(2)
	}
	if inst.IsSSH() {
		out.Error(fmt.Sprintf("session %q is an SSH-wrapper session and cannot be exported across hosts", inst.Title), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	release, err := session.LockSessionForTransfer(inst.ID)
	if err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	defer release()
	var groups []*session.GroupData
	storage, instances, groups, err = loadSessionData(profile)
	if err != nil {
		out.Error(err.Error(), ErrCodeNotFound)
		exitCLI(1)
	}
	defer storage.Close()
	inst = findTransferSessionByID(instances, inst.ID)
	if inst == nil {
		out.Error("session disappeared while preparing export", ErrCodeNotFound)
		exitCLI(1)
	}
	if inst.IsSSH() {
		out.Error(fmt.Sprintf("session %q is an SSH-wrapper session and cannot be exported across hosts", inst.Title), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	info, err := session.ProbeTransferInfo(inst, instances)
	if err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	if info.Running && info.Busy && !*cancelBusy {
		out.ErrorWithData(
			fmt.Sprintf("session %q %s; pass --cancel-busy to cancel it and move", inst.Title, transferActivityDescription(info)),
			ErrCodeSessionBusy, transferBusyData(info))
		exitCLI(1)
	}
	if info.Running && !*stop {
		out.Error(fmt.Sprintf("session %q is running; pass --stop to stop it before exporting", inst.Title), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	var approvedLimits *session.SessionTransferPreflightResult
	if *maxArtifacts > 0 || *maxArtifactBytes > 0 || *maxTotalArtifactBytes > 0 {
		limits := session.TransferArtifactLimits()
		if *maxArtifacts < 0 || *maxArtifactBytes < 0 || *maxTotalArtifactBytes < 0 {
			out.Error("transfer limits must not be negative", ErrCodeInvalidOperation)
			exitCLI(1)
		}
		if *maxArtifacts > 0 && *maxArtifacts < limits.MaxArtifacts {
			limits.MaxArtifacts = *maxArtifacts
		}
		if *maxArtifactBytes > 0 && *maxArtifactBytes < limits.MaxArtifactBytes {
			limits.MaxArtifactBytes = *maxArtifactBytes
		}
		if *maxTotalArtifactBytes > 0 && *maxTotalArtifactBytes < limits.MaxTotalArtifactBytes {
			limits.MaxTotalArtifactBytes = *maxTotalArtifactBytes
		}
		approvedLimits = &limits
	}
	if err := session.CheckTransferSourceLimits(info, approvedLimits); err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	if err := session.ExportSessionTransferLocked(storage, inst, instances, groups, info, transferID, *stop, os.Stdout); err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
}

// handleSessionTransferImport reads a portable bundle from stdin and installs
// it into the local profile registry.
func handleSessionTransferImport(profile string, args []string) {
	fs := flag.NewFlagSet("session transfer-import", flag.ContinueOnError)
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	quiet := fs.Bool("quiet", false, "Minimal output")
	quietShort := fs.Bool("q", false, "Minimal output (short)")
	fs.Usage = func() {
		fmt.Println("Usage: agent-deck session transfer-import [--json] < bundle.json")
		fmt.Println()
		fmt.Println("Import a session bundle from stdin into this host's session registry.")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
	}
	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}
	out := NewCLIOutput(*jsonOutput, *quiet || *quietShort)
	payload, err := io.ReadAll(io.LimitReader(os.Stdin, maxTransferImportBytes+1))
	if err != nil {
		out.Error(fmt.Sprintf("read session transfer bundle: %v", err), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	if int64(len(payload)) > maxTransferImportBytes {
		out.Error("session transfer bundle is too large", ErrCodeInvalidOperation)
		exitCLI(1)
	}
	var bundle session.SessionTransferBundle
	if err := json.Unmarshal(payload, &bundle); err != nil {
		out.Error(fmt.Sprintf("invalid session transfer bundle: %v", err), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	storage, err := session.NewStorageWithProfile(profile)
	if err != nil {
		out.Error(fmt.Sprintf("open session storage: %v", err), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	defer storage.Close()
	result, err := session.ImportSessionTransferBundle(storage, &bundle)
	if err != nil {
		message := strings.TrimSpace(err.Error())
		if message == "" {
			message = "import session transfer failed"
		}
		out.Error(message, ErrCodeInvalidOperation)
		exitCLI(1)
	}
	if !*jsonOutput {
		for _, warning := range result.Warnings {
			fmt.Fprintf(os.Stderr, "Warning: %s\n", warning)
		}
	}
	out.Success(fmt.Sprintf("Imported session: %s", result.Title), result)
}

// handleSessionTransferPreflight validates whether this host can accept the
// move described on stdin without installing files or changing state.
func handleSessionTransferPreflight(profile string, args []string) {
	fs := flag.NewFlagSet("session transfer-preflight", flag.ContinueOnError)
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	quiet := fs.Bool("quiet", false, "Minimal output")
	quietShort := fs.Bool("q", false, "Minimal output (short)")
	fs.Usage = func() {
		fmt.Println("Usage: agent-deck session transfer-preflight --json < preflight.json")
		fmt.Println()
		fmt.Println("Check whether this host can receive a session move before the source is stopped.")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
	}
	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}
	out := NewCLIOutput(*jsonOutput, *quiet || *quietShort)
	payload, err := io.ReadAll(io.LimitReader(os.Stdin, (1<<20)+1))
	if err != nil {
		out.Error(fmt.Sprintf("read session transfer preflight: %v", err), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	if len(payload) > 1<<20 {
		out.Error("session transfer preflight is too large", ErrCodeInvalidOperation)
		exitCLI(1)
	}
	var preflight session.SessionTransferPreflight
	if err := json.Unmarshal(payload, &preflight); err != nil {
		out.Error(fmt.Sprintf("invalid session transfer preflight: %v", err), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	storage, err := session.NewStorageWithProfile(profile)
	if err != nil {
		out.Error(fmt.Sprintf("open session storage: %v", err), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	defer storage.Close()
	result, err := session.PreflightSessionTransferImport(storage, &preflight)
	if err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	out.Success("Ready to receive moved session", result)
}

func findTransferSessionByID(instances []*session.Instance, id string) *session.Instance {
	for _, inst := range instances {
		if inst != nil && inst.ID == id {
			return inst
		}
	}
	return nil
}

// handleSessionTransferCleanup removes a remote move source only when it is
// still the same stopped generation that was exported.
func handleSessionTransferCleanup(profile string, args []string) {
	fs := flag.NewFlagSet("session transfer-cleanup", flag.ContinueOnError)
	restore := fs.Bool("restore", false, "Restart the source stopped by this failed transfer instead of deleting it (omit generation)")
	fingerprint := fs.String("fingerprint", "", "Destination-confirmed transfer fingerprint (required for removal)")
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	quiet := fs.Bool("quiet", false, "Minimal output")
	quietShort := fs.Bool("q", false, "Minimal output (short)")
	fs.Usage = func() {
		fmt.Println("Usage: agent-deck session transfer-cleanup <session-id> <transfer-id> <source-generation> --fingerprint <hash> [options]")
		fmt.Println("       agent-deck session transfer-cleanup <session-id> <transfer-id> --restore [options]")
		fmt.Println()
		fmt.Println("Remove a transferred source row if it is still the same stopped source generation.")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
	}
	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}
	if (*restore && (fs.NArg() != 2 || *fingerprint != "")) || (!*restore && (fs.NArg() != 3 || *fingerprint == "")) {
		fs.Usage()
		exitCLI(1)
	}
	out := NewCLIOutput(*jsonOutput, *quiet || *quietShort)
	storage, err := session.NewStorageWithProfile(profile)
	if err != nil {
		out.Error(fmt.Sprintf("open session storage: %v", err), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	defer storage.Close()
	if *restore {
		if err := session.RestoreTransferredSource(storage, fs.Arg(0), fs.Arg(1)); err != nil {
			out.Error(err.Error(), ErrCodeInvalidOperation)
			exitCLI(1)
		}
		out.Success("Restored transferred source session", map[string]bool{"restored": true})
		return
	}
	generation, err := strconv.ParseUint(fs.Arg(2), 10, 64)
	if err != nil {
		out.Error("invalid source generation", ErrCodeInvalidOperation)
		exitCLI(1)
	}
	result, err := session.CleanupTransferredSource(storage, fs.Arg(0), fs.Arg(1), generation, *fingerprint)
	if err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	message := "Removed transferred source session"
	switch {
	case result.AlreadyGone:
		message = "Transferred source session was already gone"
	case !result.Removed:
		message = "Kept transferred source session: " + result.Reason
	}
	out.Success(message, result)
}

// handleSessionTransferStatus reports whether a transfer id committed the
// destination session, used to resolve an ambiguous import response.
func handleSessionTransferStatus(profile string, args []string) {
	fs := flag.NewFlagSet("session transfer-status", flag.ContinueOnError)
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	quiet := fs.Bool("quiet", false, "Minimal output")
	quietShort := fs.Bool("q", false, "Minimal output (short)")
	fs.Usage = func() {
		fmt.Println("Usage: agent-deck session transfer-status <transfer-id> <session-id> [options]")
		fmt.Println()
		fmt.Println("Report whether a session move committed its destination row.")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
	}
	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}
	if fs.NArg() != 2 {
		fs.Usage()
		exitCLI(1)
	}
	out := NewCLIOutput(*jsonOutput, *quiet || *quietShort)
	storage, err := session.NewStorageWithProfile(profile)
	if err != nil {
		out.Error(fmt.Sprintf("open session storage: %v", err), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	defer storage.Close()
	result, err := session.SessionTransferStatus(storage, fs.Arg(0), fs.Arg(1))
	if err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	message := fmt.Sprintf("No imported session for transfer %s", fs.Arg(0))
	if result.Found {
		message = fmt.Sprintf("Imported session: %s", result.Title)
	}
	out.Success(message, result)
}
