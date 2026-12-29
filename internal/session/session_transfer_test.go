package session

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const testTransferID = "transfer-session-test-1"

func transferTestReceipt(t *testing.T, bundle *SessionTransferBundle) SessionTransferResult {
	t.Helper()
	hash, err := transferFingerprint(bundle)
	if err != nil {
		t.Fatal(err)
	}
	return SessionTransferResult{Success: true, ID: bundle.Session.ID, Title: bundle.Session.Title, TransferID: bundle.TransferID, Fingerprint: hash, Artifacts: len(bundle.Artifacts)}
}

func gzipTransferTestData(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func transferTestSetup(t *testing.T, home string) (*Storage, string) {
	t.Helper()
	return transferTestStorage(t, home, "transfer_test"), home
}

func transferTestStorage(t *testing.T, home, profile string) *Storage {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	t.Setenv("AGENTDECK_PROFILE", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	storage, err := NewStorageWithProfile(profile)
	if err != nil {
		t.Fatalf("NewStorageWithProfile: %v", err)
	}
	t.Cleanup(func() { _ = storage.Close() })
	return storage
}

func saveTransferRemoteConfig(t *testing.T, remoteName string) {
	t.Helper()
	cfg, err := LoadUserConfig()
	if err != nil {
		t.Fatalf("LoadUserConfig: %v", err)
	}
	if cfg == nil {
		cfg = &UserConfig{}
	}
	if cfg.Remotes == nil {
		cfg.Remotes = map[string]RemoteConfig{}
	}
	cfg.Remotes[remoteName] = RemoteConfig{Host: "fake@example.invalid"}
	if err := SaveUserConfig(cfg); err != nil {
		t.Fatalf("SaveUserConfig: %v", err)
	}
	ClearUserConfigCache()
}

func seedTransferSession(t *testing.T, storage *Storage, inst *Instance) {
	t.Helper()
	tree := NewGroupTree([]*Instance{inst})
	if err := storage.InsertSessionAndVerify(inst, tree); err != nil {
		t.Fatalf("seed transfer session: %v", err)
	}
}

func TestSessionTransferRoundTripOpenCodeExport(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "project")
	script := filepath.Join(root, "opencode")
	for _, dir := range []string{project, filepath.Join(root, "src"), filepath.Join(root, "dst")} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Match OpenCode's CLI contract, including a conflict that exits successfully.
	shim := `#!/bin/sh
set -eu
case "$*" in
  "session "*)
    test "$OPENCODE_DISABLE_PROJECT_CONFIG" = 1 && test -z "$(ls -A .)" || exit 2
    case "$PWD" in "$XDG_DATA_HOME"/agent-deck/*) ;; *) exit 2 ;; esac
    ;;
esac
case "$*" in
  --version) echo "2.5.1" ;;
  "session export ses_transfer")
    cat "$HOME/native-chat.json" ;;
  "api session.list --param parentID=ses_transfer --param limit=1")
    echo '{"data":[]}' ;;
  "api session.remove --param sessionID=ses_transfer")
    rm "$HOME/native-chat.json"
    echo '{"data":true}' ;;
  "session import "*)
    test "$4" = --directory
    test "$5" = "$TRANSFER_PROJECT"
    if test -e "$HOME/native-chat.json"; then
      echo 'Session already exists' >&2
      exit 0
    fi
    ! grep -Eq '"permissions"|"parentID"' "$3" || exit 2
    cp "$3" "$HOME/native-chat.json"
    echo 'Imported session: ses_transfer' ;;
  *) exit 2 ;;
esac
`
	canonicalProject, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TRANSFER_PROJECT", canonicalProject)
	if err := os.WriteFile(script, []byte(shim), 0o700); err != nil {
		t.Fatal(err)
	}
	src, srcHome := transferTestSetup(t, filepath.Join(root, "src"))
	inst := NewInstanceWithTool("native chat", project, "opencode")
	inst.Command = script
	inst.OpenCodeSessionID = "ses_transfer"
	chat := `{"info":{"id":"ses_transfer","parentID":"ses_other","permissions":[{"action":"shell","permission":"allow"}],"location":{"directory":` +
		strconv.Quote(project) + `}},"messages":[{"id":"msg_transfer","text":"remember ROUNDTRIP"}]}`
	if err := os.WriteFile(filepath.Join(srcHome, "native-chat.json"), []byte(chat), 0o600); err != nil {
		t.Fatal(err)
	}
	bundle, err := BuildSessionTransferBundle(src, inst, nil, nil, false, testTransferID)
	if err != nil {
		t.Fatal(err)
	}
	if len(bundle.Artifacts) != 1 || len(bundle.Warnings) != 0 {
		t.Fatalf("exported %d artifacts with warnings %v, want one native export", len(bundle.Artifacts), bundle.Warnings)
	}

	dst, dstHome := transferTestSetup(t, filepath.Join(root, "dst"))
	cfg, err := LoadUserConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.OpenCode.Command = script
	autoTrust := true
	cfg.Security.AutoTrustFolders = &autoTrust
	if err := SaveUserConfig(cfg); err != nil {
		t.Fatal(err)
	}
	ClearUserConfigCache()
	preflight := &SessionTransferPreflight{
		TransferID: bundle.TransferID, SessionID: inst.ID, Title: inst.Title,
		ProjectPath: project, Tool: inst.Tool, ArtifactCount: 1, OpenCodeExport: true,
	}
	if _, err := PreflightSessionTransferImport(dst, preflight); err == nil || !strings.Contains(err.Error(), "trusted_folders") {
		t.Fatalf("untrusted native preflight = %v", err)
	}
	if _, err := ImportSessionTransferBundle(dst, bundle); err == nil || !strings.Contains(err.Error(), "trusted_folders") {
		t.Fatalf("untrusted native import = %v", err)
	}
	cfg.Security.TrustedFolders = []string{project}
	if err := SaveUserConfig(cfg); err != nil {
		t.Fatal(err)
	}
	ClearUserConfigCache()
	ready, err := PreflightSessionTransferImport(dst, preflight)
	if err != nil || !ready.OpenCodeExport {
		t.Fatalf("native preflight = %+v, %v", ready, err)
	}
	ready.OpenCodeExport = false // an Agent Deck that predates native chat imports
	if err := checkTransferPreflightStats(preflight, ready); err == nil {
		t.Fatal("an older destination acknowledged an unsupported OpenCode chat import")
	}
	dstChat := filepath.Join(dstHome, "native-chat.json")
	if err := os.WriteFile(dstChat, []byte(strings.Replace(chat, "ROUNDTRIP", "existing", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ImportSessionTransferBundle(dst, bundle); err == nil || !strings.Contains(err.Error(), "existing") {
		t.Fatalf("import over unrelated destination history = %v", err)
	}
	if row, err := dst.GetDB().LoadInstanceByID(inst.ID); err != nil || row != nil {
		t.Fatalf("failed import published a deck row: %v, %v", row, err)
	}
	if err := os.Remove(dstChat); err != nil {
		t.Fatal(err)
	}

	if _, err := dst.GetDB().DB().Exec(`CREATE TRIGGER refuse_move BEFORE INSERT ON instances BEGIN SELECT RAISE(ABORT, 'no space'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := ImportSessionTransferBundle(dst, bundle); err == nil {
		t.Fatal("row insertion unexpectedly succeeded")
	}
	if _, err := os.Stat(dstChat); !os.IsNotExist(err) {
		t.Fatalf("failed row publication left native chat: %v", err)
	}
	if err := os.WriteFile(dstChat, []byte(chat), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ImportSessionTransferBundle(dst, bundle); err == nil {
		t.Fatal("expected failed publication for existing chat")
	}
	if got, err := os.ReadFile(dstChat); err != nil || string(got) != chat {
		t.Fatal("rollback removed a pre-existing chat")
	}
	if err := os.Remove(dstChat); err != nil {
		t.Fatal(err)
	}
	if _, err := dst.GetDB().DB().Exec(`DROP TRIGGER refuse_move`); err != nil {
		t.Fatal(err)
	}

	result, err := ImportSessionTransferBundle(dst, bundle)
	if err != nil || !result.Success || result.Started {
		t.Fatalf("native import = %+v, %v", result, err)
	}
	body, err := os.ReadFile(dstChat)
	if err != nil || !bytes.Contains(body, []byte("remember ROUNDTRIP")) {
		t.Fatalf("destination transcript = %s, %v", body, err)
	}
	moved := findTransferInstance(instancesFromStorage(t, dst), inst.ID)
	if moved == nil || moved.OpenCodeSessionID != inst.OpenCodeSessionID {
		t.Fatalf("destination lost the resume binding: %+v", moved)
	}
	if err := dst.DeleteInstance(inst.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := ImportSessionTransferBundle(dst, bundle); err != nil {
		t.Fatalf("retry after the chat was committed but before the deck row was recorded: %v", err)
	}
}

func TestSessionTransferRoundTripOMP(t *testing.T) {
	root := t.TempDir()
	src, srcHome := transferTestSetup(t, filepath.Join(root, "src"))
	inst := NewInstanceWithTool("OMP chat", root, "omp")
	chat := filepath.Join(".omp", "agent-deck", inst.ID, "2026-12-15_session.jsonl")
	other := filepath.Join(filepath.Dir(chat), "2026-12-16_session.jsonl")
	body := []byte("{\"type\":\"session\",\"id\":\"omp-conversation\"}\n{\"type\":\"message\"}\n")
	if err := os.MkdirAll(filepath.Dir(filepath.Join(srcHome, chat)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcHome, chat), body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcHome, other), []byte(`{"type":"session","id":"other"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := os.Chtimes(filepath.Join(srcHome, chat), now, now); err != nil {
		t.Fatal(err)
	}
	yesterday := now.Add(-24 * time.Hour)
	if err := os.Chtimes(filepath.Join(srcHome, other), yesterday, yesterday); err != nil {
		t.Fatal(err)
	}
	bundle, err := BuildSessionTransferBundle(src, inst, nil, nil, false, testTransferID)
	if err != nil {
		t.Fatal(err)
	}
	dst, dstHome := transferTestSetup(t, filepath.Join(root, "dst"))
	result, err := ImportSessionTransferBundle(dst, bundle)
	if err != nil || result.Artifacts != 2 {
		t.Fatalf("OMP import = %+v, %v", result, err)
	}
	if got, err := os.ReadFile(filepath.Join(dstHome, chat)); err != nil || !bytes.Equal(got, body) {
		t.Fatalf("destination transcript = %s, %v", got, err)
	}
	resumed, err := os.Stat(filepath.Join(dstHome, chat))
	if err != nil {
		t.Fatal(err)
	}
	older, err := os.Stat(filepath.Join(dstHome, other))
	if err != nil {
		t.Fatal(err)
	}
	if !resumed.ModTime().After(older.ModTime()) {
		t.Fatal("OMP --continue would select the wrong transcript")
	}
}

func TestTransferRejectsOMPChatsWithExternalImages(t *testing.T) {
	storage, home, project := transferSecurityStorage(t, "transfer_omp_blob")
	inst := NewInstanceWithTool("OMP chat", project, "omp")
	chat := filepath.Join(home, ".omp", "agent-deck", inst.ID, "2026-12-16_session.jsonl")
	body := []byte(`{"type":"session","id":"omp-conversation"}` + "\n" +
		`{"type":"message","message":{"content":[{"type":"image","data":"blob:sha256:` + strings.Repeat("a", 64) + `"}]}}` + "\n")
	if err := os.MkdirAll(filepath.Dir(chat), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(chat, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ProbeTransferInfo(inst, nil); err == nil || !strings.Contains(err.Error(), "external") {
		t.Errorf("OMP source discovery accepted an external image: %v", err)
	}
	if err := os.Remove(chat); err != nil {
		t.Fatal(err)
	}
	bundle := transferTestBundle(testTransferID, inst.ID, "omp", project)
	bundle.Artifacts = []SessionTransferArtifact{{Kind: "omp", Path: filepath.Base(chat), Gzip: gzipTransferTestData(t, body)}}
	if _, err := ImportSessionTransferBundle(storage, bundle); err == nil || !strings.Contains(err.Error(), "external") {
		t.Errorf("OMP destination accepted an external image: %v", err)
	}
}

func TestTransferRejectsOversizedGeminiChat(t *testing.T) {
	_, _, project := transferSecurityStorage(t, "transfer_gemini_limit")
	t.Setenv("GEMINI_CLI_HOME", "")
	oldLimit := maxTransferArtifactBytes
	maxTransferArtifactBytes = 512
	t.Cleanup(func() { maxTransferArtifactBytes = oldLimit })
	inst := NewInstanceWithTool("Gemini chat", project, "gemini")
	inst.GeminiSessionID = "08e56790-2a84-431a-9cb2-e24649a04585"
	chats, _, err := geminiTransferChatDirs(project)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(chats, 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"sessionId":"` + inst.GeminiSessionID + `","messages":[{"content":"` + strings.Repeat("x", 1024) + `"}]}`
	if err := os.WriteFile(filepath.Join(chats, "session-2026-12-16T09-45-08e56790.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := transferGeminiTranscriptPath(inst); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversized Gemini chat silently omitted: %v", err)
	}
}

func TestSessionTransferRoundTripGeminiRegisteredJSONL(t *testing.T) {
	root := t.TempDir()
	const sid = "08e56790-2a84-431a-9cb2-e24649a04585"
	const filename = "session-2026-12-16T09-45-08e56790.jsonl"
	register := func(slug string) {
		t.Helper()
		data, err := json.Marshal(map[string]any{"projects": map[string]string{root: slug}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(geminiUserDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(geminiUserDir(), "projects.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GEMINI_CLI_HOME", "")
	src, _ := transferTestSetup(t, filepath.Join(root, "src"))
	register("project-1")
	inst := NewInstanceWithTool("Gemini chat", root, "gemini")
	inst.GeminiSessionID = sid
	chats := filepath.Join(geminiUserDir(), "tmp", "project-1", "chats")
	if err := os.MkdirAll(chats, 0o700); err != nil {
		t.Fatal(err)
	}
	chat := []byte(`{"sessionId":"` + sid + `","projectHash":"hash"}` + "\n" +
		`{"id":"message","type":"user","content":"remember ROUNDTRIP"}` + "\n")
	if err := os.WriteFile(filepath.Join(chats, filename), chat, 0o600); err != nil {
		t.Fatal(err)
	}
	other := bytes.Replace(chat, []byte(sid), []byte("08e56790-4c13-419a-9f50-5777eba29666"), 1)
	if err := os.WriteFile(filepath.Join(chats, "session-2026-12-16T09-44-08e56790.jsonl"), other, 0o600); err != nil {
		t.Fatal(err)
	}
	bundle, err := BuildSessionTransferBundle(src, inst, nil, nil, false, testTransferID)
	if err != nil {
		t.Fatal(err)
	}
	dst, _ := transferTestSetup(t, filepath.Join(root, "dst"))
	register("project-2")
	result, err := ImportSessionTransferBundle(dst, bundle)
	if err != nil || result.Artifacts != 1 {
		t.Fatalf("Gemini import = %+v, %v", result, err)
	}
	moved := findTransferInstance(instancesFromStorage(t, dst), inst.ID)
	if moved == nil || moved.GeminiSessionID != sid {
		t.Fatalf("destination lost the Gemini session ID: %+v", moved)
	}
	path := filepath.Join(geminiUserDir(), "tmp", "project-2", "chats", filename)
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, chat) {
		t.Fatalf("destination transcript = %s, %v", got, err)
	}
}

func TestSessionTransferRoundTripPreservesMetadataAndClaudeTranscript(t *testing.T) {
	home := t.TempDir()
	srcHome := filepath.Join(home, "src")
	dstHome := filepath.Join(home, "dst")
	if err := os.MkdirAll(srcHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dstHome, 0o700); err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(home, "project")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	src, _ := transferTestSetup(t, srcHome)
	inst := NewInstanceWithTool("transfer me", project, "claude")
	inst.ID = "transfer-session-1"
	inst.Title = "transfer me"
	inst.GroupPath = "team/research"
	inst.Account = ""
	inst.ClaudeSessionID = "11111111-1111-1111-1111-111111111111"
	inst.ClaudeDetectedAt = time.Unix(1700000000, 0).UTC()
	inst.ToolOptionsJSON = json.RawMessage(`{"dangerously_skip_permissions":true}`)
	inst.Notes = "keep these notes"
	inst.Favorite = true
	seedTransferSession(t, src, inst)

	projectKey := ConvertToClaudeDirName(inst.EffectiveWorkingDir())
	transcriptDir := filepath.Join(srcHome, ".claude", "projects", projectKey)
	if err := os.MkdirAll(filepath.Join(transcriptDir, inst.ClaudeSessionID, "subagents"), 0o700); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(transcriptDir, inst.ClaudeSessionID+".jsonl")
	transcriptBody := "{\"type\":\"user\",\"message\":{\"role\":\"user\",\"content\":\"hello\"}}\n"
	if err := os.WriteFile(transcript, []byte(transcriptBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(transcriptDir, inst.ClaudeSessionID, "subagents", "worker.jsonl"), []byte("{\"type\":\"assistant\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	results := filepath.Join(transcriptDir, inst.ClaudeSessionID, "tool-results")
	if err := os.Mkdir(results, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(results, "toolu_123.txt"), []byte("tool output"), 0o600); err != nil {
		t.Fatal(err)
	}

	instances, groups, err := src.LoadWithGroups()
	if err != nil {
		t.Fatalf("load source: %v", err)
	}
	bundle, err := BuildSessionTransferBundle(src, inst, instances, groups, false, testTransferID)
	if err != nil {
		t.Fatalf("BuildSessionTransferBundle: %v", err)
	}
	if len(bundle.Artifacts) != 3 {
		t.Fatalf("artifacts = %d, want transcript, subagent and tool result", len(bundle.Artifacts))
	}
	if bundle.Group == nil || bundle.Group.Path != "team/research" {
		t.Fatalf("bundle group = %+v, want team/research", bundle.Group)
	}
	if bundle.Session.TmuxSession != "" || bundle.Session.Status != StatusStopped {
		t.Fatalf("bundle runtime fields not cleared: tmux=%q status=%q", bundle.Session.TmuxSession, bundle.Session.Status)
	}

	dst, _ := transferTestSetup(t, dstHome)
	result, err := ImportSessionTransferBundle(dst, bundle)
	if err != nil {
		t.Fatalf("ImportSessionTransferBundle: %v", err)
	}
	if !result.Success || result.ID != inst.ID || result.Title != "transfer me" || result.Artifacts != 3 {
		t.Fatalf("import result = %+v", result)
	}
	row, err := dst.GetDB().LoadInstanceByID(inst.ID)
	if err != nil || row == nil {
		t.Fatalf("destination row: %v, %v", row, err)
	}
	if row.Title != inst.Title || row.ProjectPath != project || row.GroupPath != inst.GroupPath {
		t.Fatalf("destination row metadata = %+v", row)
	}
	if row.Status != string(StatusStopped) || row.TmuxSession == "" {
		t.Fatalf("destination runtime fields = status %q tmux %q", row.Status, row.TmuxSession)
	}
	dstInst := findTransferInstance(instancesFromStorage(t, dst), inst.ID)
	if dstInst == nil {
		t.Fatal("destination session did not load")
	}
	if dstInst.ClaudeSessionID != inst.ClaudeSessionID || dstInst.Notes != inst.Notes || !dstInst.Favorite {
		t.Fatalf("destination session fields = %+v", dstInst)
	}

	dstTranscript := filepath.Join(dstHome, ".claude", "projects", projectKey, inst.ClaudeSessionID+".jsonl")
	got, err := os.ReadFile(dstTranscript)
	if err != nil {
		t.Fatalf("read destination transcript: %v", err)
	}
	if string(got) != transcriptBody {
		t.Fatalf("destination transcript = %q, want %q", got, transcriptBody)
	}
	subagent, err := os.ReadFile(filepath.Join(dstHome, ".claude", "projects", projectKey, inst.ClaudeSessionID, "subagents", "worker.jsonl"))
	if err != nil {
		t.Fatalf("read destination subagent transcript: %v", err)
	}
	if string(subagent) != "{\"type\":\"assistant\"}\n" {
		t.Fatalf("destination subagent transcript = %q", subagent)
	}
	toolResult, err := os.ReadFile(filepath.Join(dstHome, ".claude", "projects", projectKey, inst.ClaudeSessionID, "tool-results", "toolu_123.txt"))
	if err != nil || string(toolResult) != "tool output" {
		t.Fatalf("destination tool result = %q, %v", toolResult, err)
	}

	retry, err := ImportSessionTransferBundle(dst, bundle)
	if err != nil {
		t.Fatalf("idempotent duplicate import failed: %v", err)
	}
	if !retry.Success || !retry.AlreadyImported || retry.ID != inst.ID {
		t.Fatalf("idempotent duplicate import result = %+v", retry)
	}
}

func instancesFromStorage(t *testing.T, storage *Storage) []*Instance {
	t.Helper()
	instances, _, err := storage.LoadWithGroups()
	if err != nil {
		t.Fatalf("load destination: %v", err)
	}
	return instances
}

func TestSessionTransferBundleValidationRejectsUnsafeInput(t *testing.T) {
	valid := &SessionTransferBundle{
		Version:    SessionTransferBundleVersion,
		TransferID: testTransferID,
		Session: &InstanceData{
			ID:          "abcdef01-1700000000",
			Title:       "safe",
			ProjectPath: "/tmp/project",
			Tool:        "shell",
		},
	}
	if err := validateSessionTransferBundle(valid); err != nil {
		t.Fatalf("valid bundle rejected: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*SessionTransferBundle)
		want   string
	}{
		{"version", func(b *SessionTransferBundle) { b.Version = 99 }, "unsupported"},
		{"missing session", func(b *SessionTransferBundle) { b.Session = nil }, "no session"},
		{"bad id", func(b *SessionTransferBundle) { b.Session.ID = "../bad" }, "invalid session id"},
		{"relative path", func(b *SessionTransferBundle) { b.Session.ProjectPath = "relative/path" }, "invalid project path"},
		{"path traversal artifact", func(b *SessionTransferBundle) {
			b.Artifacts = []SessionTransferArtifact{{Kind: "claude", Path: "../escape"}}
		}, "escapes"},
		{"unknown artifact kind", func(b *SessionTransferBundle) {
			b.Artifacts = []SessionTransferArtifact{{Kind: "shell", Path: "x"}}
		}, "unsupported transfer artifact kind"},
		{"control char path", func(b *SessionTransferBundle) { b.Session.ProjectPath = "/tmp/bad\x1b" }, "invalid project path"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bundle := *valid
			sessionCopy := *valid.Session
			bundle.Session = &sessionCopy
			tc.mutate(&bundle)
			err := validateSessionTransferBundle(&bundle)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("validate error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestMoveLocalSessionToRemoteImportsAndDeletesSource(t *testing.T) {
	home := t.TempDir()
	storage := transferTestStorage(t, home, "transfer_move_src")
	saveTransferRemoteConfig(t, "lab")
	project := filepath.Join(home, "project")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	inst := &Instance{
		ID:          "local-move-1000",
		Title:       "move to lab",
		ProjectPath: project,
		GroupPath:   "work",
		Tool:        "shell",
		Status:      StatusStopped,
		CreatedAt:   time.Now(),
	}
	seedTransferSession(t, storage, inst)

	var gotBundle SessionTransferBundle
	var called []string
	genBefore := spawnGenerationSnapshot(inst.ID)
	runner := &SSHRunner{name: "lab", lastStderr: &lastStderrBox{}}
	runner.runFn = func(_ context.Context, args ...string) ([]byte, error) {
		called = append(called, strings.Join(args, " "))
		return nil, nil
	}
	runner.runStdinFn = func(_ context.Context, stdin []byte, args ...string) ([]byte, error) {
		called = append(called, strings.Join(args, " "))
		if len(args) >= 2 && args[0] == "session" && args[1] == "transfer-preflight" {
			return []byte(`{"ready":true,"max_artifacts":100,"max_artifact_bytes":1048576,"max_total_artifact_bytes":1048576}`), nil
		}
		if len(args) < 2 || args[0] != "session" || args[1] != "transfer-import" {
			return nil, errors.New("unexpected command " + strings.Join(args, " "))
		}
		if err := json.Unmarshal(stdin, &gotBundle); err != nil {
			return nil, err
		}
		if !instanceSpawnLockHeld(inst.ID) {
			return nil, errors.New("transfer-import ran without holding the local source spawn lock")
		}
		row, err := storage.GetDB().LoadInstanceByID(inst.ID)
		if err != nil || row == nil {
			return nil, errors.New("source row was removed before import")
		}
		return json.Marshal(transferTestReceipt(t, &gotBundle))
	}
	oldRunner := newSessionTransferRunner
	newSessionTransferRunner = func(string, RemoteConfig) *SSHRunner { return runner }
	t.Cleanup(func() { newSessionTransferRunner = oldRunner })

	result, err := MoveLocalSessionToRemote(context.Background(), "transfer_move_src", "lab", inst.ID, SessionTransferOptions{})
	if err != nil {
		t.Fatalf("MoveLocalSessionToRemote: %v", err)
	}
	if result.From != "local" || result.To != "remote:lab" || result.ID != inst.ID {
		t.Fatalf("result = %+v", result)
	}
	if gotBundle.Version != SessionTransferBundleVersion || gotBundle.Session == nil || gotBundle.Session.ID != inst.ID {
		t.Fatalf("remote received bundle = %+v", gotBundle)
	}
	if gotBundle.Session.ProjectPath != project || gotBundle.Session.GroupPath != "work" || gotBundle.Session.Status != StatusStopped {
		t.Fatalf("remote received session = %+v", gotBundle.Session)
	}
	row, err := storage.GetDB().LoadInstanceByID(inst.ID)
	if err != nil {
		t.Fatalf("load source row: %v", err)
	}
	if row != nil {
		t.Fatalf("source row survived the move: %+v", row)
	}
	if len(called) != 2 || !strings.Contains(called[0], "transfer-preflight") || !strings.Contains(called[1], "transfer-import") {
		t.Fatalf("remote calls = %v, want transfer-preflight then transfer-import", called)
	}
	if instanceSpawnLockHeld(inst.ID) {
		t.Fatal("local source spawn lock was not released after the move")
	}
	if !spawnedSince(inst.ID, genBefore) {
		t.Fatal("move did not advance the source spawn generation to fence a queued start")
	}
}

func TestMoveRemoteSessionToLocalImportsAndDeletesRemoteSource(t *testing.T) {
	home := t.TempDir()
	storage := transferTestStorage(t, home, "transfer_move_dst")
	saveTransferRemoteConfig(t, "lab")
	project := filepath.Join(home, "project")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	remoteID := "remote-move-1000"
	bundle := SessionTransferBundle{
		Version:    SessionTransferBundleVersion,
		TransferID: testTransferID,
		Session: &InstanceData{
			ID:          remoteID,
			Title:       "bring me home",
			ProjectPath: project,
			GroupPath:   "personal",
			Tool:        "shell",
			Status:      StatusRunning,
		},
	}
	var calls []string
	var cleanupCall string
	committedBeforeCleanup := false
	bundle.SourceGeneration = 7
	runner := &SSHRunner{name: "lab", lastStderr: &lastStderrBox{}}
	runner.runFn = func(_ context.Context, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		switch {
		case len(args) >= 2 && args[0] == "session" && args[1] == "transfer-info":
			return []byte(`{"id":"remote-move-1000","title":"bring me home","tool":"shell","status":"idle","project_path":"` + project + `","group_path":"personal","running":false,"busy":false}`), nil
		case len(args) >= 3 && args[0] == "session" && args[1] == "transfer-cleanup":
			row, err := storage.GetDB().LoadInstanceByID(remoteID)
			if err != nil || row == nil || ReadTransferIDFromToolData(row.ToolData) != bundle.TransferID {
				t.Fatalf("local transfer %q was not committed before remote removal: %v, %v", bundle.TransferID, row, err)
			}
			committedBeforeCleanup = true
			cleanupCall = strings.Join(args, " ")
			return []byte(`{"success":true,"removed":true}`), nil
		default:
			return nil, errors.New("unexpected command " + strings.Join(args, " "))
		}
	}
	runner.runStdinFn = func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		if len(args) >= 2 && args[0] == "session" && args[1] == "transfer-export" {
			if !strings.Contains(strings.Join(args, " "), "--expected-id "+remoteID) {
				t.Fatalf("export did not require the selected remote ID: %v", args)
			}
			// The orchestration asks export to carry the transfer id it
			// preflighted; answer with that same id.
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
		return nil, errors.New("unexpected stdin command " + strings.Join(args, " "))
	}
	oldRunner := newSessionTransferRunner
	newSessionTransferRunner = func(string, RemoteConfig) *SSHRunner { return runner }
	t.Cleanup(func() { newSessionTransferRunner = oldRunner })

	result, err := MoveRemoteSessionToLocal(context.Background(), "transfer_move_dst", "lab", remoteID, SessionTransferOptions{})
	if err != nil {
		t.Fatalf("MoveRemoteSessionToLocal: %v", err)
	}
	if result.From != "remote:lab" || result.To != "local" || result.ID != remoteID || result.Started {
		t.Fatalf("result = %+v", result)
	}
	row, err := storage.GetDB().LoadInstanceByID(remoteID)
	if err != nil || row == nil {
		t.Fatalf("local row = %+v, err %v", row, err)
	}
	if row.Title != "bring me home" || row.GroupPath != "personal" || row.ProjectPath != project {
		t.Fatalf("local row = %+v", row)
	}
	if !committedBeforeCleanup {
		t.Fatal("local destination row was not committed before remote cleanup")
	}
	sawRemove := false
	for _, call := range calls {
		if strings.Contains(call, "session transfer-cleanup remote-move-1000") {
			sawRemove = true
		}
		if strings.Contains(call, "--force") {
			t.Fatalf("remote calls = %v, cleanup must not force-remove a running source", calls)
		}
	}
	if !sawRemove {
		t.Fatalf("remote calls = %v, want transfer-specific source cleanup", calls)
	}
	if !result.SourceRemoved {
		t.Fatal("successful cleanup did not mark the remote source removed")
	}
	if !strings.Contains(cleanupCall, "transfer-cleanup remote-move-1000 "+bundle.TransferID+" 7 --fingerprint "+transferTestReceipt(t, &bundle).Fingerprint) {
		t.Fatalf("cleanup call = %q, want transfer id, source generation and fingerprint", cleanupCall)
	}
}

func TestMoveRemoteSessionToLocalRefusesBusyBeforeExport(t *testing.T) {
	home := t.TempDir()
	_ = transferTestStorage(t, home, "transfer_busy_dst")
	saveTransferRemoteConfig(t, "lab")
	var calls []string
	runner := &SSHRunner{name: "lab", lastStderr: &lastStderrBox{}}
	runner.runFn = func(_ context.Context, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		return []byte(`{"id":"remote-busy-1000","title":"busy","tool":"claude","status":"running","running":true,"busy":true,"activity":"turn"}`), nil
	}
	runner.runStdinFn = func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		return nil, errors.New("export must not run while busy")
	}
	oldRunner := newSessionTransferRunner
	newSessionTransferRunner = func(string, RemoteConfig) *SSHRunner { return runner }
	t.Cleanup(func() { newSessionTransferRunner = oldRunner })

	_, err := MoveRemoteSessionToLocal(context.Background(), "transfer_busy_dst", "lab", "remote-busy-1000", SessionTransferOptions{})
	var busy *TransferBusyError
	if !errors.As(err, &busy) {
		t.Fatalf("error = %v, want TransferBusyError", err)
	}
	if busy.Info.Activity != "turn" {
		t.Fatalf("busy info = %+v", busy.Info)
	}
	if len(calls) != 1 || !strings.Contains(calls[0], "transfer-info") {
		t.Fatalf("calls = %v, want only transfer-info before confirmation", calls)
	}
}

func TestRemoteExportBusyErrorDecodesAsTransferBusy(t *testing.T) {
	runner := &SSHRunner{name: "lab", lastStderr: &lastStderrBox{}}
	runner.runStdinFn = func(_ context.Context, _ []byte, _ ...string) ([]byte, error) {
		return []byte(`{"success":false,"error":"session is mid-turn","code":"SESSION_BUSY","id":"remote-busy","title":"busy","tool":"claude","status":"running","running":true,"busy":true,"activity":"turn"}`), errors.New("exit status 1")
	}
	_, err := runner.ExportSessionTransfer(context.Background(), "remote-busy", TransferExportOptions{Stop: true})
	var busy *TransferBusyError
	if !errors.As(err, &busy) || busy.Info.Activity != "turn" {
		t.Fatalf("ExportSessionTransfer error = %v, want TransferBusyError", err)
	}
}

func TestImportSessionTransferBundleDoesNotStartWhenSourceRan(t *testing.T) {
	home := t.TempDir()
	storage := transferTestStorage(t, home, "transfer_start_src")
	project := filepath.Join(home, "project")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(home, "must-not-exist")
	bundle := &SessionTransferBundle{
		Version:    SessionTransferBundleVersion,
		TransferID: testTransferID,
		WasRunning: true,
		Session: &InstanceData{
			ID:          "transfer-start-1000",
			Title:       "running shell move",
			ProjectPath: project,
			GroupPath:   "work",
			Tool:        "shell",
			Command:     "touch " + marker,
			Status:      StatusRunning,
		},
	}
	result, err := ImportSessionTransferBundle(storage, bundle)
	if err != nil {
		t.Fatalf("ImportSessionTransferBundle: %v", err)
	}
	if result.Started {
		t.Fatalf("import result = %+v, must not auto-start destination session", result)
	}
	if !result.WasRunning || len(result.Warnings) == 0 || !strings.Contains(strings.Join(result.Warnings, " "), "not started automatically") {
		t.Fatalf("import result = %+v, want a manual-start warning", result)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("imported bundle command was executed: stat marker = %v", err)
	}
	inst := findTransferInstance(instancesFromStorage(t, storage), bundle.Session.ID)
	if inst == nil {
		t.Fatal("imported session not found")
	}
	if inst.Command != "" {
		t.Fatalf("shell command from bundle was retained: %q", inst.Command)
	}
	if inst.GetStatusThreadSafe() != StatusStopped {
		t.Fatalf("imported session status = %q, want stopped", inst.GetStatusThreadSafe())
	}
}

func TestSessionTransferImportRejectsMissingProjectPath(t *testing.T) {
	home := t.TempDir()
	storage, _ := transferTestSetup(t, home)
	inst := NewInstanceWithTool("missing path", filepath.Join(home, "does-not-exist"), "shell")
	inst.ID = "transfer-missing-path"
	bundle := &SessionTransferBundle{
		Version:    SessionTransferBundleVersion,
		TransferID: testTransferID,
		Session: &InstanceData{
			ID:          inst.ID,
			Title:       inst.Title,
			ProjectPath: inst.ProjectPath,
			Tool:        "shell",
		},
	}
	if _, err := ImportSessionTransferBundle(storage, bundle); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("import missing path error = %v, want does-not-exist refusal", err)
	}
}
