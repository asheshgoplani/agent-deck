package main

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The v1.16.45 train rewrote the README (#3349) before later PRs in the same
// train changed what it describes. These pin the README, the observability
// guide and the web sign-in dialog to what those PRs shipped.

func readRepoDoc(t *testing.T, rel string) string {
	t.Helper()
	return readAcceptanceFixture(t, "..", "..", filepath.FromSlash(rel))
}

// #3346 made Devin CLI a built-in harness (`-c devin`).
func TestReadmeListsDevinHarness(t *testing.T) {
	t.Parallel()
	readme := readRepoDoc(t, "README.md")
	if !regexp.MustCompile("(?m)^\\| Devin CLI \\| `devin` \\|").MatchString(readme) {
		t.Error("README.md Supported harnesses table has no Devin CLI (`devin`) row")
	}
	if strings.Contains(readme, "Devin CLI support is in an open pull request") {
		t.Error("README.md still says Devin CLI support is in an open pull request; #3346 merged")
	}
}

// #3493: `agent-deck feedback` opens its own discussion in the Feedback
// category and never posts to the shared Feedback Hub (#600).
func TestReadmeFeedbackOpensOwnDiscussion(t *testing.T) {
	t.Parallel()
	readme := readRepoDoc(t, "README.md")
	for _, line := range strings.Split(readme, "\n") {
		if strings.Contains(line, "agent-deck feedback") && strings.Contains(line, "discussions/600") {
			t.Errorf("README.md ties `agent-deck feedback` to the shared Feedback Hub (#600):\n%s", line)
		}
	}
	if !strings.Contains(readme, "discussions/categories/feedback") {
		t.Error("README.md does not point `agent-deck feedback` at the Feedback category")
	}
}

// #3459: a plain `agent-deck web` on loopback requires the generated owner
// token, so the first visit is the printed ?token= link, not the bare address.
func TestReadmeWebQuickStartUsesTokenLink(t *testing.T) {
	t.Parallel()
	readme := readRepoDoc(t, "README.md")
	if strings.Contains(readme, "run `agent-deck web` and open `http://127.0.0.1:8420`") {
		t.Error("README.md tells users to open the bare web address; it needs the printed ?token= link (#3459)")
	}
	if !strings.Contains(readme, "http://127.0.0.1:8420/?token=") {
		t.Error("README.md web quick start does not mention the ?token= link `agent-deck web` prints")
	}
	app := readRepoDoc(t, "internal/web/static/app/App.js")
	if strings.Contains(app, "It was started with --token or --token-file") {
		t.Error("web sign-in dialog still says the server was started with --token or --token-file; a plain `agent-deck web` generates the token (#3459)")
	}
}

// #3509 reads Kimi Code token usage into costs and stats.
func TestObservabilityGuideKimiTokens(t *testing.T) {
	t.Parallel()
	guide := readRepoDoc(t, "docs/guide/observability.md")
	for _, line := range strings.Split(guide, "\n") {
		if strings.HasPrefix(line, "| ") && strings.Contains(line, "Kimi") && strings.Contains(line, "none yet") {
			t.Errorf("observability guide lists Kimi tokens as none yet:\n%s", line)
		}
	}
	if !regexp.MustCompile(`(?m)^\| Kimi \| hooks \| transcript usage \|`).MatchString(guide) {
		t.Error("observability guide has no Kimi row with transcript token usage")
	}
}
