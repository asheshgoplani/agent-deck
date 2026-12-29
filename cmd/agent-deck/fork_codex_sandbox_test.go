package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/git"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// `session fork --sandbox` of a Codex session with instruction files: Codex
// runs in the container, where this host's identity file does not exist. The
// first launch must carry the instructions, not point at that file.
func TestSessionFork_CodexSandboxCarriesInstructions(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", "")
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)

	const sid = "0197aaaa-bbbb-7ccc-8ddd-eeeeffff0001"
	day := filepath.Join(home, ".codex", "sessions", "2026", "09", "23")
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	meta := fmt.Sprintf(`{"timestamp":"2026-09-23T07:59:36.742Z","type":"session_meta","payload":{"id":%q,"cwd":%q,"source":"cli"}}`+"\n", sid, home)
	if err := os.WriteFile(filepath.Join(day, "rollout-2026-09-23T09-58-25-"+sid+".jsonl"), []byte(meta), 0o600); err != nil {
		t.Fatal(err)
	}
	role := filepath.Join(home, "role.md")
	if err := os.WriteFile(role, []byte("Role ROLE-MARKER-91c2\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	source := session.NewInstanceWithGroupAndTool("cdx-parent", home, "cdx-group", "codex")
	source.Command = "codex"
	source.CodexSessionID = sid
	source.InstructionsFiles = []string{role}
	profile := "codex_fork_sandbox"
	storage, err := session.NewStorageWithProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = storage.Close() })
	if err := storage.SaveWithGroups([]*session.Instance{source}, session.NewGroupTreeWithGroups([]*session.Instance{source}, nil)); err != nil {
		t.Fatal(err)
	}

	var forked *session.Instance
	oldHook := sessionForkBeforeStartHook
	sessionForkBeforeStartHook = func(_ *session.Instance, f *session.Instance, _ git.WorktreeStateOptions) { forked = f }
	t.Cleanup(func() { sessionForkBeforeStartHook = oldHook })
	fork := func(args ...string) string {
		t.Helper()
		forked = nil
		handleSessionFork(profile, append([]string{"cdx-parent"}, args...))
		if forked == nil || !strings.Contains(forked.ForkStartCommand, " fork "+sid) {
			t.Fatalf("no codex fork was built: %+v", forked)
		}
		return forked.ForkStartCommand
	}

	if cmd := fork("-t", "local-child"); strings.Contains(cmd, "ROLE-MARKER-91c2") || !strings.Contains(cmd, "developer_instructions=") {
		t.Errorf("a local fork must point at the identity file: %s", cmd)
	}
	cmd := fork("-t", "sandbox-child", "--sandbox")
	_, override, ok := strings.Cut(cmd, "developer_instructions=")
	if !ok || !strings.Contains(override, session.IdentityFileEnv) || strings.Contains(cmd, "ROLE-MARKER-91c2") {
		t.Error("sandbox fork must refer to the private file without inlining its contents")
	}
	if len(forked.InstructionsFiles) != 1 || forked.InstructionsFiles[0] != role || !forked.IsSandboxed() {
		t.Error("sandbox fork lost the instruction file or the sandbox")
	}
	hostFile, err := forked.IdentityFilePath()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(cmd, hostFile) {
		t.Errorf("the sandboxed fork names a file of this host: %s", cmd)
	}
}
