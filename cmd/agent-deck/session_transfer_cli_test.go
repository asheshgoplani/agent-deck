package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func TestSessionTransferCLI_RoundTrip(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	home := t.TempDir()
	project := filepath.Join(home, "project")
	bootstrapProfile(t, home, "src")
	bootstrapProfile(t, home, "dst")
	id := addInProfile(t, home, "src", "cli-transfer", project)

	infoOut, infoErr, code := runAgentDeck(t, home,
		"-p", "src", "session", "transfer-info", id, "--json")
	if code != 0 {
		t.Fatalf("transfer-info failed: code=%d\nstdout: %s\nstderr: %s", code, infoOut, infoErr)
	}
	var info session.SessionTransferInfo
	if err := json.Unmarshal([]byte(infoOut), &info); err != nil {
		t.Fatalf("parse transfer-info: %v\nstdout: %s", err, infoOut)
	}
	if info.ID != id || info.Title != "cli-transfer" || info.Busy || info.Running {
		t.Fatalf("transfer-info = %+v", info)
	}

	bundleOut, bundleErr, code := runAgentDeck(t, home,
		"-p", "src", "session", "transfer-export", id, "--json", "--stop")
	if code != 0 {
		t.Fatalf("transfer-export failed: code=%d\nstdout: %s\nstderr: %s", code, bundleOut, bundleErr)
	}
	var bundle session.SessionTransferBundle
	if err := json.Unmarshal([]byte(bundleOut), &bundle); err != nil {
		t.Fatalf("parse transfer-export: %v\nstdout: %s", err, bundleOut)
	}
	if bundle.Version != session.SessionTransferBundleVersion || bundle.Session == nil || bundle.Session.ID != id {
		t.Fatalf("exported bundle = %+v", bundle)
	}

	importOut, importErr, code := runAgentDeckStdin(t, home, bundleOut,
		"-p", "dst", "session", "transfer-import", "--json")
	if code != 0 {
		t.Fatalf("transfer-import failed: code=%d\nstdout: %s\nstderr: %s", code, importOut, importErr)
	}
	var result session.SessionTransferResult
	if err := json.Unmarshal([]byte(importOut), &result); err != nil {
		t.Fatalf("parse transfer-import: %v\nstdout: %s", err, importOut)
	}
	if !result.Success || result.ID != id || result.Title != "cli-transfer" {
		t.Fatalf("import result = %+v", result)
	}
	dstList := listJSONForProfile(t, home, "dst")
	if !strings.Contains(dstList, id) || !strings.Contains(dstList, "cli-transfer") {
		t.Fatalf("destination list missing imported session:\n%s", dstList)
	}
}

func TestSessionMoveToRemoteRefusesMissingRemote(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	home := t.TempDir()
	bootstrapProfile(t, home, "src")
	id := addInProfile(t, home, "src", "missing-remote", filepath.Join(home, "proj"))
	stdout, stderr, code := runAgentDeck(t, home,
		"-p", "src", "session", "move", id, "--to-remote", "ghost", "--json")
	if code == 0 {
		t.Fatalf("expected failure for unknown remote; stdout=%s", stdout)
	}
	combined := strings.ToLower(stdout + stderr)
	if !strings.Contains(combined, "ghost") || !strings.Contains(combined, "not configured") {
		t.Fatalf("error should name the missing remote: stdout=%s stderr=%s", stdout, stderr)
	}
}

func TestSessionTransferExportRequiresExactSourceBeforeStopping(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	home := t.TempDir()
	bootstrapProfile(t, home, "src")
	const missingID = "vanished-session-12345"
	id := addInProfile(t, home, "src", missingID, filepath.Join(home, "project"))
	out, stderr, code := runAgentDeck(t, home, "-p", "src", "session", "transfer-export", missingID, "--stop", "--json", "--expected-id", missingID)
	if code == 0 || !strings.Contains(out, "expected session") || strings.Contains(out, `"id": "`+id+`"`) {
		t.Fatalf("export of missing id resolved a title or did not check the expected id: %d %s %s", code, out, stderr)
	}
}

