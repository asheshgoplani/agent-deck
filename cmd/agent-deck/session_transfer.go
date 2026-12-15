package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

const maxTransferImportBytes = 1 << 30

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
	info := session.ProbeTransferInfo(inst)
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
	cancelBusy := fs.Bool("cancel-busy", false, "Confirm cancelling an active turn or shell command before stopping")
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
	storage, instances, groups, err := loadSessionData(profile)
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
	if inst.IsSSH() {
		out.Error(fmt.Sprintf("session %q is an SSH-wrapper session and cannot be exported across hosts", inst.Title), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	info := session.ProbeTransferInfo(inst)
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
	if *stop && info.Running {
		if err := session.StopSessionForTransfer(storage, inst, info); err != nil {
			out.Error(err.Error(), ErrCodeInvalidOperation)
			exitCLI(1)
		}
	}
	bundle, err := session.BuildSessionTransferBundle(storage, inst, instances, groups, info.Running)
	if err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	if !*jsonOutput {
		out.Success(fmt.Sprintf("Exported session: %s", inst.Title), nil)
		return
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(bundle); err != nil {
		fmt.Fprintf(os.Stderr, "Error: failed to encode session transfer bundle: %v\n", err)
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
	if len(payload) > maxTransferImportBytes {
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
	out.Success(fmt.Sprintf("Imported session: %s", result.Title), result)
}
