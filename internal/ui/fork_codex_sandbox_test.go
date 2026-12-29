package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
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
	if !ok || !strings.Contains(override, session.IdentityFileEnv) || strings.Contains(cmd, "ROLE-MARKER-91c2") {
		t.Fatal("sandboxed fork must point to the private instructions without inlining them")
	}
	hostFile, err := forked.IdentityFilePath()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(cmd, hostFile) {
		t.Errorf("the sandboxed fork names a file of this host: %s", cmd)
	}

	// Simulate an existing running sandbox. Stop at transfer so no pane starts.
	bin := t.TempDir()
	const docker = `#!/bin/sh
case "$1" in
  info|version|image) echo 27.0 ;;
  inspect) echo true ;;
  exec)
    [ "$2" = "-i" ] || exit 0 # sandbox readiness checks
    cat > "$HOME/transfer"
    exit 42 ;;
  *) exit 3 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(docker), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := forked.Start(); err == nil || !strings.Contains(err.Error(), "transfer private Codex identity: exit status 42") {
		t.Fatalf("expected stand-in transfer failure, got %v", err)
	}
	data, err := os.ReadFile(filepath.Join(home, "transfer"))
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.SplitN(string(data), "\x00", 3)
	if len(fields) != 3 || fields[0] != "/tmp/agent-deck-identity-"+forked.ID || fields[1] != strconv.Itoa(len(fields[2])) || !strings.Contains(fields[2], "Role ROLE-MARKER-91c2") {
		t.Error("transfer must contain the fork's private path, byte count and role text")
	}
}
