package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemoteCodexPrivateAppendDisappears(t *testing.T) {
	remoteTestEnv(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "fixture.md")
	writeIdentityAppendConfig(t, "[launch]\nidentity_append_file = \"~/fixture.md\"\n")
	i := sshIdentityInstance("codex", "worker")
	if err := os.WriteFile(path, []byte("EARLIER-FIXTURE\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, _, err = i.prepareCommand(i.buildCodexCommand("codex"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("NEWER-FIXTURE\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := i.buildCodexCommand("codex")
	if err := os.Rename(path, path+".moved"); err != nil {
		t.Fatal(err)
	}
	launch, _, err := i.prepareCommand(cmd)
	if err == nil || !strings.Contains(err.Error(), "operator files changed") || launch != "" {
		t.Fatal("expected a refusal before the launch could use the previous operator file")
	}
}
