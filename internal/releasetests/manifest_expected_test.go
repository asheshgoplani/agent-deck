package releasetests

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestManifestRunHasExpected asserts that every manifest entry with a
// run.command also states run.expected. Several PRs append entries at
// the end of .claude/release-tests.yaml, so their merge conflicts share
// the last line of the entry above, "expected: pass". Resolving such a
// conflict by keeping both hunks moved that line onto the wrong entry
// and left the one above without it. This test catches that.
func TestManifestRunHasExpected(t *testing.T) {
	root := repoRoot(t)
	raw, err := os.ReadFile(filepath.Join(root, ".claude", "release-tests.yaml"))
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var doc struct {
		Tests []struct {
			ID  string `yaml:"id"`
			Run *struct {
				Command  string `yaml:"command"`
				Expected string `yaml:"expected"`
			} `yaml:"run"`
		} `yaml:"tests"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse manifest: %v", err)
	}
	var missing []string
	for _, e := range doc.Tests {
		if e.Run == nil || strings.TrimSpace(e.Run.Command) == "" {
			continue
		}
		if strings.TrimSpace(e.Run.Expected) == "" {
			missing = append(missing, e.ID)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("%d manifest entries have run.command but no run.expected:\n  %s",
			len(missing), strings.Join(missing, "\n  "))
	}
}
