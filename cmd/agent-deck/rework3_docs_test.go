package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// N3 (review of 45e071b9): the user docs name AGENTDECK_SEND_UNATTENDED and
// the wake's exit status 3, so someone who runs their own timer with
// --require-input-prompt can keep the socket under send_transport = "auto".
func TestRework3_GuardedSendDocsNameUnattendedEnvAndExitStatus(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		filepath.Join("..", "..", "docs", "comms.md"),
		filepath.Join("..", "..", "docs", "macapp-core.md"),
		filepath.Join("..", "..", "skills", "agent-deck", "references", "cli-reference.md"),
	} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		doc := string(data)
		for _, want := range []string{"AGENTDECK_SEND_UNATTENDED=1", "exit status 3"} {
			if !strings.Contains(doc, want) {
				t.Errorf("%s does not mention %q", path, want)
			}
		}
	}
}
