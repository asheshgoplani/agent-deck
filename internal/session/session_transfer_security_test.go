package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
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
	dataDir, err := GetAgentDeckDir()
	if err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{
		claude, codex, geminiUserDir(), filepath.Join(home, ".pi"),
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
			return nil, errors.New("connection reset after upload")
		}
		return nil, fmt.Errorf("unexpected stdin command %v", args)
	}
	runner.runFn = func(_ context.Context, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		if len(args) >= 5 && args[0] == "session" && args[1] == "transfer-status" && args[2] == transferID && args[3] == inst.ID {
			payload, _ := json.Marshal(SessionTransferStatusResult{
				Found: true, ID: inst.ID, Title: inst.Title, TransferID: transferID,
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
		{Kind: "claude", Path: bundle.Session.ClaudeSessionID + "/sub.jsonl", Gzip: gzipTransferTestData(t, []byte("b"))},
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

func TestBuildTransferWarnsWhenBoundConversationHistoryIsMissing(t *testing.T) {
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
	bundle, err := BuildSessionTransferBundle(storage, loaded, instances, groups, false, testTransferID)
	if err != nil {
		t.Fatalf("BuildSessionTransferBundle: %v", err)
	}
	if len(bundle.Artifacts) != 0 {
		t.Fatalf("artifacts = %d, want none", len(bundle.Artifacts))
	}
	if !strings.Contains(strings.Join(bundle.Warnings, " "), "was not found") {
		t.Fatalf("warnings = %v, want missing-history warning", bundle.Warnings)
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
		t.Fatal(err)
	}
	if !info.Running || !info.Busy || info.Activity != "shell" {
		paneCmd, dead, paneErr := sess.PrimaryPaneCommand()
		t.Fatalf("ProbeTransferInfo = %+v, want running busy shell on non-default socket (paneCmd=%q dead=%v err=%v busyHelper=%v)", info, paneCmd, dead, paneErr, shellCommandRunningForTransfer(inst))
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
		t.Fatal(err)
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
