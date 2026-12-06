package agentdeck

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestEmbeddedChangelogHasRunningVersion: the binary carries CHANGELOG.md,
// including the heading for the Version in cmd/agent-deck/main.go, so the
// web /api/whats-new and the TUI can show release notes without a network.
func TestEmbeddedChangelogHasRunningVersion(t *testing.T) {
	if !strings.HasPrefix(Changelog, "# Changelog") {
		t.Fatalf("embedded changelog does not look like CHANGELOG.md: %.40q", Changelog)
	}
	src, err := os.ReadFile("cmd/agent-deck/main.go")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`var Version = "([^"]+)"`).FindSubmatch(src)
	if m == nil {
		t.Fatal("no Version in cmd/agent-deck/main.go")
	}
	if !strings.Contains(Changelog, "## ["+string(m[1])+"]") {
		t.Fatalf("embedded changelog has no heading for %s", m[1])
	}
}
