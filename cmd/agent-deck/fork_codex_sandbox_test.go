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
	for _, files := range []string{"append", "instructions", "both", "none"} {
		t.Run(files, func(t *testing.T) {
			checkSandboxFork(t, files == "instructions" || files == "both", files == "append" || files == "both")
		})
	}
}

func checkSandboxFork(t *testing.T, instructions, appendFile bool) {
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
	if instructions {
		source.InstructionsFiles = []string{role}
	}
	if appendFile {
		path, err := session.GetUserConfigPath()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, "extra.md"), []byte("APPEND-MARKER"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("[launch]\nidentity_append_file = '~/extra.md'\n"), 0600); err != nil {
			t.Fatal(err)
		}
		session.ClearUserConfigCache()
	}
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

	if cmd := fork("-t", "local-child"); strings.Contains(cmd, "ROLE-MARKER-91c2") || strings.Contains(cmd, "APPEND-MARKER") || (instructions && !strings.Contains(cmd, "developer_instructions=")) {
		t.Errorf("a local fork must point at the identity file: %s", cmd)
	}
	cmd := fork("-t", "sandbox-child", "--sandbox")
	if instructions || appendFile {
		want := "export " + session.IdentityFileEnv + "=/tmp/agent-deck-identity-" + forked.ID + "/identity.md "
		if !strings.Contains(cmd, want) {
			t.Error("sandbox fork must export the private path for this child")
		}
	}
	_, override, ok := strings.Cut(cmd, "developer_instructions=")
	if !strings.Contains(cmd, "export "+session.IdentityFileEnv+"=") || strings.Contains(cmd, "APPEND-MARKER") || strings.Contains(cmd, "ROLE-MARKER-91c2") || (instructions && (!ok || !strings.Contains(override, session.IdentityFileEnv))) {
		t.Error("sandbox fork must refer to the private file without inlining its contents")
	}
	if (instructions && (len(forked.InstructionsFiles) != 1 || forked.InstructionsFiles[0] != role)) || !forked.IsSandboxed() {
		t.Error("sandbox fork lost the instruction file or the sandbox")
	}
	hostFile, err := forked.IdentityFilePath()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(cmd, hostFile) {
		t.Error("the sandboxed fork names a file of this host")
	}
}
