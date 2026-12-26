package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// As in the CLI: a Codex fork into a sandbox carries its instruction files on
// the first launch, because this host's identity file is not in the container.
func TestCompleteFork_SandboxedCodexForkCarriesInstructions(t *testing.T) {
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

	deps := defaultForkInstanceDeps()
	deps.startInstance = func(*session.Instance) error { return nil } // no tmux
	forked, err := completeFork(source, "child", "cdx-group", forkToggles{Sandbox: true}, nil, "", "", false, deps)
	if err != nil {
		t.Fatal(err)
	}
	cmd := forked.ForkStartCommand
	_, override, ok := strings.Cut(cmd, "developer_instructions=")
	if !ok || !strings.Contains(override, "ROLE-MARKER-91c2") {
		t.Errorf("the sandboxed fork's developer_instructions lack the instruction text: %s", cmd)
	}
	hostFile, err := forked.IdentityFilePath()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(cmd, hostFile) {
		t.Errorf("the sandboxed fork names a file of this host: %s", cmd)
	}
}
