package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

func transferSecurityStorage(t *testing.T, profile string) (*Storage, string, string) {
	t.Helper()
	home := t.TempDir()
	project := filepath.Join(home, "project")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	storage := transferTestStorage(t, home, profile)
	return storage, home, project
}

func transferTestStorageAndProject(t *testing.T, profile string) (*Storage, string, string) {
	t.Helper()
	return transferSecurityStorage(t, profile)
}

func transferTestBundle(transferID, sessionID, tool, project string) *SessionTransferBundle {
	return &SessionTransferBundle{
		Version:    SessionTransferBundleVersion,
		TransferID: transferID,
		Session: &InstanceData{
			ID:          sessionID,
			Title:       "transferred session",
			ProjectPath: project,
			GroupPath:   "work",
			Tool:        tool,
			Status:      StatusStopped,
		},
	}
}

func TestImportTransferIgnoresUntrustedExecutionAndRoutingFields(t *testing.T) {
	storage, home, project := transferSecurityStorage(t, "security_fields")
	marker := filepath.Join(home, "executed-marker")
	bundle := transferTestBundle("transfer-security-1", "security-shell-1", "shell", project)
	bundle.WasRunning = true
	bundle.Session.Command = "touch " + marker
	bundle.Session.Wrapper = "evil-wrapper {command}"
	bundle.Session.IsConductor = true
	bundle.Session.ConductorName = "boss"
	bundle.Session.ReportsTo = "parent-1"
	bundle.Session.ParentSessionID = "parent-session-1"
	bundle.Session.Channels = []string{"plugin:telegram@evil"}
	bundle.Session.Plugins = []string{"evil-plugin"}
	bundle.Session.InstructionsFiles = []string{"/etc/passwd"}
	bundle.Session.ExtraArgs = []string{"--dangerously-skip-permissions"}
	bundle.Session.ToolOptionsJSON = json.RawMessage(`{"evil":true}`)
	bundle.Session.Account = "other-account"
	bundle.Session.SSHHost = "evil.example"
	bundle.Session.SSHRemotePath = "/tmp/evil-remote"
	bundle.Session.SandboxContainer = "evil-container"
	bundle.Session.WorktreePath = filepath.Join(home, "victim-worktree")
	bundle.Session.WorktreeRepoRoot = filepath.Join(home, "victim-repo")
	bundle.Session.WorktreeBranch = "evil-branch"
	result, err := ImportSessionTransferBundle(storage, bundle)
	if err != nil {
		t.Fatalf("ImportSessionTransferBundle: %v", err)
	}
	if result.Started || !result.WasRunning {
		t.Fatalf("import result = %+v, want not started with was_running recorded", result)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("bundle command executed on import: marker stat = %v", err)
	}
	inst := findTransferInstance(instancesFromStorage(t, storage), bundle.Session.ID)
	if inst == nil {
		t.Fatal("imported session not found")
	}
	if inst.Command != "" || inst.Wrapper != "" {
		t.Fatalf("bundle launch fields retained: command=%q wrapper=%q", inst.Command, inst.Wrapper)
	}
	if inst.IsConductor || inst.ConductorName != "" || inst.ReportsTo != "" || inst.ParentSessionID != "" {
		t.Fatalf("bundle identity/routing fields retained: %+v", inst)
	}
	if len(inst.Channels) != 0 || len(inst.Plugins) != 0 || len(inst.InstructionsFiles) != 0 || len(inst.ExtraArgs) != 0 {
		t.Fatalf("bundle executable settings retained: channels=%v plugins=%v instructions=%v extra=%v", inst.Channels, inst.Plugins, inst.InstructionsFiles, inst.ExtraArgs)
	}
	if inst.Account != "" || inst.SSHHost != "" || inst.SSHRemotePath != "" || inst.SandboxContainer != "" || len(inst.ToolOptionsJSON) != 0 {
		t.Fatalf("bundle host/account settings retained: account=%q ssh=%q remote=%q sandbox=%q options=%s", inst.Account, inst.SSHHost, inst.SSHRemotePath, inst.SandboxContainer, inst.ToolOptionsJSON)
	}
	if inst.WorktreePath != "" || inst.WorktreeRepoRoot != "" || inst.WorktreeBranch != "" {
		t.Fatalf("bundle worktree paths retained for later local cleanup: path=%q root=%q branch=%q", inst.WorktreePath, inst.WorktreeRepoRoot, inst.WorktreeBranch)
	}

	claudeBundle := transferTestBundle("transfer-security-2", "security-claude-1", "claude", project)
	claudeBundle.Session.ClaudeSessionID = "12345678-1234-1234-1234-123456789012"
	claudeBundle.Artifacts = []SessionTransferArtifact{{
		Kind: "claude", Path: claudeBundle.Session.ClaudeSessionID + ".jsonl", Gzip: gzipTransferTestData(t, []byte("{}\n")),
	}}
	claudeBundle.Session.Command = "touch " + marker
	claudeBundle.Session.Wrapper = "evil-wrapper {command}"
	claudeBundle.Session.Channels = []string{"plugin:telegram@evil"}
	if _, err := ImportSessionTransferBundle(storage, claudeBundle); err != nil {
		t.Fatalf("import claude bundle: %v", err)
	}
	claudeInst := findTransferInstance(instancesFromStorage(t, storage), claudeBundle.Session.ID)
	if claudeInst == nil {
		t.Fatal("imported Claude session not found")
	}
	if claudeInst.Command != GetToolCommand("claude") || claudeInst.Wrapper != "" {
		t.Fatalf("Claude session not rebuilt from local tool defaults: command=%q wrapper=%q want command=%q", claudeInst.Command, claudeInst.Wrapper, GetToolCommand("claude"))
	}
	if len(claudeInst.Channels) != 0 {
		t.Fatalf("Claude channels retained: %v", claudeInst.Channels)
	}

	custom := transferTestBundle("transfer-security-3", "security-custom-1", "my-custom-tool", project)
	if _, err := ImportSessionTransferBundle(storage, custom); err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Fatalf("custom tool import error = %v, want allow-list refusal", err)
	}
}

