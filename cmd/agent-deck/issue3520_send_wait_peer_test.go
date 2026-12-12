package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3520, sibling call site: `session send --wait` reads the reply through
// waitForFreshOutput. In the window where the child has its session id but
// Claude has not written the child's transcript yet, the disk-scan fallback
// must not return (or adopt) the transcript of another known session, e.g.
// the parent's.
func TestWaitForFreshOutput_Issue3520_NeverReturnsPeerTranscript(t *testing.T) {
	tmpDir := t.TempDir()
	projectPath := "/test/issue3520-send-wait"
	projectsDir := filepath.Join(tmpDir, "projects", session.ConvertToClaudeDirName(projectPath))
	if err := os.MkdirAll(projectsDir, 0o755); err != nil {
		t.Fatalf("mkdir projects dir: %v", err)
	}
	origConfigDir, had := os.LookupEnv("CLAUDE_CONFIG_DIR")
	_ = os.Setenv("CLAUDE_CONFIG_DIR", tmpDir)
	t.Cleanup(func() {
		if had {
			_ = os.Setenv("CLAUDE_CONFIG_DIR", origConfigDir)
		} else {
			_ = os.Unsetenv("CLAUDE_CONFIG_DIR")
		}
		session.ClearUserConfigCache()
	})
	session.ClearUserConfigCache()
	setFastFreshOutputConfig(t, 500*time.Millisecond)

	const parentID = "pppppppp-pppp-pppp-pppp-pppppppppppp"
	const childID = "5b77ccda-6fb2-413f-846d-e8532440b638"
	const marker = "PARENT-REPLY-MARKER: child launched, waiting for it"
	sentAt := time.Now().Add(-30 * time.Second).UTC()
	// The parent's reply is newer than the send, so it would pass the
	// freshness check if the scan returned it.
	writeClaudeJSONL(t, projectsDir, parentID, "launch the child", marker, time.Now().UTC().Format(time.RFC3339))

	parent := session.NewInstance("parent", projectPath)
	parent.Tool = "claude"
	parent.ClaudeSessionID = parentID
	child := session.NewInstance("child", projectPath)
	child.Tool = "claude"
	child.ClaudeSessionID = childID // no transcript on disk yet
	child.LastStartedAt = time.Now().Add(-2 * time.Minute)

	resp, err := waitForFreshOutput(child, sentAt, []*session.Instance{parent, child})
	if err == nil && resp != nil && strings.Contains(resp.Content, "PARENT-REPLY-MARKER") {
		t.Fatalf("send --wait returned the parent's reply as the child's: %q", resp.Content)
	}
	if child.ClaudeSessionID != childID {
		t.Fatalf("child's id was rebound to %q, want its own %q", child.ClaudeSessionID, childID)
	}
}
