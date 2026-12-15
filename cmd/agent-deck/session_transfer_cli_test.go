package main

import (
	"encoding/json"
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