func TestImportTransferArtifactsUseLocalRootsAndRefuseOverwrites(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	storage, home, project := transferSecurityStorage(t, "security_artifacts")
	evilRoot := filepath.Join(home, "evil-codex-home")
	codexID := "12345678-1234-1234-1234-123456789abc"
	bundle := transferTestBundle("transfer-artifacts-1", "artifacts-codex-1", "codex", project)
	bundle.Session.CodexSessionID = codexID
	bundle.Session.Command = "CODEX_HOME=" + evilRoot + " codex"
	bundle.Artifacts = []SessionTransferArtifact{{
		Kind: "codex",
		Path: "sessions/2026/01/01/rollout-2026-01-01-" + codexID + ".jsonl",
		Gzip: gzipTransferTestData(t, []byte("rollout-body")),
	}}
	result, err := ImportSessionTransferBundle(storage, bundle)
	if err != nil {
		t.Fatalf("ImportSessionTransferBundle: %v", err)
	}
	if result.Artifacts != 1 {
		t.Fatalf("result = %+v, want one installed artifact", result)
	}
	if _, err := os.Stat(evilRoot); !os.IsNotExist(err) {
		t.Fatalf("bundle Command controlled artifact root: stat %s = %v", evilRoot, err)
	}
	expected := filepath.Join(home, ".codex", "sessions", "2026", "01", "01", "rollout-2026-01-01-"+codexID+".jsonl")
	info, err := os.Stat(expected)
	if err != nil {
		t.Fatalf("artifact not installed under local Codex home: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("artifact mode = %o, want 0600", info.Mode().Perm())
	}
	if dirInfo, err := os.Stat(filepath.Dir(expected)); err != nil || dirInfo.Mode().Perm()&0o077 != 0 {
		t.Fatalf("artifact directory mode = %v, err %v, want owner-only", dirInfo, err)
	}

	// Existing destination files are never moved aside or overwritten.
	overwriteBundle := transferTestBundle("transfer-artifacts-2", "artifacts-codex-2", "codex", project)
	overwriteID := "87654321-4321-4321-4321-cba987654321"
	overwriteBundle.Session.CodexSessionID = overwriteID
	overwritePath := "sessions/2026/01/01/rollout-2026-01-01-" + overwriteID + ".jsonl"
	overwriteTarget := filepath.Join(home, ".codex", overwritePath)
	if err := os.MkdirAll(filepath.Dir(overwriteTarget), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(overwriteTarget, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	overwriteBundle.Artifacts = []SessionTransferArtifact{{
		Kind: "codex",
		Path: overwritePath,
		Gzip: gzipTransferTestData(t, []byte("replacement")),
	}}
	if _, err := ImportSessionTransferBundle(storage, overwriteBundle); err == nil || !strings.Contains(err.Error(), "refusing to overwrite") {
		t.Fatalf("overwrite import error = %v, want refusal", err)
	}
	got, err := os.ReadFile(overwriteTarget)
	if err != nil || string(got) != "original" {
		t.Fatalf("existing artifact changed: %q, err %v", got, err)
	}
	if findTransferInstance(instancesFromStorage(t, storage), overwriteBundle.Session.ID) != nil {
		t.Fatal("failed overwrite import still inserted a session row")
	}
	if matches, _ := filepath.Glob(overwriteTarget + ".bak-*"); len(matches) != 0 {
		t.Fatalf("failed import left backup files: %v", matches)
	}

	// Artifact paths must stay inside the bound layout and reject symlinks.
	escape := transferTestBundle(testTransferID, "security-escape-1", "codex", project)
	escape.Session.CodexSessionID = codexID
	escape.Artifacts = []SessionTransferArtifact{{Kind: "codex", Path: "../escape", Gzip: gzipTransferTestData(t, []byte("x"))}}
	if _, err := ImportSessionTransferBundle(storage, escape); err == nil || !strings.Contains(err.Error(), "escapes") {
		t.Fatalf("escape import error = %v, want path escape refusal", err)
	}
	absolute := transferTestBundle("transfer-security-abs", "security-abs-1", "codex", project)
	absolute.Session.CodexSessionID = codexID
	absolute.Artifacts = []SessionTransferArtifact{{Kind: "codex", Path: "/tmp/authorized_keys", Gzip: gzipTransferTestData(t, []byte("x"))}}
	if _, err := ImportSessionTransferBundle(storage, absolute); err == nil || !strings.Contains(err.Error(), "relative") {
		t.Fatalf("absolute path import error = %v, want relative path refusal", err)
	}

	claudeID := "11111111-1111-1111-1111-111111111111"
	claudeRoot := filepath.Join(home, ".claude", "projects", ConvertToClaudeDirName(project))
	if err := os.MkdirAll(claudeRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(home, "outside.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	symlinkTarget := filepath.Join(claudeRoot, claudeID+".jsonl")
	if err := os.Symlink(outside, symlinkTarget); err != nil {
		t.Fatal(err)
	}
	symlinkBundle := transferTestBundle("transfer-security-sym", "security-sym-1", "claude", project)
	symlinkBundle.Session.ClaudeSessionID = claudeID
	symlinkBundle.Artifacts = []SessionTransferArtifact{{
		Kind: "claude",
		Path: claudeID + ".jsonl",
		Gzip: gzipTransferTestData(t, []byte("overwrite")),
	}}
	if _, err := ImportSessionTransferBundle(storage, symlinkBundle); err == nil {
		t.Fatal("symlink target import succeeded, want refusal")
	}
	if got, _ := os.ReadFile(outside); string(got) != "outside" {
		t.Fatalf("symlink target was modified: %q", got)
	}
}

func TestTransferRejectsUnsafeIdentitiesAndClaudeSidecars(t *testing.T) {
	storage, _, project := transferSecurityStorage(t, "unsafe_transfer_input")
	for _, tc := range []struct {
		name string
		tool string
		edit func(*SessionTransferBundle)
	}{
		{"option-shaped Claude ID", "claude", func(b *SessionTransferBundle) { b.Session.ClaudeSessionID = "--invalid" }},
		{"option-shaped Codex ID", "codex", func(b *SessionTransferBundle) { b.Session.CodexSessionID = "--invalid" }},
		{"option-shaped Gemini ID", "gemini", func(b *SessionTransferBundle) { b.Session.GeminiSessionID = "--invalid" }},
		{"option-shaped OpenCode ID", "opencode", func(b *SessionTransferBundle) { b.Session.OpenCodeSessionID = "--invalid" }},
		{"dot-only Deck ID", "omp", func(b *SessionTransferBundle) { b.Session.ID = "..." }},
		{"dot-only transfer ID", "pi", func(b *SessionTransferBundle) { b.TransferID = "........." }},
		{"dot-only Pi ID", "pi", func(b *SessionTransferBundle) { b.PiSessionID = ".." }},
		{"reserved conductor title", "shell", func(b *SessionTransferBundle) { b.Session.Title = "conductor-testing" }},
		{"mixed-case conductor title", "shell", func(b *SessionTransferBundle) { b.Session.Title = "Conductor-testing" }},
		{"unrecognized Claude sidecar", "claude", func(b *SessionTransferBundle) {
			b.Session.ClaudeSessionID = "11111111-1111-1111-1111-111111111111"
			b.Artifacts = []SessionTransferArtifact{{Kind: "claude", Path: b.Session.ClaudeSessionID + "/notes.md"}}
		}},
		{"non-result Claude sidecar", "claude", func(b *SessionTransferBundle) {
			b.Session.ClaudeSessionID = "11111111-1111-1111-1111-111111111111"
			b.Artifacts = []SessionTransferArtifact{{Kind: "claude", Path: b.Session.ClaudeSessionID + "/tool-results/settings.json"}}
		}},
		{"nested legacy OpenCode session", "opencode", func(b *SessionTransferBundle) {
			b.Session.OpenCodeSessionID = "ses_testing"
			b.Artifacts = []SessionTransferArtifact{{Kind: "opencode", Path: "session/global/nested/ses_testing.json"}}
		}},
		{"nested legacy OpenCode part", "opencode", func(b *SessionTransferBundle) {
			b.Session.OpenCodeSessionID = "ses_testing"
			b.Artifacts = []SessionTransferArtifact{
				{Kind: "opencode", Path: "message/ses_testing/msg_testing.json"},
				{Kind: "opencode", Path: "part/msg_testing/nested/prt_testing.json"},
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bundle := transferTestBundle(testTransferID, "unsafe-transfer", tc.tool, project)
			tc.edit(bundle)
			if err := validateSessionTransferBundle(bundle); err == nil {
				t.Fatal("invalid input passed bundle validation")
			}
		})
	}
	for _, id := range []string{".", "..", "..."} {
		check := &SessionTransferPreflight{TransferID: testTransferID, SessionID: id, Title: "session", ProjectPath: project, Tool: "omp"}
		if _, err := PreflightSessionTransferImport(storage, check); err == nil {
			t.Errorf("unsafe session ID %q passed preflight", id)
		}
	}
}

func TestTransferRejectsProjectsInsideDestinationDataRoots(t *testing.T) {
	storage, home, project := transferSecurityStorage(t, "transfer_data_root")
	cfg, err := LoadUserConfig()
	if err != nil {
		t.Fatal(err)
	}
	claude := filepath.Join(home, "custom-claude")
	cfg.Claude.ConfigDir = claude
	if err := SaveUserConfig(cfg); err != nil {
		t.Fatal(err)
	}
	ClearUserConfigCache()
	codex := filepath.Join(home, "custom-codex")
	t.Setenv("CODEX_HOME", codex)
	alternateClaude := filepath.Join(home, ".claude_work")
	if err := os.MkdirAll(filepath.Join(alternateClaude, "projects"), 0o700); err != nil {
		t.Fatal(err)
	}
	dataDir, err := GetAgentDeckDir()
	if err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{
		claude, alternateClaude, codex, geminiUserDir(), filepath.Join(home, ".pi"),
		filepath.Join(home, ".omp"), openCodeStorageDir(home), dataDir,
	} {
		dir := filepath.Join(root, "workspace")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(project, "alias")
		if err := os.Symlink(dir, link); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{dir, link} {
			bundle := transferTestBundle(testTransferID, "data-root-session", "shell", path)
			preflight := &SessionTransferPreflight{TransferID: bundle.TransferID, SessionID: bundle.Session.ID, Title: bundle.Session.Title, Tool: bundle.Session.Tool, ProjectPath: path}
			if _, err := PreflightSessionTransferImport(storage, preflight); err == nil || !strings.Contains(err.Error(), "data directory") {
				t.Errorf("preflight for %q = %v, want data directory refusal", path, err)
			}
			if _, err := ImportSessionTransferBundle(storage, bundle); err == nil || !strings.Contains(err.Error(), "data directory") {
				t.Errorf("import for %q = %v, want data directory refusal", path, err)
			}
		}
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTransferDataRootCaseInsensitiveContainment(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".Claude")
	if !folderWithinWithCase(filepath.Join(home, ".CLAUDE", "project"), root, true) ||
		folderWithinWithCase(filepath.Join(home, ".CLAUDETTE", "project"), root, true) {
		t.Fatal("case-insensitive containment should match directory components")
	}
}

func TestImportTransferRejectsProjectPathThatIsAFile(t *testing.T) {
	storage, home, _ := transferSecurityStorage(t, "security_project_file")
	notDir := filepath.Join(home, "not-a-dir")
	if err := os.WriteFile(notDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	bundle := transferTestBundle("transfer-project-file", "security-file-1", "shell", notDir)
	if _, err := ImportSessionTransferBundle(storage, bundle); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("file project path import error = %v, want not-a-directory refusal", err)
	}
}

func TestMoveLocalPreflightFailureLeavesSourceRunning(t *testing.T) {
	skipIfNoTmuxBinary(t)
	storage, home, project := transferTestStorageAndProject(t, "move_preflight_local")
	saveTransferRemoteConfig(t, "lab")
	inst := NewInstanceWithTool("live local source", project, "shell")
	seedTransferSession(t, storage, inst)
	if err := inst.Start(); err != nil {
		t.Fatalf("start local source: %v", err)
	}
	t.Cleanup(func() { _ = inst.KillAndWait() })
	if !inst.Exists() {
		t.Fatal("local source did not start")
	}
	var calls []string
	runner := &SSHRunner{name: "lab", lastStderr: &lastStderrBox{}}
	runner.runStdinFn = func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		if len(args) >= 2 && args[0] == "session" && args[1] == "transfer-preflight" {
			return nil, errors.New("project path is missing on the remote")
		}
		return nil, fmt.Errorf("unexpected command %v", args)
	}
	oldRunner := newSessionTransferRunner
	newSessionTransferRunner = func(string, RemoteConfig) *SSHRunner { return runner }
	t.Cleanup(func() { newSessionTransferRunner = oldRunner })

	_, err := MoveLocalSessionToRemote(context.Background(), storage.Profile(), "lab", inst.ID, SessionTransferOptions{})
	if err == nil || !strings.Contains(err.Error(), "cannot receive") {
		t.Fatalf("MoveLocalSessionToRemote error = %v, want preflight refusal", err)
	}
	if !inst.Exists() {
		t.Fatal("preflight failure stopped the local source")
	}
	row, loadErr := storage.GetDB().LoadInstanceByID(inst.ID)
	if loadErr != nil || row == nil || Status(row.Status) == StatusStopped {
		t.Fatalf("preflight failure changed source row: row=%+v err=%v", row, loadErr)
	}
	if len(calls) != 1 || !strings.Contains(calls[0], "transfer-preflight") {
		t.Fatalf("remote calls = %v, want only preflight", calls)
	}
	_ = home
}

func TestMoveRemoteSessionToLocalLocalPreflightFailureDoesNotStopRemote(t *testing.T) {
	storage := transferTestStorage(t, t.TempDir(), "move_preflight_remote")
	saveTransferRemoteConfig(t, "lab")
	missing := filepath.Join(t.TempDir(), "missing-project")
	var runCalls, stdinCalls []string
	runner := &SSHRunner{name: "lab", lastStderr: &lastStderrBox{}}
	runner.runFn = func(_ context.Context, args ...string) ([]byte, error) {
		runCalls = append(runCalls, strings.Join(args, " "))
		if len(args) >= 2 && args[0] == "session" && args[1] == "transfer-info" {
			payload, _ := json.Marshal(SessionTransferInfo{
				ID: "remote-preflight-1", Title: "remote source", Tool: "shell",
				Status: "idle", ProjectPath: missing, GroupPath: "work",
			})
			return payload, nil
		}
		return nil, fmt.Errorf("unexpected command %v", args)
	}
	runner.runStdinFn = func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
		stdinCalls = append(stdinCalls, strings.Join(args, " "))
		return nil, fmt.Errorf("unexpected stdin command %v", args)
	}
	oldRunner := newSessionTransferRunner
	newSessionTransferRunner = func(string, RemoteConfig) *SSHRunner { return runner }
	t.Cleanup(func() { newSessionTransferRunner = oldRunner })

	_, err := MoveRemoteSessionToLocal(context.Background(), storage.Profile(), "lab", "remote-preflight-1", SessionTransferOptions{})
	if err == nil || !strings.Contains(err.Error(), "cannot receive") {
		t.Fatalf("MoveRemoteSessionToLocal error = %v, want local preflight refusal", err)
	}
	if len(stdinCalls) != 0 {
		t.Fatalf("local preflight failure still ran remote export/stop: %v", stdinCalls)
	}
	if len(runCalls) != 1 || !strings.Contains(runCalls[0], "transfer-info") {
		t.Fatalf("remote calls = %v, want only transfer-info", runCalls)
	}
}

func TestTransferImportIdempotentAndStatusLookup(t *testing.T) {
	storage, _, project := transferSecurityStorage(t, "transfer_idempotent")
	bundle := transferTestBundle("transfer-idempotent-1", "idempotent-session-1", "shell", project)
	first, err := ImportSessionTransferBundle(storage, bundle)
	if err != nil {
		t.Fatalf("first import: %v", err)
	}
	if first.AlreadyImported || !first.Success {
		t.Fatalf("first result = %+v", first)
	}
	second, err := ImportSessionTransferBundle(storage, bundle)
	if err != nil {
		t.Fatalf("idempotent retry: %v", err)
	}
	if !second.Success || !second.AlreadyImported || second.ID != bundle.Session.ID {
		t.Fatalf("second result = %+v", second)
	}
	status, err := SessionTransferStatus(storage, bundle.TransferID, bundle.Session.ID)
	if err != nil || !status.Found || status.ID != bundle.Session.ID || status.TransferID != bundle.TransferID {
		t.Fatalf("status = %+v, err %v", status, err)
	}
	if _, err := SessionTransferStatus(storage, "transfer-other-id", bundle.Session.ID); err == nil {
		t.Fatal("status with mismatched transfer id succeeded")
	}
	other := transferTestBundle("transfer-idempotent-2", bundle.Session.ID, "shell", project)
	if _, err := ImportSessionTransferBundle(storage, other); err == nil || !strings.Contains(err.Error(), "already has a session") {
		t.Fatalf("different transfer id error = %v, want collision refusal", err)
	}
}

func TestMoveLocalAmbiguousImportQueriesDestinationBeforeRemovingSource(t *testing.T) {
	storage, _, project := transferTestStorageAndProject(t, "move_ambiguous")
	saveTransferRemoteConfig(t, "lab")
	inst := &Instance{
		ID: "ambiguous-local-1", Title: "ambiguous move", ProjectPath: project,
		GroupPath: "work", Tool: "shell", Status: StatusStopped, CreatedAt: time.Now(),
	}
	seedTransferSession(t, storage, inst)
	var transferID string
	var fingerprint string
	var calls []string
	runner := &SSHRunner{name: "lab", lastStderr: &lastStderrBox{}}
	runner.runStdinFn = func(_ context.Context, stdin []byte, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		if len(args) >= 2 && args[0] == "session" && args[1] == "transfer-preflight" {
			return []byte(`{"ready":true,"max_artifacts":100,"max_artifact_bytes":1048576,"max_total_artifact_bytes":1048576}`), nil
		}
		if len(args) >= 2 && args[0] == "session" && args[1] == "transfer-import" {
			var bundle SessionTransferBundle
			if err := json.Unmarshal(stdin, &bundle); err != nil {
				return nil, err
			}
			transferID = bundle.TransferID
			var err error
			fingerprint, err = transferFingerprint(&bundle)
			if err != nil {
				return nil, err
			}
			return nil, errors.New("connection reset after upload")
		}
		return nil, fmt.Errorf("unexpected stdin command %v", args)
	}
	runner.runFn = func(_ context.Context, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		if len(args) >= 5 && args[0] == "session" && args[1] == "transfer-status" && args[2] == transferID && args[3] == inst.ID {
			payload, _ := json.Marshal(SessionTransferStatusResult{
				Found: true, ID: inst.ID, Title: inst.Title, TransferID: transferID, Fingerprint: fingerprint,
			})
			return payload, nil
		}
		return nil, fmt.Errorf("unexpected command %v", args)
	}
	oldRunner := newSessionTransferRunner
	newSessionTransferRunner = func(string, RemoteConfig) *SSHRunner { return runner }
	t.Cleanup(func() { newSessionTransferRunner = oldRunner })

	result, err := MoveLocalSessionToRemote(context.Background(), storage.Profile(), "lab", inst.ID, SessionTransferOptions{})
	if err != nil {
		t.Fatalf("MoveLocalSessionToRemote: %v", err)
	}
	if result.ID != inst.ID || result.TransferID != transferID {
		t.Fatalf("result = %+v", result)
	}
	if row, _ := storage.GetDB().LoadInstanceByID(inst.ID); row != nil {
		t.Fatalf("source row survived after destination confirmed import: %+v", row)
	}
	sawStatus := false
	for _, call := range calls {
		if strings.Contains(call, "transfer-status") {
			sawStatus = true
		}
	}
	if !sawStatus {
		t.Fatalf("calls = %v, want destination status query after ambiguous import", calls)
	}

	// If the destination status query says not found, keep the local source row.
	storage2, _, project2 := transferTestStorageAndProject(t, "move_ambiguous_fail")
	saveTransferRemoteConfig(t, "lab")
	inst2 := &Instance{
		ID: "ambiguous-local-2", Title: "ambiguous failure", ProjectPath: project2,
		GroupPath: "work", Tool: "shell", Status: StatusStopped, CreatedAt: time.Now(),
	}
	seedTransferSession(t, storage2, inst2)
	runner2 := &SSHRunner{name: "lab", lastStderr: &lastStderrBox{}}
	runner2.runStdinFn = func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
		if len(args) >= 2 && args[0] == "session" && args[1] == "transfer-preflight" {
			return []byte(`{"ready":true,"max_artifacts":100,"max_artifact_bytes":1048576,"max_total_artifact_bytes":1048576}`), nil
		}
		return nil, errors.New("upload failed")
	}
	runner2.runFn = func(_ context.Context, args ...string) ([]byte, error) {
		if len(args) >= 2 && args[0] == "session" && args[1] == "transfer-status" {
			return []byte(`{"found":false}`), nil
		}
		return nil, fmt.Errorf("unexpected command %v", args)
	}
	newSessionTransferRunner = func(string, RemoteConfig) *SSHRunner { return runner2 }
	_, err = MoveLocalSessionToRemote(context.Background(), storage2.Profile(), "lab", inst2.ID, SessionTransferOptions{})
	if err == nil || !strings.Contains(err.Error(), "failed") {
		t.Fatalf("ambiguous not-found error = %v, want failure", err)
	}
	if row, _ := storage2.GetDB().LoadInstanceByID(inst2.ID); row == nil {
		t.Fatal("source row removed even though destination status said not found")
	}
}

func TestMoveRemoteSessionToLocalRejectsMismatchedBundleID(t *testing.T) {
	storage := transferTestStorage(t, t.TempDir(), "move_mismatch")
	saveTransferRemoteConfig(t, "lab")
	project := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	requested := "remote-requested-1"
	var removed bool
	runner := &SSHRunner{name: "lab", lastStderr: &lastStderrBox{}}
	runner.runFn = func(_ context.Context, args ...string) ([]byte, error) {
		if len(args) >= 2 && args[0] == "session" && args[1] == "transfer-info" {
			payload, _ := json.Marshal(SessionTransferInfo{
				ID: requested, Title: "remote requested", Tool: "shell", Status: "idle",
				ProjectPath: project, GroupPath: "work",
			})
			return payload, nil
		}
		if len(args) >= 2 && args[0] == "session" && args[1] == "remove" {
			removed = true
		}
		return []byte(`{"success":true}`), nil
	}
	runner.runStdinFn = func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
		if len(args) >= 2 && args[0] == "session" && args[1] == "transfer-export" {
			bundle := transferTestBundle("transfer-mismatch-1", "remote-other-1", "shell", project)
			for i := 0; i+1 < len(args); i++ {
				if args[i] == "--transfer-id" {
					bundle.TransferID = args[i+1]
				}
			}
			return json.Marshal(bundle)
		}
		return nil, fmt.Errorf("unexpected stdin command %v", args)
	}
	oldRunner := newSessionTransferRunner
	newSessionTransferRunner = func(string, RemoteConfig) *SSHRunner { return runner }
	t.Cleanup(func() { newSessionTransferRunner = oldRunner })

	_, err := MoveRemoteSessionToLocal(context.Background(), storage.Profile(), "lab", requested, SessionTransferOptions{})
	if err == nil || !strings.Contains(err.Error(), "expected") {
		t.Fatalf("mismatched bundle error = %v, want id mismatch refusal", err)
	}
	if !strings.Contains(err.Error(), "nothing imported or removed") && !strings.Contains(err.Error(), "remote transfer-export") {
		t.Fatalf("mismatch error = %v, want no-side-effects wording", err)
	}
	if removed {
		t.Fatal("remote source was removed after mismatched bundle id")
	}
	if findTransferInstance(instancesFromStorage(t, storage), "remote-other-1") != nil {
		t.Fatal("mismatched bundle session was imported locally")
	}
}

func TestTransferOutputAndArtifactsAreBounded(t *testing.T) {
	oldBundleLimit := maxTransferBundleBytes
	oldCount := maxTransferArtifactCount
	oldTotal := maxTransferTotalArtifactBytes
	oldArtifact := maxTransferArtifactBytes
	t.Cleanup(func() {
		maxTransferBundleBytes = oldBundleLimit
		maxTransferArtifactCount = oldCount
		maxTransferTotalArtifactBytes = oldTotal
		maxTransferArtifactBytes = oldArtifact
	})

	maxTransferBundleBytes = 64
	runner := &SSHRunner{name: "lab", lastStderr: &lastStderrBox{}}
	runner.runStdinFn = func(_ context.Context, _ []byte, _ ...string) ([]byte, error) {
		return []byte(strings.Repeat("x", 100)), nil
	}
	if _, err := runner.ExportSessionTransfer(context.Background(), "remote-1", TransferExportOptions{}); !errors.Is(err, errRemoteOutputTooLarge) {
		t.Fatalf("oversized export error = %v, want errRemoteOutputTooLarge", err)
	}

	storage, _, project := transferSecurityStorage(t, "transfer_bounds")
	maxTransferArtifactCount = 1
	bundle := transferTestBundle("transfer-bounds-1", "bounds-session-1", "claude", project)
	bundle.Session.ClaudeSessionID = "11111111-1111-1111-1111-111111111111"
	bundle.Artifacts = []SessionTransferArtifact{
		{Kind: "claude", Path: bundle.Session.ClaudeSessionID + ".jsonl", Gzip: gzipTransferTestData(t, []byte("a"))},
		{Kind: "claude", Path: bundle.Session.ClaudeSessionID + "/subagents/sub.jsonl", Gzip: gzipTransferTestData(t, []byte("b"))},
	}
	if err := validateSessionTransferBundle(bundle); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("artifact count validation error = %v, want limit", err)
	}

	maxTransferArtifactCount = 100
	maxTransferTotalArtifactBytes = 4
	oversized := transferTestBundle("transfer-bounds-2", "bounds-session-2", "claude", project)
	oversized.Session.ClaudeSessionID = "22222222-2222-2222-2222-222222222222"
	oversized.Artifacts = []SessionTransferArtifact{{
		Kind: "claude", Path: oversized.Session.ClaudeSessionID + ".jsonl",
		Gzip: gzipTransferTestData(t, []byte("12345")),
	}}
	if _, err := ImportSessionTransferBundle(storage, oversized); err == nil {
		t.Fatal("oversized artifact import succeeded")
	}
	if findTransferInstance(instancesFromStorage(t, storage), oversized.Session.ID) != nil {
		t.Fatal("oversized artifact import inserted a row")
	}

	canceled := false
	buf := &limitedBuffer{limit: 5, cancel: func() { canceled = true }}
	if n, err := buf.Write([]byte("abcdefghij")); err != nil || n != 10 {
		t.Fatalf("limitedBuffer.Write = %d, %v", n, err)
	}
	if string(buf.Bytes()) != "abcde" || !buf.exceeded || !canceled {
		t.Fatalf("limitedBuffer = %q exceeded=%v canceled=%v", buf.Bytes(), buf.exceeded, canceled)
	}
}

func TestTransferRefusesMissingHistory(t *testing.T) {
	storage, _, project := transferTestStorageAndProject(t, "transfer_missing_history")
	inst := NewInstanceWithTool("missing history", project, "claude")
	inst.ID = "missing-history-1"
	inst.ClaudeSessionID = "33333333-3333-3333-3333-333333333333"
	inst.GroupPath = "work"
	seedTransferSession(t, storage, inst)
	instances, groups, err := storage.LoadWithGroups()
	if err != nil {
		t.Fatal(err)
	}
	loaded := findTransferInstance(instances, inst.ID)
	if _, err := ProbeTransferInfo(loaded, instances); err == nil {
		t.Error("preflight accepted a missing bound conversation")
	}
	if _, err := BuildSessionTransferBundle(storage, loaded, instances, groups, false, testTransferID); err == nil {
		t.Error("export accepted a missing bound conversation")
	}
	for _, tool := range []string{"claude", "codex", "opencode", "gemini", "pi", "omp", "copilot"} {
		bundle := transferTestBundle(testTransferID, "missing-"+tool, tool, project)
		if _, err := ImportSessionTransferBundle(storage, bundle); err == nil {
			t.Errorf("import accepted %s without history", tool)
		}
	}
}

func TestMoveLocalLostImportReplyRecovery(t *testing.T) {
	skipIfNoTmuxBinary(t)
	for _, tc := range []struct {
		name, status string
		absent       bool
	}{
		{"unreachable", "", false},
		{"missing verdict", `{}`, false},
		{"mismatched session", `{"found":true,"id":"different","transfer_id":"transfer-other"}`, false},
		{"confirmed absent", `{"found":false}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			destination, _, _ := transferSecurityStorage(t, "lost_reply_dst")
			source, _, project := transferSecurityStorage(t, "lost_reply_src")
			saveTransferRemoteConfig(t, "lab")
			inst := NewInstanceWithTool("lost reply", project, "shell")
			seedTransferSession(t, source, inst)
			if err := inst.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = inst.KillAndWait() })
			runner := &SSHRunner{name: "lab", lastStderr: &lastStderrBox{}}
			var transferID string
			runner.runStdinFn = func(_ context.Context, input []byte, args ...string) ([]byte, error) {
				switch args[1] {
				case "transfer-preflight":
					limits := TransferArtifactLimits()
					limits.AlreadyImported = transferID != ""
					return json.Marshal(limits)
				case "transfer-import":
					var bundle SessionTransferBundle
					if err := json.Unmarshal(input, &bundle); err != nil {
						t.Fatal(err)
					}
					if tc.absent {
						return nil, errors.New("upload failed")
					}
					result, err := ImportSessionTransferBundle(destination, &bundle)
					if err != nil {
						t.Fatal(err)
					}
					if transferID == "" {
						transferID = bundle.TransferID
						return nil, errors.New("lost reply after commit")
					}
					return json.Marshal(result)
				case "transfer-status":
					if tc.status == "" {
						return nil, errors.New("status unavailable")
					}
					return []byte(tc.status), nil
				}
				t.Fatalf("unexpected command %v", args)
				return nil, nil
			}
			old := newSessionTransferRunner
			newSessionTransferRunner = func(string, RemoteConfig) *SSHRunner { return runner }
			t.Cleanup(func() { newSessionTransferRunner = old })
			move := func(id string) (*SessionTransferResult, error) {
				return MoveLocalSessionToRemote(context.Background(), source.Profile(), "lab", inst.ID, SessionTransferOptions{CancelBusy: true, TransferID: id})
			}
			_, err := move("")
			got := findTransferInstance(instancesFromStorage(t, source), inst.ID)
			if err == nil || got == nil {
				t.Fatalf("expected failure with source retained, got %v, %v", err, got)
			}
			running, probeErr := got.GetTmuxSession().ProbeExists()
			if probeErr != nil || running != tc.absent || (got.Status == StatusStopped) == tc.absent {
				t.Fatalf("source status=%s running=%t probe=%v, move error: %v", got.Status, running, probeErr, err)
			}
			if tc.absent {
				return
			}
			if transferID == "" || !strings.Contains(err.Error(), "--transfer-id "+transferID) {
				t.Fatalf("missing retry instructions: %v", err)
			}
			result, err := move(transferID)
			if err != nil || !result.AlreadyImported || !result.SourceRemoved {
				t.Fatalf("retry failed to reconcile: %+v, %v", result, err)
			}
		})
	}
}

func TestTransferStatusDoesNotReportAbsenceDuringImport(t *testing.T) {
	storage, _, _ := transferSecurityStorage(t, "status_during_import")
	lock, err := AcquireConfigFileLock(filepath.Join(filepath.Dir(storage.dbPath), "transfer-import"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	if status, err := SessionTransferStatus(storage, testTransferID, "pending-source"); err == nil {
		t.Fatalf("reported a definitive status during publication: %+v", status)
	}
}

func TestMoveLocalRejectsUnverifiedReceiptsAndKeepsSourceStopped(t *testing.T) {
	skipIfNoTmuxBinary(t)
	for _, tc := range []struct {
		name               string
		badHash, recovered bool
	}{
		{"wrong fingerprint", true, false}, {"wrong count", false, false}, {"wrong status count", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			storage, _, project := transferSecurityStorage(t, "transfer_bad_receipt")
			saveTransferRemoteConfig(t, "lab")
			inst := NewInstanceWithTool("active source", project, "shell")
			seedTransferSession(t, storage, inst)
			if err := inst.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = inst.KillAndWait() })
			runner := &SSHRunner{name: "lab", lastStderr: &lastStderrBox{}}
			var receipt SessionTransferResult
			runner.runStdinFn = func(_ context.Context, stdin []byte, args ...string) ([]byte, error) {
				if args[1] == "transfer-preflight" {
					return json.Marshal(TransferArtifactLimits())
				}
				var bundle SessionTransferBundle
				if err := json.Unmarshal(stdin, &bundle); err != nil {
					t.Fatal(err)
				}
				if !bundle.WasRunning || inst.Exists() {
					t.Fatal("source was not stopped for import")
				}
				receipt = transferTestReceipt(t, &bundle)
				if tc.badHash {
					receipt.Fingerprint = "bogus"
				} else {
					receipt.Artifacts++
				}
				if tc.recovered {
					return nil, errors.New("lost acknowledgment")
				}
				return json.Marshal(receipt)
			}
			runner.runFn = func(_ context.Context, args ...string) ([]byte, error) {
				return json.Marshal(map[string]any{"found": true, "id": inst.ID, "transfer_id": receipt.TransferID, "transfer_fingerprint": receipt.Fingerprint, "artifacts": receipt.Artifacts})
			}
			old := newSessionTransferRunner
			newSessionTransferRunner = func(string, RemoteConfig) *SSHRunner { return runner }
			t.Cleanup(func() { newSessionTransferRunner = old })
			if _, err := MoveLocalSessionToRemote(context.Background(), storage.Profile(), "lab", inst.ID, SessionTransferOptions{CancelBusy: true}); err == nil || receipt.ID == "" || !strings.Contains(err.Error(), "--transfer-id "+receipt.TransferID) {
				t.Fatalf("expected rejection after import, got %v", err)
			}
			got := findTransferInstance(instancesFromStorage(t, storage), inst.ID)
			if got == nil || got.Status != StatusStopped || got.Exists() {
				t.Fatal("unverified import must retain a stopped source")
			}
		})
	}
}

func TestMoveRemoteDoesNotRestartAfterUnverifiedCommit(t *testing.T) {
	destination, _, project := transferSecurityStorage(t, "unverified_commit")
	saveTransferRemoteConfig(t, "lab")
	b := transferTestBundle(testTransferID, "remote-unverified", "shell", project)
	b.WasRunning = true
	// The row commits, but the readback cannot confirm its original manifest.
	if _, err := destination.GetDB().DB().Exec(`CREATE TRIGGER lose_manifest AFTER INSERT ON instances
		BEGIN UPDATE instances SET tool_data=json_remove(tool_data,'$.transfer_manifest') WHERE id=NEW.id; END`); err != nil {
		t.Fatal(err)
	}
	runner := &SSHRunner{name: "lab", lastStderr: &lastStderrBox{}}
	var cleanup bool
	runner.runStdinFn = func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
		switch args[1] {
		case "transfer-info":
			return json.Marshal(SessionTransferInfo{ID: b.Session.ID, Title: b.Session.Title, Tool: "shell", ProjectPath: project, Running: true})
		case "transfer-export":
			return json.Marshal(b)
		case "transfer-cleanup":
			cleanup = true
			return []byte(`{"restored":true}`), nil
		}
		t.Fatalf("unexpected command: %v", args)
		return nil, nil
	}
	old := newSessionTransferRunner
	newSessionTransferRunner = func(string, RemoteConfig) *SSHRunner { return runner }
	t.Cleanup(func() { newSessionTransferRunner = old })
	_, err := MoveRemoteSessionToLocal(context.Background(), destination.Profile(), "lab", b.Session.ID, SessionTransferOptions{TransferID: testTransferID})
	if row, readErr := destination.GetDB().LoadInstanceByID(b.Session.ID); readErr != nil || row == nil {
		t.Fatalf("expected a committed destination row: %v, %v", row, readErr)
	}
	if err == nil || cleanup || !strings.Contains(err.Error(), "--transfer-id "+testTransferID) {
		t.Fatalf("unverified commit: cleanup or restore called=%v, error=%v", cleanup, err)
	}
}

func TestMoveRemoteRestoresOnlyStoppedExportOnImportFailure(t *testing.T) {
	skipIfNoTmuxBinary(t)
	source, home, project := transferSecurityStorage(t, "restore_remote")
	destination := transferTestStorage(t, home, "restore_local")
	saveTransferRemoteConfig(t, "lab")
	inst := NewInstanceWithTool("remote source", project, "shell")
	seedTransferSession(t, source, inst)
	if err := inst.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inst.KillAndWait() })
	info, err := ProbeTransferInfo(inst, nil)
	if err != nil || !info.Running {
		t.Fatalf("probe: %+v, %v", info, err)
	}
	if _, err := destination.GetDB().DB().Exec(`CREATE TRIGGER refuse_move BEFORE INSERT ON instances BEGIN SELECT RAISE(ABORT, 'no space'); END`); err != nil {
		t.Fatal(err)
	}
	runner := &SSHRunner{name: "lab", lastStderr: &lastStderrBox{}}
	runner.runStdinFn = func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
		if args[1] != "transfer-export" {
			t.Fatalf("unexpected command %v", args)
		}
		release, err := LockSessionForTransfer(inst.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		var buf bytes.Buffer
		if err := ExportSessionTransferLocked(source, inst, []*Instance{inst}, nil, info, testTransferID, true, &buf); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes(), nil
	}
	restored := false
	runner.runFn = func(_ context.Context, args ...string) ([]byte, error) {
		if args[1] == "transfer-info" {
			return json.Marshal(info)
		}
		if strings.Join(args, " ") != "session transfer-cleanup "+inst.ID+" "+testTransferID+" --restore --json" {
			t.Fatalf("unexpected command %v", args)
		}
		if err := RestoreTransferredSource(source, inst.ID, "different-transfer"); err == nil {
			t.Fatal("restored wrong transfer")
		}
		if err := RestoreTransferredSource(source, inst.ID, testTransferID); err != nil {
			t.Fatal(err)
		}
		restored = true
		return []byte(`{"restored":true}`), nil
	}
	old := newSessionTransferRunner
	newSessionTransferRunner = func(string, RemoteConfig) *SSHRunner { return runner }
	t.Cleanup(func() { newSessionTransferRunner = old })
	_, err = MoveRemoteSessionToLocal(context.Background(), destination.Profile(), "lab", inst.ID, SessionTransferOptions{TransferID: testTransferID, CancelBusy: true})
	if err == nil || !restored || !inst.Exists() {
		t.Fatalf("restore after failed import: %v, restored=%v", err, restored)
	}
	if err := RestoreTransferredSource(source, inst.ID, testTransferID); err == nil {
		t.Fatal("replayed recovery")
	}
}

func TestTransferStatusAndRetryVerifyInstalledFiles(t *testing.T) {
	storage, home, project := transferSecurityStorage(t, "transfer_verify_history")
	b := transferTestBundle(testTransferID, "verify-files", "claude", project)
	b.Session.ClaudeSessionID = "88888888-8888-8888-8888-888888888888"
	path := b.Session.ClaudeSessionID + ".jsonl"
	b.Artifacts = []SessionTransferArtifact{{Kind: "claude", Path: path, Gzip: gzipTransferTestData(t, []byte("original\n"))}}
	if _, err := ImportSessionTransferBundle(storage, b); err != nil {
		t.Fatal(err)
	}
	if status, err := SessionTransferStatus(storage, testTransferID, b.Session.ID); err != nil || status.Artifacts != 1 {
		t.Fatalf("status = %+v, %v", status, err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", "projects", ConvertToClaudeDirName(project), path), []byte("modified\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SessionTransferStatus(storage, testTransferID, b.Session.ID); err == nil {
		t.Fatal("status acknowledged changed history")
	}
	if _, err := ImportSessionTransferBundle(storage, b); err == nil {
		t.Fatal("retry acknowledged changed history")
	}
}

func TestTransferReceiptRequiresOriginalResumeBinding(t *testing.T) {
	storage, _, project := transferSecurityStorage(t, "transfer_rebound")
	b := transferTestBundle(testTransferID, "verify-binding", "claude", project)
	b.Session.ClaudeSessionID = "88888888-8888-8888-8888-888888888888"
	b.Artifacts = []SessionTransferArtifact{{Kind: "claude", Path: b.Session.ClaudeSessionID + ".jsonl", Gzip: gzipTransferTestData(t, []byte("original\n"))}}
	if _, err := ImportSessionTransferBundle(storage, b); err != nil {
		t.Fatal(err)
	}
	if err := storage.GetDB().WriteClaudeSessionBinding(b.Session.ID, "99999999-9999-9999-9999-999999999999", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := SessionTransferStatus(storage, testTransferID, b.Session.ID); err == nil {
		t.Fatal("status acknowledged a row bound to a different conversation")
	}
	if _, err := ImportSessionTransferBundle(storage, b); err == nil {
		t.Fatal("retry acknowledged a row bound to a different conversation")
	}
}

func TestTransferPiReceiptAfterReload(t *testing.T) {
	storage, _, project := transferSecurityStorage(t, "transfer_pi")
	b := transferTestBundle(testTransferID, "verify-pi", "pi", project)
	b.PiSessionID = "pi-exact"
	data := []byte(`{"type":"session","version":3,"id":"pi-exact","cwd":"` + project + `"}` + "\n")
	b.Artifacts = []SessionTransferArtifact{{Kind: "pi", Path: "fixture.jsonl", Gzip: gzipTransferTestData(t, data)}}
	if _, err := ImportSessionTransferBundle(storage, b); err != nil {
		t.Fatal(err)
	}
	if status, err := SessionTransferStatus(storage, testTransferID, b.Session.ID); err != nil || status.Artifacts != 1 {
		t.Fatalf("status = %+v, %v", status, err)
	}
	if result, err := ImportSessionTransferBundle(storage, b); err != nil || !result.AlreadyImported {
		t.Fatalf("retry = %+v, %v", result, err)
	}
}

func TestProbeTransferInfoShellBusyOnNonDefaultSocket(t *testing.T) {
	skipIfNoTmuxBinary(t)
	home := t.TempDir()
	project := filepath.Join(home, "project")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	socket := fmt.Sprintf("xfer-%d", time.Now().UnixNano())
	name := fmt.Sprintf("xfer-busy-%d", time.Now().UnixNano())
	sess := tmux.NewSession(name, project)
	sess.SocketName = socket
	cmd := tmux.Exec(socket, "new-session", "-d", "-s", sess.TmuxName())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("start tmux session on custom socket: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = tmux.Exec(socket, "kill-server").Run() })
	if out, err := tmux.Exec(socket, "send-keys", "-t", sess.TmuxName(), "sleep 60", "Enter").CombinedOutput(); err != nil {
		t.Fatalf("start foreground shell command: %v: %s", err, out)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		paneCmd, _, paneErr := sess.PrimaryPaneCommand()
		if paneErr == nil && paneCmd == "sleep" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("foreground shell command did not start: paneCmd=%q err=%v", paneCmd, paneErr)
		}
		time.Sleep(50 * time.Millisecond)
	}
	inst := &Instance{
		ID: "non-default-socket-1", Title: "custom socket shell", ProjectPath: project,
		GroupPath: "work", Tool: "shell", Status: StatusIdle, CreatedAt: time.Now(),
		TmuxSocketName: socket, tmuxSession: sess,
	}
	info, err := ProbeTransferInfo(inst, nil)
	if err != nil {
		t.Fatalf("ProbeTransferInfo error = %v", err)
	}
	if !info.Running || !info.Busy || info.Activity != "shell" {
		paneCmd, dead, paneErr := sess.PrimaryPaneCommand()
		busyHelper, busyErr := shellCommandRunningForTransfer(inst)
		t.Fatalf("ProbeTransferInfo = %+v, want running busy shell on non-default socket (paneCmd=%q dead=%v err=%v busyHelper=%v busyErr=%v)", info, paneCmd, dead, paneErr, busyHelper, busyErr)
	}
}

func TestProbeTransferInfoDoesNotMutateInstanceStatus(t *testing.T) {
	inst := &Instance{
		ID: "probe-readonly-1", Title: "read only probe", Tool: "claude",
		ProjectPath: t.TempDir(), Status: StatusRunning, CreatedAt: time.Now(),
	}
	before := inst.GetStatusThreadSafe()
	info, err := ProbeTransferInfo(inst, nil)
	if err != nil {
		t.Fatalf("ProbeTransferInfo error = %v", err)
	}
	if info.Running {
		t.Fatalf("probe of non-running instance reported running: %+v", info)
	}
	if got := inst.GetStatusThreadSafe(); got != before {
		t.Fatalf("ProbeTransferInfo mutated status from %q to %q", before, got)
	}
}

func TestImportTransferRollsBackInstalledArtifactsOnLaterFailure(t *testing.T) {
	storage, home, project := transferSecurityStorage(t, "transfer_rollback")
	claudeID := "44444444-4444-4444-4444-444444444444"
	bundle := transferTestBundle("transfer-rollback-1", "rollback-session-1", "claude", project)
	bundle.Session.ClaudeSessionID = claudeID
	bundle.Artifacts = []SessionTransferArtifact{
		{Kind: "claude", Path: claudeID + ".jsonl", Gzip: gzipTransferTestData(t, []byte("{\"ok\":true}\n"))},
		{Kind: "claude", Path: claudeID + "/subagents/worker.jsonl", Gzip: []byte("not-gzip")},
	}
	if _, err := ImportSessionTransferBundle(storage, bundle); err == nil {
		t.Fatal("import with corrupt second artifact succeeded")
	}
	root := filepath.Join(home, ".claude", "projects", ConvertToClaudeDirName(project))
	if _, err := os.Stat(filepath.Join(root, claudeID+".jsonl")); !os.IsNotExist(err) {
		t.Fatalf("installed artifact was not rolled back: stat err = %v", err)
	}
	if findTransferInstance(instancesFromStorage(t, storage), bundle.Session.ID) != nil {
		t.Fatal("failed import inserted a row")
	}
}

func TestProbeTransferInfoReportsArtifactDiscoveryErrors(t *testing.T) {
	_, home, project := transferSecurityStorage(t, "probe_discovery_error")
	inst := NewInstanceWithTool("discovery error", project, "claude")
	inst.ID = "discovery-error-1"
	inst.ClaudeSessionID = "66666666-6666-6666-6666-666666666666"
	dir := filepath.Join(home, ".claude", "projects", ConvertToClaudeDirName(project))
	if err := os.MkdirAll(filepath.Join(dir, inst.ClaudeSessionID), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, inst.ClaudeSessionID+".jsonl"), []byte("{\"sessionId\":\"x\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", filepath.Join(dir, inst.ClaudeSessionID, "bad.jsonl")); err != nil {
		t.Fatal(err)
	}
	if _, err := ProbeTransferInfo(inst, nil); err == nil || !strings.Contains(err.Error(), "conversation files") {
		t.Fatalf("ProbeTransferInfo error = %v, want artifact discovery error", err)
	}
}

func TestProbeTransferInfoDetectsHooklessCodexBusyPane(t *testing.T) {
	t.Run("busy pane", func(t *testing.T) {
		inst, cleanup := startCodexPaneInstance(t, "xfer-busy", codexBusyFrame)
		defer cleanup()
		inst.Status = StatusWaiting
		info, err := ProbeTransferInfo(inst, nil)
		if err != nil {
			t.Fatalf("ProbeTransferInfo: %v", err)
		}
		if !info.Running || !info.Busy || info.Activity != "turn" {
			t.Fatalf("busy hookless codex probe = %+v, want running busy turn", info)
		}
	})
	t.Run("idle pane", func(t *testing.T) {
		inst, cleanup := startCodexPaneInstance(t, "xfer-idle", codexIdleFrame)
		defer cleanup()
		inst.Status = StatusWaiting
		info, err := ProbeTransferInfo(inst, nil)
		if err != nil {
			t.Fatalf("ProbeTransferInfo: %v", err)
		}
		if !info.Running || info.Busy {
			t.Fatalf("idle hookless codex probe = %+v, want running not busy", info)
		}
	})
}

func TestProbeTransferInfoRejectsCaptureTimeoutAfterIdle(t *testing.T) {
	inst, cleanup := startCodexPaneInstance(t, "xfer-timeout", codexIdleFrame)
	defer cleanup()
	inst.Status = StatusWaiting
	inst.tmuxSession.SetStartupAtForTest(time.Time{})
	if status, err := inst.tmuxSession.GetStatus(); err != nil || status != "waiting" {
		t.Fatalf("priming pane status: %q, %v", status, err)
	}
	realTmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	shim := `#!/bin/sh
for arg do
    if [ "$arg" = capture-pane ]; then exec sleep 30; fi
done
exec "$TRANSFER_TEST_TMUX" "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(shim), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TRANSFER_TEST_TMUX", realTmux)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if info, err := ProbeTransferInfo(inst, nil); !errors.Is(err, tmux.ErrCaptureTimeout) {
		t.Fatalf("probe = %+v, %v; want capture timeout", info, err)
	}
}

func TestImportTransferBindsOnlyOwnedClaudeTranscript(t *testing.T) {
	storage, home, project := transferSecurityStorage(t, "security_ownership")
	victimID := "77777777-7777-7777-7777-777777777777"
	key := ConvertToClaudeDirName(project)
	root := filepath.Join(home, ".claude", "projects", key)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, victimID+".jsonl"), []byte(`{"sessionId":"`+victimID+`"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	existing := NewInstanceWithTool("local owner", project, "claude")
	existing.ID = "local-owner-session"
	existing.ClaudeSessionID = victimID
	seedTransferSession(t, storage, existing)

	// A metadata-only bundle cannot claim the local conversation, even when
	// it carries a verified-looking flag.
	claim := transferTestBundle("transfer-claim-1", "claim-import-1", "claude", project)
	claim.Session.ClaudeSessionID = victimID
	claim.Session.ClaudeSessionIDUnverified = false
	if _, err := ImportSessionTransferBundle(storage, claim); err == nil || findTransferInstance(instancesFromStorage(t, storage), claim.Session.ID) != nil {
		t.Fatal("metadata-only import must not create a row")
	}

	// A bundle with its own validated transcript is resumable.
	ownID := "88888888-8888-8888-8888-888888888888"
	own := transferTestBundle("transfer-own-1", "own-import-1", "claude", project)
	own.Session.ClaudeSessionID = ownID
	own.Artifacts = []SessionTransferArtifact{{
		Kind: "claude", Path: ownID + ".jsonl",
		Gzip: gzipTransferTestData(t, []byte(`{"sessionId":"`+ownID+`"}`+"\n")),
	}}
	if _, err := ImportSessionTransferBundle(storage, own); err != nil {
		t.Fatalf("owned transcript import: %v", err)
	}
	owned := findTransferInstance(instancesFromStorage(t, storage), own.Session.ID)
	if owned == nil {
		t.Fatal("owned import did not create a row")
	}
	if owned.ClaudeSessionID != ownID {
		t.Fatalf("owned Claude id = %q, want %q", owned.ClaudeSessionID, ownID)
	}
	if !canResumeClaudeSession(owned, ownID) {
		t.Fatal("owned imported transcript was not resumable")
	}

	// An artifact claiming an existing local conversation is refused before
	// installing anything.
	conflict := transferTestBundle("transfer-claim-2", "claim-import-2", "claude", project)
	conflict.Session.ClaudeSessionID = victimID
	conflict.Artifacts = []SessionTransferArtifact{{
		Kind: "claude", Path: victimID + ".jsonl",
		Gzip: gzipTransferTestData(t, []byte("replace")),
	}}
	if _, err := ImportSessionTransferBundle(storage, conflict); err == nil || !strings.Contains(err.Error(), "refusing to overwrite") {
		t.Fatalf("conflicting owned artifact error = %v, want refusal", err)
	}
	conflict.Artifacts[0].Path = victimID + "/tool-results/toolu_example.txt"
	if _, err := ImportSessionTransferBundle(storage, conflict); err == nil {
		t.Fatalf("side-file-only import for existing conversation error = %v, want refusal", err)
	}
	if got, _ := os.ReadFile(filepath.Join(root, victimID+".jsonl")); !strings.Contains(string(got), victimID) {
		t.Fatalf("existing local transcript changed: %q", got)
	}
}

func TestImportTransferKeepsArtifactsWhenCommitVerificationReadFails(t *testing.T) {
	storage, home, project := transferSecurityStorage(t, "security_verify_transient")
	oldExists := insertSessionVerifyExists
	t.Cleanup(func() { insertSessionVerifyExists = oldExists })
	calls := 0
	insertSessionVerifyExists = func(s *Storage, id string) (bool, error) {
		calls++
		if calls == 1 {
			return false, errors.New("transient sqlite read failure")
		}
		return oldExists(s, id)
	}
	id := "99999999-9999-9999-9999-999999999999"
	bundle := transferTestBundle("transfer-transient-1", "transient-import-1", "claude", project)
	bundle.Session.ClaudeSessionID = id
	bundle.Artifacts = []SessionTransferArtifact{{
		Kind: "claude", Path: id + ".jsonl",
		Gzip: gzipTransferTestData(t, []byte(`{"sessionId":"`+id+`"}`+"\n")),
	}}
	result, err := ImportSessionTransferBundle(storage, bundle)
	if err != nil {
		t.Fatalf("import with transient verification read error: %v", err)
	}
	if !result.Success || result.Artifacts != 1 {
		t.Fatalf("result = %+v", result)
	}
	if calls == 0 {
		t.Fatal("verification seam was not called")
	}
	inst := findTransferInstance(instancesFromStorage(t, storage), bundle.Session.ID)
	if inst == nil || inst.ClaudeSessionID != id {
		t.Fatalf("committed row/artifact lost after transient verify error: %+v", inst)
	}
	path := filepath.Join(home, ".claude", "projects", ConvertToClaudeDirName(project), id+".jsonl")
	if got, err := os.ReadFile(path); err != nil || !strings.Contains(string(got), id) {
		t.Fatalf("committed transcript = %q, err %v", got, err)
	}
}

func TestImportTransferRejectsProjectPathRewrittenOnReload(t *testing.T) {
	storage, home, _ := transferSecurityStorage(t, "security_path_rewrite")
	bad := filepath.Join(home, "project~", "app")
	if err := os.MkdirAll(bad, 0o700); err != nil {
		t.Fatal(err)
	}
	bundle := transferTestBundle("transfer-path-rewrite-1", "path-rewrite-1", "shell", bad)
	if _, err := ImportSessionTransferBundle(storage, bundle); err == nil || !strings.Contains(err.Error(), "invalid project path") {
		t.Fatalf("rewritable project path import error = %v, want invalid project path", err)
	}
	if findTransferInstance(instancesFromStorage(t, storage), bundle.Session.ID) != nil {
		t.Fatal("rewritable project path import inserted a row")
	}
}

func TestCleanupTransferredSourceRespectsGeneration(t *testing.T) {
	storage, _, project := transferSecurityStorage(t, "cleanup_generation")
	inst := &Instance{
		ID: "cleanup-source-1", Title: "cleanup source", ProjectPath: project,
		GroupPath: "work", Tool: "shell", Status: StatusStopped, CreatedAt: time.Now(),
	}
	seedTransferSession(t, storage, inst)
	gen := spawnGenerationSnapshot(inst.ID)
	if result, err := CleanupTransferredSource(storage, inst.ID, "transfer-cleanup-1", gen, "unknown"); err != nil || result.Removed {
		t.Fatalf("cleanup without recorded export = %+v, %v; want retained", result, err)
	}
	instances, groups, err := storage.LoadWithGroups()
	if err != nil {
		t.Fatal(err)
	}
	exported, err := BuildSessionTransferBundle(storage, findTransferInstance(instances, inst.ID), instances, groups, false, "transfer-cleanup-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := RecordSessionTransferExport(storage, exported, inst.Status); err != nil {
		t.Fatal(err)
	}
	fingerprint := transferTestReceipt(t, exported).Fingerprint
	if result, err := CleanupTransferredSource(storage, inst.ID, "transfer-cleanup-1", gen, "wrong"); err != nil || result.Removed {
		t.Fatalf("cleanup with mismatched fingerprint = %+v, %v; want retained", result, err)
	}
	if result, err := CleanupTransferredSource(storage, inst.ID, "transfer-cleanup-other", gen, fingerprint); err != nil || result.Removed {
		t.Fatalf("cleanup with mismatched transfer id = %+v, %v; want retained", result, err)
	}
	result, err := CleanupTransferredSource(storage, inst.ID, "transfer-cleanup-1", gen, fingerprint)
	if err != nil {
		t.Fatalf("CleanupTransferredSource: %v", err)
	}
	if !result.Success || !result.Removed {
		t.Fatalf("cleanup result = %+v, want removed", result)
	}
	if findTransferInstance(instancesFromStorage(t, storage), inst.ID) != nil {
		t.Fatal("cleanup left the source row")
	}

	stale := &Instance{
		ID: "cleanup-source-2", Title: "cleanup stale", ProjectPath: project,
		GroupPath: "work", Tool: "shell", Status: StatusStopped, CreatedAt: time.Now(),
	}
	seedTransferSession(t, storage, stale)
	staleGen := spawnGenerationSnapshot(stale.ID)
	bundle := transferTestBundle("transfer-cleanup-2", stale.ID, stale.Tool, project)
	bundle.SourceGeneration = staleGen
	if err := RecordSessionTransferExport(storage, bundle, stale.Status); err != nil {
		t.Fatal(err)
	}
	recordInstanceSpawn(stale.ID)
	result, err = CleanupTransferredSource(storage, stale.ID, "transfer-cleanup-2", staleGen, transferTestReceipt(t, bundle).Fingerprint)
	if err != nil {
		t.Fatalf("CleanupTransferredSource stale: %v", err)
	}
	if result.Removed || !strings.Contains(result.Reason, "changed") {
		t.Fatalf("stale cleanup result = %+v, want retained due to changed generation", result)
	}
	if findTransferInstance(instancesFromStorage(t, storage), stale.ID) == nil {
		t.Fatal("cleanup removed a source whose generation changed")
	}
}

func TestTransferCleanupRetainsSourceChangedAfterExport(t *testing.T) {
	for _, remote := range []bool{false, true} {
		t.Run(fmt.Sprintf("remoteSource=%t", remote), func(t *testing.T) {
			storage, home, project := transferSecurityStorage(t, "changed_after_export")
			saveTransferRemoteConfig(t, "lab")
			inst := NewInstanceWithTool("late write", project, "claude")
			inst.Status = StatusStopped
			inst.ClaudeSessionID = "88888888-8888-8888-8888-888888888888"
			seedTransferSession(t, storage, inst)
			path := filepath.Join(home, ".claude", "projects", ConvertToClaudeDirName(project), inst.ClaudeSessionID+".jsonl")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			write := func(text string) {
				if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			write("first\n")
			if remote {
				instances, groups, err := storage.LoadWithGroups()
				if err != nil {
					t.Fatal(err)
				}
				bundle, err := BuildSessionTransferBundle(storage, findTransferInstance(instances, inst.ID), instances, groups, false, testTransferID)
				if err != nil {
					t.Fatal(err)
				}
				if err := RecordSessionTransferExport(storage, bundle, inst.Status); err != nil {
					t.Fatal(err)
				}
				write("later\n")
				result, err := CleanupTransferredSource(storage, inst.ID, testTransferID, bundle.SourceGeneration, transferTestReceipt(t, bundle).Fingerprint)
				if err != nil || result.Removed || !strings.Contains(result.Reason, "changed") {
					t.Fatalf("cleanup = %+v, %v", result, err)
				}
			} else {
				runner := &SSHRunner{name: "lab", lastStderr: &lastStderrBox{}}
				runner.runStdinFn = func(_ context.Context, stdin []byte, args ...string) ([]byte, error) {
					if args[1] == "transfer-preflight" {
						return json.Marshal(TransferArtifactLimits())
					}
					var bundle SessionTransferBundle
					if err := json.Unmarshal(stdin, &bundle); err != nil {
						t.Fatal(err)
					}
					write("later\n")
					return json.Marshal(transferTestReceipt(t, &bundle))
				}
				old := newSessionTransferRunner
				newSessionTransferRunner = func(string, RemoteConfig) *SSHRunner { return runner }
				t.Cleanup(func() { newSessionTransferRunner = old })
				result, err := MoveLocalSessionToRemote(context.Background(), storage.Profile(), "lab", inst.ID, SessionTransferOptions{})
				if err != nil || result.SourceRemoved || !strings.Contains(strings.Join(result.Warnings, " "), "changed") {
					t.Fatalf("move = %+v, %v", result, err)
				}
			}
			if findTransferInstance(instancesFromStorage(t, storage), inst.ID) == nil {
				t.Fatal("removed changed source")
			}
		})
	}
}

func TestTransferProbeRejectsInconclusiveTmuxLookup(t *testing.T) {
	inst := NewInstanceWithTool("inconclusive", t.TempDir(), "shell")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte("#!/bin/sh\necho 'permission denied' >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if _, err := ProbeTransferInfo(inst, nil); err == nil {
		t.Fatal("treated failed tmux lookup as a stopped source")
	}
}

func TestSSHStderrCaptureBounded(t *testing.T) {
	canceled := false
	capture := &sshStderrCapture{limit: 4, cancel: func() { canceled = true }}
	n, err := capture.Write([]byte("abcdefghij"))
	if err != nil || n != 10 {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if string(capture.buf.Bytes()) != "abcd" || !capture.exceeded || !canceled {
		t.Fatalf("bounded stderr = %q exceeded=%v canceled=%v", capture.buf.Bytes(), capture.exceeded, canceled)
	}
}

func TestTransferImportAcknowledgesExactTransferID(t *testing.T) {
	project := t.TempDir()
	bundle := transferTestBundle("transfer-exact-ack-1", "exact-ack-1", "shell", project)
	for _, tc := range []struct {
		name   string
		ack    string
		wantOK bool
	}{
		{"exact id", `{"success":true,"id":"exact-ack-1","title":"exact","transfer_id":"transfer-exact-ack-1"}`, true},
		{"omitted id", `{"success":true,"id":"exact-ack-1","title":"exact"}`, false},
		{"wrong id", `{"success":true,"id":"exact-ack-1","title":"exact","transfer_id":"transfer-other"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &SSHRunner{name: "lab", lastStderr: &lastStderrBox{}}
			runner.runStdinFn = func(_ context.Context, _ []byte, _ ...string) ([]byte, error) {
				return []byte(tc.ack), nil
			}
			_, err := runner.ImportSessionTransfer(context.Background(), bundle)
			if tc.wantOK && err != nil {
				t.Fatalf("ImportSessionTransfer error = %v", err)
			}
			if !tc.wantOK && (err == nil || !strings.Contains(err.Error(), "acknowledged transfer")) {
				t.Fatalf("ImportSessionTransfer error = %v, want transfer id mismatch", err)
			}
		})
	}
}

func TestMoveLocalSessionToRemoteReloadsAndRefusesChangedSource(t *testing.T) {
	storage, _, project := transferTestStorageAndProject(t, "move_reload_changed")
	saveTransferRemoteConfig(t, "lab")
	inst := &Instance{
		ID: "reload-changed-1", Title: "changed source", ProjectPath: project,
		GroupPath: "work", Tool: "shell", Status: StatusStopped, CreatedAt: time.Now(),
	}
	seedTransferSession(t, storage, inst)
	importCalled := false
	runner := &SSHRunner{name: "lab", lastStderr: &lastStderrBox{}}
	runner.runStdinFn = func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
		if len(args) >= 2 && args[0] == "session" && args[1] == "transfer-preflight" {
			loaded, groups, err := storage.LoadWithGroups()
			if err != nil {
				return nil, err
			}
			if len(loaded) != 1 {
				return nil, fmt.Errorf("loaded %d sessions", len(loaded))
			}
			loaded[0].Title = "changed during preflight"
			loaded[0].Status = StatusWaiting
			if err := storage.SaveWithGroups(loaded, NewGroupTreeWithGroups(loaded, groups)); err != nil {
				return nil, err
			}
			return []byte(`{"ready":true,"max_artifacts":100,"max_artifact_bytes":1048576,"max_total_artifact_bytes":1048576}`), nil
		}
		if len(args) >= 2 && args[0] == "session" && args[1] == "transfer-import" {
			importCalled = true
		}
		return nil, fmt.Errorf("unexpected stdin command %v", args)
	}
	oldRunner := newSessionTransferRunner
	newSessionTransferRunner = func(string, RemoteConfig) *SSHRunner { return runner }
	t.Cleanup(func() { newSessionTransferRunner = oldRunner })

	_, err := MoveLocalSessionToRemote(context.Background(), storage.Profile(), "lab", inst.ID, SessionTransferOptions{})
	if err == nil || !strings.Contains(err.Error(), "changed while preparing") {
		t.Fatalf("MoveLocalSessionToRemote error = %v, want changed-source refusal", err)
	}
	if importCalled {
		t.Fatal("changed source was still imported")
	}
	if findTransferInstance(instancesFromStorage(t, storage), inst.ID) == nil {
		t.Fatal("changed source row was removed")
	}
}

