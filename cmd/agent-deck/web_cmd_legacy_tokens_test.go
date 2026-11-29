package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/assistant"
)

// W-2 (review round 1): an owner-token server names every assistant token
// it refuses, including legacy records without provenance, and says how to
// re-issue or revoke each one. A CLI-minted token is not named.
func TestWarnNoOwnerAuthTokens_NamesLegacyRecords(t *testing.T) {
	dir := t.TempDir()
	store := assistant.NewStore(dir)
	if _, _, err := store.Create("old-bot", "mcp", nil, ""); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(store.Path())
	if err != nil {
		t.Fatal(err)
	}
	var file map[string]any
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	for _, r := range file["tokens"].([]any) {
		delete(r.(map[string]any), "minted_via")
	}
	raw, _ = json.Marshal(file)
	if err := os.WriteFile(store.Path(), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := assistant.NewStore(dir).Create("new-bot", "mcp", nil, ""); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	warnNoOwnerAuthTokens(&out, assistant.NewStore(dir))
	got := out.String()
	if !strings.Contains(got, `"old-bot"`) || !strings.Contains(got, "connect revoke old-bot") || !strings.Contains(got, "connect mcp --name old-bot") {
		t.Fatalf("legacy token not named with re-issue and revoke commands:\n%s", got)
	}
	if strings.Contains(got, "new-bot") {
		t.Fatalf("CLI-minted token named as refused:\n%s", got)
	}
}