func TestSessionTransferExportRequiresJSONBeforeStopping(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	home := t.TempDir()
	bootstrapProfile(t, home, "src")
	id := addInProfile(t, home, "src", "export-json-required", filepath.Join(home, "proj"))
	stdout, stderr, code := runAgentDeck(t, home,
		"-p", "src", "session", "transfer-export", id, "--stop")
	if code == 0 {
		t.Fatalf("transfer-export without --json unexpectedly succeeded: stdout=%s stderr=%s", stdout, stderr)
	}
	if !strings.Contains(strings.ToLower(stdout+stderr), "--json") {
		t.Fatalf("error should mention --json: stdout=%s stderr=%s", stdout, stderr)
	}
	list := listJSONForProfile(t, home, "src")
	if !strings.Contains(list, id) {
		t.Fatalf("source session disappeared after refused export:\n%s", list)
	}
}

func TestSessionTransferImportPrintsWarningsInHumanMode(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	home := t.TempDir()
	bootstrapProfile(t, home, "dst")
	project := filepath.Join(home, "proj")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	bundle := session.SessionTransferBundle{
		Version:    session.SessionTransferBundleVersion,
		TransferID: "transfer-cli-warning-1",
		Warnings:   []string{"conversation history was not transferred"},
		Session: &session.InstanceData{
			ID:          "cli-warning-session-1",
			Title:       "warning import",
			ProjectPath: project,
			GroupPath:   "work",
			Tool:        "shell",
		},
	}
	payload, err := json.Marshal(bundle)
	if err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code := runAgentDeckStdin(t, home, string(payload),
		"-p", "dst", "session", "transfer-import")
	if code != 0 {
		t.Fatalf("human import failed: code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "Warning:") || !strings.Contains(stderr, "conversation history was not transferred") {
		t.Fatalf("human import warning missing from stderr: %q", stderr)
	}
	if !strings.Contains(stdout, "Imported session") {
		t.Fatalf("human import success missing from stdout: %q", stdout)
	}
}

func TestSessionTransferPreflightAndStatusCLI(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	home := t.TempDir()
	bootstrapProfile(t, home, "dst")
	project := filepath.Join(home, "proj")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	transferID := "transfer-cli-preflight-1"
	sessionID := "cli-preflight-session-1"
	preflight, err := json.Marshal(session.SessionTransferPreflight{
		TransferID: transferID, SessionID: sessionID, Title: "preflight test",
		ProjectPath: project, GroupPath: "work", Tool: "shell",
	})
	if err != nil {
		t.Fatal(err)
	}
	out, stderr, code := runAgentDeckStdin(t, home, string(preflight),
		"-p", "dst", "session", "transfer-preflight", "--json")
	if code != 0 {
		t.Fatalf("transfer-preflight failed: code=%d stdout=%s stderr=%s", code, out, stderr)
	}
	var ready session.SessionTransferPreflightResult
	if err := json.Unmarshal([]byte(out), &ready); err != nil || !ready.Ready || ready.MaxArtifacts == 0 {
		t.Fatalf("preflight result = %+v, err %v, raw %s", ready, err, out)
	}
	out, stderr, code = runAgentDeck(t, home,
		"-p", "dst", "session", "transfer-status", transferID, sessionID, "--json")
	if code != 0 {
		t.Fatalf("transfer-status not found failed: code=%d stdout=%s stderr=%s", code, out, stderr)
	}
	var status session.SessionTransferStatusResult
	if err := json.Unmarshal([]byte(out), &status); err != nil || status.Found {
		t.Fatalf("pre-import status = %+v, err %v", status, err)
	}
	bundle, err := json.Marshal(session.SessionTransferBundle{
		Version:    session.SessionTransferBundleVersion,
		TransferID: transferID,
		Session: &session.InstanceData{
			ID: sessionID, Title: "preflight test", ProjectPath: project,
			GroupPath: "work", Tool: "shell",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out, stderr, code = runAgentDeckStdin(t, home, string(bundle),
		"-p", "dst", "session", "transfer-import", "--json"); code != 0 {
		t.Fatalf("import failed: code=%d stdout=%s stderr=%s", code, out, stderr)
	}
	out, stderr, code = runAgentDeck(t, home,
		"-p", "dst", "session", "transfer-status", transferID, sessionID, "--json")
	if code != 0 {
		t.Fatalf("transfer-status after import failed: code=%d stdout=%s stderr=%s", code, out, stderr)
	}
	if err := json.Unmarshal([]byte(out), &status); err != nil || !status.Found || status.ID != sessionID || status.TransferID != transferID {
		t.Fatalf("post-import status = %+v, err %v, raw %s", status, err, out)
	}
}

func TestSessionMoveFromRemoteRefusesMissingRemote(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	home := t.TempDir()
	bootstrapProfile(t, home, "dst")
	stdout, stderr, code := runAgentDeck(t, home,
		"-p", "dst", "session", "move", "some-session", "--from-remote", "ghost", "--json")
	if code == 0 {
		t.Fatalf("expected failure for unknown remote; stdout=%s", stdout)
	}
	combined := strings.ToLower(stdout + stderr)
	if !strings.Contains(combined, "ghost") || !strings.Contains(combined, "not configured") {
		t.Fatalf("error should name the missing remote: stdout=%s stderr=%s", stdout, stderr)
	}
}

func TestSessionTransferCleanupCLI(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	home := t.TempDir()
	bootstrapProfile(t, home, "src")
	id := addInProfile(t, home, "src", "cleanup-cli", filepath.Join(home, "proj"))
	bootstrapProfile(t, home, "dst")
	bundle, stderr, code := runAgentDeck(t, home,
		"-p", "src", "session", "transfer-export", id, "--stop", "--json", "--transfer-id", "transfer-cli-cleanup-1")
	if code != 0 {
		t.Fatalf("transfer-export failed: code=%d stdout=%s stderr=%s", code, bundle, stderr)
	}
	out, stderr, code := runAgentDeckStdin(t, home, bundle, "-p", "dst", "session", "transfer-import", "--json")
	var receipt session.SessionTransferResult
	if code != 0 || json.Unmarshal([]byte(out), &receipt) != nil || receipt.Fingerprint == "" {
		t.Fatalf("transfer-import failed: code=%d stdout=%s stderr=%s", code, out, stderr)
	}
	out, stderr, code = runAgentDeck(t, home,
		"-p", "src", "session", "transfer-cleanup", id, "transfer-cli-cleanup-1", "0", "--fingerprint", receipt.Fingerprint, "--json")
	if code != 0 {
		t.Fatalf("transfer-cleanup failed: code=%d stdout=%s stderr=%s", code, out, stderr)
	}
	var result session.SessionTransferCleanupResult
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("parse transfer-cleanup: %v\nstdout: %s", err, out)
	}
	if !result.Success || !result.Removed {
		t.Fatalf("cleanup result = %+v", result)
	}
	if list := listJSONForProfile(t, home, "src"); strings.Contains(list, id) {
		t.Fatalf("cleanup left source session:\n%s", list)
	}
}

func TestSessionMoveTransferIDFlagValidation(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	home := t.TempDir()
	bootstrapProfile(t, home, "src")
	id := addInProfile(t, home, "src", "transfer-id-cli", filepath.Join(home, "proj"))
	stdout, stderr, code := runAgentDeck(t, home,
		"-p", "src", "session", "move", id, "--to-remote", "ghost", "--transfer-id", "bad")
	if code == 0 || !strings.Contains(strings.ToLower(stdout+stderr), "invalid transfer id") {
		t.Fatalf("invalid --transfer-id: code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
	stdout, stderr, code = runAgentDeck(t, home,
		"-p", "src", "session", "move", id, "--transfer-id", "transfer-cli-valid-1")
	if code == 0 || !strings.Contains(strings.ToLower(stdout+stderr), "only valid with") {
		t.Fatalf("--transfer-id without remote: code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
}