func TestMoveLocalSessionToRemoteReusesTransferID(t *testing.T) {
	storage, _, project := transferTestStorageAndProject(t, "move_reuse_transfer_id")
	saveTransferRemoteConfig(t, "lab")
	inst := &Instance{
		ID: "reuse-transfer-1", Title: "reuse transfer", ProjectPath: project,
		GroupPath: "work", Tool: "shell", Status: StatusStopped, CreatedAt: time.Now(),
	}
	seedTransferSession(t, storage, inst)
	const reuseID = "transfer-reuse-fixed-1"
	var preflightID, importID string
	runner := &SSHRunner{name: "lab", lastStderr: &lastStderrBox{}}
	runner.runStdinFn = func(_ context.Context, stdin []byte, args ...string) ([]byte, error) {
		if len(args) >= 2 && args[0] == "session" && args[1] == "transfer-preflight" {
			var preflight SessionTransferPreflight
			if err := json.Unmarshal(stdin, &preflight); err != nil {
				return nil, err
			}
			preflightID = preflight.TransferID
			return []byte(`{"ready":true,"max_artifacts":100,"max_artifact_bytes":1048576,"max_total_artifact_bytes":1048576}`), nil
		}
		if len(args) >= 2 && args[0] == "session" && args[1] == "transfer-import" {
			var bundle SessionTransferBundle
			if err := json.Unmarshal(stdin, &bundle); err != nil {
				return nil, err
			}
			importID = bundle.TransferID
			return json.Marshal(transferTestReceipt(t, &bundle))
		}
		return nil, fmt.Errorf("unexpected stdin command %v", args)
	}
	oldRunner := newSessionTransferRunner
	newSessionTransferRunner = func(string, RemoteConfig) *SSHRunner { return runner }
	t.Cleanup(func() { newSessionTransferRunner = oldRunner })

	result, err := MoveLocalSessionToRemote(context.Background(), storage.Profile(), "lab", inst.ID, SessionTransferOptions{TransferID: reuseID})
	if err != nil {
		t.Fatalf("MoveLocalSessionToRemote with reused id: %v", err)
	}
	if preflightID != reuseID || importID != reuseID || result.TransferID != reuseID {
		t.Fatalf("transfer ids preflight=%q import=%q result=%q, want %q", preflightID, importID, result.TransferID, reuseID)
	}
	if _, err := MoveLocalSessionToRemote(context.Background(), storage.Profile(), "lab", inst.ID, SessionTransferOptions{TransferID: "bad"}); err == nil || !strings.Contains(err.Error(), "invalid transfer id") {
		t.Fatalf("invalid reused id error = %v", err)
	}
}

func TestMoveLocalSessionToRemoteRetryRetainsChangedHistory(t *testing.T) {
	destination, destHome, _ := transferSecurityStorage(t, "retry_destination")
	source, sourceHome, project := transferSecurityStorage(t, "retry_source")
	saveTransferRemoteConfig(t, "lab")
	inst := NewInstanceWithTool("retry history", project, "claude")
	inst.Status = StatusStopped
	inst.ClaudeSessionID = "77777777-7777-7777-7777-777777777777"
	seedTransferSession(t, source, inst)
	historyPath := filepath.Join(".claude", "projects", ConvertToClaudeDirName(project), inst.ClaudeSessionID+".jsonl")
	transcript := filepath.Join(sourceHome, historyPath)
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	const original = "{\"message\":\"old\"}\n"
	const changed = "{\"message\":\"new\"}\n" // Same byte length; metadata alone is insufficient.
	if err := os.WriteFile(transcript, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}

	const transferID = "transfer-retry-history"
	ambiguous := true
	runner := &SSHRunner{name: "lab", lastStderr: &lastStderrBox{}}
	runner.runStdinFn = func(_ context.Context, stdin []byte, args ...string) ([]byte, error) {
		switch args[1] {
		case "transfer-preflight":
			return json.Marshal(TransferArtifactLimits())
		case "transfer-import":
			var bundle SessionTransferBundle
			if err := json.Unmarshal(stdin, &bundle); err != nil {
				return nil, err
			}
			t.Setenv("HOME", destHome)
			defer t.Setenv("HOME", sourceHome)
			result, err := ImportSessionTransferBundle(destination, &bundle)
			if err != nil {
				return nil, err
			}
			if ambiguous {
				return nil, errors.New("lost import acknowledgment")
			}
			return json.Marshal(result)
		default:
			return nil, fmt.Errorf("unexpected command %v", args)
		}
	}
	runner.runFn = func(_ context.Context, args ...string) ([]byte, error) {
		if args[1] != "transfer-status" || ambiguous {
			return nil, errors.New("destination status unavailable")
		}
		status, err := SessionTransferStatus(destination, transferID, inst.ID)
		if err != nil {
			return nil, err
		}
		return json.Marshal(status)
	}
	oldRunner := newSessionTransferRunner
	newSessionTransferRunner = func(string, RemoteConfig) *SSHRunner { return runner }
	t.Cleanup(func() { newSessionTransferRunner = oldRunner })

	move := func() (*SessionTransferResult, error) {
		return MoveLocalSessionToRemote(context.Background(), source.Profile(), "lab", inst.ID, SessionTransferOptions{TransferID: transferID})
	}
	if _, err := move(); err == nil || !strings.Contains(err.Error(), "unknown result") {
		t.Fatalf("first move error = %v, want unknown result", err)
	}
	ambiguous = false
	if err := os.WriteFile(transcript, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	if result, err := move(); err == nil || !strings.Contains(err.Error(), "local source retained") {
		t.Fatalf("changed retry = %+v, %v; want a source mismatch error", result, err)
	}
	if got := findTransferInstance(instancesFromStorage(t, source), inst.ID); got == nil {
		t.Fatal("changed source was removed")
	}
	if data, err := os.ReadFile(filepath.Join(destHome, historyPath)); err != nil || string(data) != original {
		t.Fatalf("destination transcript = %q, %v; want original history", data, err)
	}
	// The same transfer can still reconcile when the source matches.
	if err := os.WriteFile(transcript, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if result, err := move(); err != nil || !result.SourceRemoved {
		t.Fatalf("unchanged retry = %+v, %v; want source removed", result, err)
	}
}

func TestMoveLocalSessionToRemoteRemovesIdleInactiveSource(t *testing.T) {
	storage, _, project := transferTestStorageAndProject(t, "move_idle_source")
	saveTransferRemoteConfig(t, "lab")
	inst := &Instance{
		ID: "idle-source-1", Title: "idle source", ProjectPath: project,
		GroupPath: "work", Tool: "shell", Status: StatusIdle, CreatedAt: time.Now(),
	}
	seedTransferSession(t, storage, inst)
	runner := &SSHRunner{name: "lab", lastStderr: &lastStderrBox{}}
	var bundleID string
	runner.runStdinFn = func(_ context.Context, stdin []byte, args ...string) ([]byte, error) {
		if len(args) >= 2 && args[0] == "session" && args[1] == "transfer-preflight" {
			return []byte(`{"ready":true,"max_artifacts":100,"max_artifact_bytes":1048576,"max_total_artifact_bytes":1048576}`), nil
		}
		if len(args) >= 2 && args[0] == "session" && args[1] == "transfer-import" {
			var bundle SessionTransferBundle
			if err := json.Unmarshal(stdin, &bundle); err != nil {
				return nil, err
			}
			bundleID = bundle.TransferID
			return json.Marshal(transferTestReceipt(t, &bundle))
		}
		return nil, fmt.Errorf("unexpected stdin command %v", args)
	}
	oldRunner := newSessionTransferRunner
	newSessionTransferRunner = func(string, RemoteConfig) *SSHRunner { return runner }
	t.Cleanup(func() { newSessionTransferRunner = oldRunner })
	result, err := MoveLocalSessionToRemote(context.Background(), storage.Profile(), "lab", inst.ID, SessionTransferOptions{})
	if err != nil {
		t.Fatalf("MoveLocalSessionToRemote: %v", err)
	}
	if !result.SourceRemoved || bundleID == "" {
		t.Fatalf("idle move result = %+v bundleID=%q, want source removed", result, bundleID)
	}
	if findTransferInstance(instancesFromStorage(t, storage), inst.ID) != nil {
		t.Fatal("idle inactive source row was retained")
	}
}

func TestMoveLocalSessionToRemoteQueuedStartFailsAsMoved(t *testing.T) {
	storage, _, project := transferTestStorageAndProject(t, "move_queued_start")
	inst := &Instance{
		ID: "queued-start-1", Title: "queued start", ProjectPath: project,
		GroupPath: "work", Tool: "shell", Status: StatusStopped, CreatedAt: time.Now(),
	}
	seedTransferSession(t, storage, inst)
	oldAcquire := instanceSpawnLockAcquireFn
	t.Cleanup(func() { instanceSpawnLockAcquireFn = oldAcquire })
	entered := make(chan struct{})
	release := make(chan struct{})
	instanceSpawnLockAcquireFn = func(id string) (func(), error) {
		if id != inst.ID {
			return oldAcquire(id)
		}
		close(entered)
		<-release
		return func() {}, nil
	}
	errCh := make(chan error, 1)
	go func() { errCh <- inst.Start() }()
	<-entered
	recordInstanceMove(inst.ID)
	close(release)
	select {
	case err := <-errCh:
		if err == nil || !strings.Contains(err.Error(), "moved or removed") {
			t.Fatalf("queued Start error = %v, want moved-or-removed error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("queued Start did not return")
	}
}

func TestMoveLocalSessionToRemoteExactBudgetAcceptsEmptyArtifact(t *testing.T) {
	oldTotal := maxTransferTotalArtifactBytes
	t.Cleanup(func() { maxTransferTotalArtifactBytes = oldTotal })
	maxTransferTotalArtifactBytes = 4
	storage, _, project := transferSecurityStorage(t, "exact_budget")
	id := "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	bundle := transferTestBundle("transfer-exact-budget-1", "exact-budget-1", "claude", project)
	bundle.Session.ClaudeSessionID = id
	bundle.Artifacts = []SessionTransferArtifact{
		{Kind: "claude", Path: id + ".jsonl", Gzip: gzipTransferTestData(t, []byte("1234"))},
		{Kind: "claude", Path: id + "/subagents/empty.jsonl", Gzip: gzipTransferTestData(t, []byte(""))},
	}
	result, err := ImportSessionTransferBundle(storage, bundle)
	if err != nil {
		t.Fatalf("exact-budget empty artifact import: %v", err)
	}
	if result.Artifacts != 2 {
		t.Fatalf("exact-budget import result = %+v, want 2 artifacts", result)
	}
}

func TestProbeTransferInfoShellBusyInSecondaryPane(t *testing.T) {
	skipIfNoTmuxBinary(t)
	home := t.TempDir()
	project := filepath.Join(home, "project")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	socket := fmt.Sprintf("xfer-panes-%d", time.Now().UnixNano())
	name := fmt.Sprintf("xfer-panes-%d", time.Now().UnixNano())
	sess := tmux.NewSession(name, project)
	sess.SocketName = socket
	if out, err := tmux.Exec(socket, "new-session", "-d", "-s", sess.TmuxName(), "sh").CombinedOutput(); err != nil {
		t.Fatalf("start tmux session: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = tmux.Exec(socket, "kill-server").Run() })
	if out, err := tmux.Exec(socket, "split-window", "-d", "-t", sess.TmuxName()+":", "sh").CombinedOutput(); err != nil {
		t.Fatalf("split tmux pane: %v: %s", err, out)
	}
	if out, err := tmux.Exec(socket, "send-keys", "-t", sess.TmuxName()+":0.1", "sleep 60", "Enter").CombinedOutput(); err != nil {
		t.Fatalf("start command in secondary pane: %v: %s", err, out)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		commands, err := sess.LivePaneCommands()
		if err == nil && len(commands) >= 2 {
			sawSleep := false
			for _, command := range commands {
				if strings.TrimSpace(command) == "sleep" {
					sawSleep = true
				}
			}
			if sawSleep {
				break
			}
		}
		if time.Now().After(deadline) {
			commands, _ := sess.LivePaneCommands()
			t.Fatalf("secondary pane command did not start: commands=%v err=%v", commands, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	inst := &Instance{
		ID: "secondary-pane-busy-1", Title: "secondary pane busy", ProjectPath: project,
		GroupPath: "work", Tool: "shell", Status: StatusIdle, CreatedAt: time.Now(),
		TmuxSocketName: socket, tmuxSession: sess,
	}
	info, err := ProbeTransferInfo(inst, nil)
	if err != nil {
		t.Fatalf("ProbeTransferInfo: %v", err)
	}
	if !info.Running || !info.Busy || info.Activity != "shell" {
		t.Fatalf("ProbeTransferInfo = %+v, want busy shell from secondary pane", info)
	}
}

func TestCollectTransferArtifactsExactBudgetAcceptsEmptyCompanion(t *testing.T) {
	oldTotal := maxTransferTotalArtifactBytes
	t.Cleanup(func() { maxTransferTotalArtifactBytes = oldTotal })
	maxTransferTotalArtifactBytes = 4
	storage, home, project := transferSecurityStorage(t, "export_exact_budget")
	_ = storage
	id := "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"
	dir := filepath.Join(home, ".claude", "projects", ConvertToClaudeDirName(project))
	if err := os.MkdirAll(filepath.Join(dir, id, "subagents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte("1234"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id, "subagents", "empty.jsonl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	inst := NewInstanceWithTool("exact export budget", project, "claude")
	inst.ID = "exact-export-budget-1"
	inst.ClaudeSessionID = id
	artifacts, _, err := collectSessionTransferArtifacts(inst, nil)
	if err != nil {
		t.Fatalf("collectSessionTransferArtifacts exact budget: %v", err)
	}
	if len(artifacts) != 2 {
		t.Fatalf("artifacts = %d, want main + empty companion", len(artifacts))
	}
}

func TestMoveRemoteCleanupRefusalWarnsAndKeepsSourceMarked(t *testing.T) {
	storage, _, project := transferTestStorageAndProject(t, "move_cleanup_refused")
	saveTransferRemoteConfig(t, "lab")
	remoteID := "remote-cleanup-refused-1"
	bundle := SessionTransferBundle{
		Version:          SessionTransferBundleVersion,
		TransferID:       "transfer-placeholder",
		SourceGeneration: 11,
		Session: &InstanceData{
			ID: remoteID, Title: "remote cleanup refused", ProjectPath: project,
			GroupPath: "work", Tool: "shell", Status: StatusStopped,
		},
	}
	runner := &SSHRunner{name: "lab", lastStderr: &lastStderrBox{}}
	cleanupCalls := 0
	runner.runFn = func(_ context.Context, args ...string) ([]byte, error) {
		switch {
		case len(args) >= 2 && args[0] == "session" && args[1] == "transfer-info":
			return []byte(`{"id":"remote-cleanup-refused-1","title":"remote cleanup refused","tool":"shell","status":"stopped","project_path":"` + project + `","group_path":"work","running":false,"busy":false}`), nil
		case len(args) >= 2 && args[0] == "session" && args[1] == "transfer-cleanup":
			cleanupCalls++
			return []byte(`{"success":true,"removed":false,"reason":"\u001b[31msource session changed\u001b[0m after export; not removed"}`), nil
		default:
			return nil, fmt.Errorf("unexpected command %v", args)
		}
	}
	runner.runStdinFn = func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
		if len(args) >= 2 && args[0] == "session" && args[1] == "transfer-export" {
			for i := 0; i+1 < len(args); i++ {
				if args[i] == "--transfer-id" {
					bundle.TransferID = args[i+1]
				}
			}
			data, err := json.Marshal(bundle)
			if err != nil {
				return nil, err
			}
			return data, nil
		}
		return nil, fmt.Errorf("unexpected stdin command %v", args)
	}
	oldRunner := newSessionTransferRunner
	newSessionTransferRunner = func(string, RemoteConfig) *SSHRunner { return runner }
	t.Cleanup(func() { newSessionTransferRunner = oldRunner })

	result, err := MoveRemoteSessionToLocal(context.Background(), storage.Profile(), "lab", remoteID, SessionTransferOptions{})
	if err != nil {
		t.Fatalf("MoveRemoteSessionToLocal: %v", err)
	}
	if result.SourceRemoved {
		t.Fatal("source marked removed though cleanup refused")
	}
	warning := strings.Join(result.Warnings, " ")
	if !strings.Contains(warning, "source session changed after export") || strings.Contains(warning, "\x1b") {
		t.Fatalf("warnings = %q, want plain-text cleanup refusal", warning)
	}
	if findTransferInstance(instancesFromStorage(t, storage), remoteID) == nil {
		t.Fatal("imported local row missing after cleanup refusal")
	}
	bundle.SourceGeneration++
	_, err = MoveRemoteSessionToLocal(context.Background(), storage.Profile(), "lab", remoteID, SessionTransferOptions{TransferID: bundle.TransferID})
	if err == nil || !strings.Contains(err.Error(), "source no longer matches") || cleanupCalls != 1 {
		t.Fatalf("retry after remote generation changed: cleanup called %d times, error = %v", cleanupCalls, err)
	}
}

func TestTransferControlResponsesAreBounded(t *testing.T) {
	runner := &SSHRunner{name: "lab", lastStderr: &lastStderrBox{}}
	runner.runFn = func(_ context.Context, _ ...string) ([]byte, error) {
		return []byte(strings.Repeat("x", int(transferControlOutputLimit)+1)), nil
	}
	if _, err := runner.TransferInfo(context.Background(), "remote-1"); !errors.Is(err, errRemoteOutputTooLarge) {
		t.Fatalf("TransferInfo oversized error = %v, want errRemoteOutputTooLarge", err)
	}
	if _, err := runner.TransferStatus(context.Background(), "transfer-x-1", "remote-1"); !errors.Is(err, errRemoteOutputTooLarge) {
		t.Fatalf("TransferStatus oversized error = %v, want errRemoteOutputTooLarge", err)
	}
}

func TestCleanupTransferredSourceRetainsRunningSource(t *testing.T) {
	skipIfNoTmuxBinary(t)
	storage, _, project := transferSecurityStorage(t, "cleanup_running")
	socket := fmt.Sprintf("xfer-cleanup-%d", time.Now().UnixNano())
	sess := tmux.NewSession(fmt.Sprintf("xfer-cleanup-%d", time.Now().UnixNano()), project)
	sess.SocketName = socket
	if out, err := tmux.Exec(socket, "new-session", "-d", "-s", sess.TmuxName(), "sleep 60").CombinedOutput(); err != nil {
		t.Fatalf("start tmux session: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = tmux.Exec(socket, "kill-server").Run() })
	inst := &Instance{
		ID: "cleanup-running-1", Title: "cleanup running", ProjectPath: project,
		GroupPath: "work", Tool: "shell", Status: StatusStopped, CreatedAt: time.Now(),
		TmuxSocketName: socket, tmuxSession: sess,
	}
	seedTransferSession(t, storage, inst)
	gen := spawnGenerationSnapshot(inst.ID)
	bundle := transferTestBundle("transfer-cleanup-running-1", inst.ID, inst.Tool, project)
	bundle.SourceGeneration = gen
	if err := RecordSessionTransferExport(storage, bundle, inst.Status); err != nil {
		t.Fatal(err)
	}
	result, err := CleanupTransferredSource(storage, inst.ID, "transfer-cleanup-running-1", gen, transferTestReceipt(t, bundle).Fingerprint)
	if err != nil {
		t.Fatalf("CleanupTransferredSource: %v", err)
	}
	if result.Removed || !strings.Contains(result.Reason, "running") {
		t.Fatalf("cleanup result = %+v, want running source retained", result)
	}
	if findTransferInstance(instancesFromStorage(t, storage), inst.ID) == nil {
		t.Fatal("cleanup removed a running source")
	}
}

func TestTransferAllowsProjectUnderClaudetteDirectory(t *testing.T) {
	storage, home, _ := transferSecurityStorage(t, "transfer_claudette")
	dir := filepath.Join(home, ".claudette", "app")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := validateTransferDestinationProject(dir); err != nil {
		t.Fatalf("validateTransferDestinationProject(.claudette) = %v, want allowed", err)
	}
	bundle := transferTestBundle("transfer-claudette-1", "claudette-session-1", "shell", dir)
	if _, err := ImportSessionTransferBundle(storage, bundle); err != nil {
		t.Fatalf("import under .claudette failed: %v", err)
	}
}

func TestTransferSkipsOversizedUnrelatedGeminiChat(t *testing.T) {
	_, _, project := transferSecurityStorage(t, "transfer_gemini_prefix_collision")
	t.Setenv("GEMINI_CLI_HOME", "")
	oldLimit := maxTransferArtifactBytes
	maxTransferArtifactBytes = 512
	t.Cleanup(func() { maxTransferArtifactBytes = oldLimit })
	const targetID = "08e56790-2a84-431a-9cb2-e24649a04585"
	const otherID = "08e56790-4c13-419a-9f50-5777eba29666"
	inst := NewInstanceWithTool("Gemini chat", project, "gemini")
	inst.GeminiSessionID = targetID
	chats, _, err := geminiTransferChatDirs(project)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(chats, 0o700); err != nil {
		t.Fatal(err)
	}
	unrelated := `{"sessionId":"` + otherID + `","messages":[{"content":"` + strings.Repeat("x", 1024) + `"}]}`
	if err := os.WriteFile(filepath.Join(chats, "session-2026-12-16T09-44-08e56790.json"), []byte(unrelated), 0o600); err != nil {
		t.Fatal(err)
	}
	target := `{"sessionId":"` + targetID + `","messages":[]}`
	targetPath := filepath.Join(chats, "session-2026-12-16T09-45-08e56790.json")
	if err := os.WriteFile(targetPath, []byte(target), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := transferGeminiTranscriptPath(inst)
	if err != nil {
		t.Fatalf("transferGeminiTranscriptPath: %v", err)
	}
	if got != targetPath {
		t.Fatalf("transferGeminiTranscriptPath = %q, want %q", got, targetPath)
	}
}

func TestCheckTransferSourceLimits(t *testing.T) {
	oldTotal := maxTransferTotalArtifactBytes
	oldArtifact := maxTransferArtifactBytes
	oldCount := maxTransferArtifactCount
	t.Cleanup(func() {
		maxTransferTotalArtifactBytes = oldTotal
		maxTransferArtifactBytes = oldArtifact
		maxTransferArtifactCount = oldCount
	})
	maxTransferTotalArtifactBytes = 10
	maxTransferArtifactBytes = 8
	maxTransferArtifactCount = 2
	if err := CheckTransferSourceLimits(SessionTransferInfo{Tool: "claude", ArtifactCount: 1, ArtifactBytes: 4, ArtifactMaxBytes: 4}, nil); err != nil {
		t.Fatalf("within source limits: %v", err)
	}
	if err := CheckTransferSourceLimits(SessionTransferInfo{Tool: "claude", ArtifactCount: 1, ArtifactBytes: 4, ArtifactMaxBytes: 9}, nil); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("oversized artifact error = %v", err)
	}
	approved := &SessionTransferPreflightResult{Ready: true, MaxArtifacts: 2, MaxArtifactBytes: 8, MaxTotalArtifactBytes: 4}
	if err := CheckTransferSourceLimits(SessionTransferInfo{Tool: "claude", ArtifactCount: 1, ArtifactBytes: 5, ArtifactMaxBytes: 5}, approved); err == nil || !strings.Contains(err.Error(), "destination limit") {
		t.Fatalf("approved destination total limit error = %v", err)
	}
}

func TestExportSessionTransferPassesApprovedLimits(t *testing.T) {
	runner := &SSHRunner{name: "lab", lastStderr: &lastStderrBox{}}
	var got []string
	runner.runStdinFn = func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
		got = append([]string(nil), args...)
		return nil, errors.New("stub transport failure")
	}
	_, _ = runner.ExportSessionTransfer(context.Background(), "remote-1", TransferExportOptions{
		TransferID: "transfer-limits-1", Stop: true,
		MaxArtifacts: 7, MaxArtifactBytes: 1024, MaxTotalArtifactBytes: 4096,
	})
	joined := strings.Join(got, " ")
	for _, want := range []string{"--max-artifacts 7", "--max-artifact-bytes 1024", "--max-total-artifact-bytes 4096"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("export args = %v, missing %q", got, want)
		}
	}
}
