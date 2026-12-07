package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/assistant"
)

// An owner-token server names every legacy token without provenance: it is
// still accepted in this release, and the warning asks for a re-issue (or a
// revoke) before a later release refuses it. A CLI-minted token is not named.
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
	if !strings.Contains(got, "still accepted") || strings.Contains(got, "refused here") {
		t.Fatalf("legacy token warning does not say it is still accepted:\n%s", got)
	}
	if strings.Contains(got, "new-bot") {
		t.Fatalf("CLI-minted token named as refused:\n%s", got)
	}
}

// The TUI footer notice names one legacy token, or counts several, and
// points at `agent-deck connect list`; no notice without legacy tokens.
func TestLegacyTokenNotice(t *testing.T) {
	if got := legacyTokenNotice(nil); got != "" {
		t.Fatalf("notice without legacy tokens = %q, want none", got)
	}
	one := legacyTokenNotice([]string{"old-phone"})
	if !strings.Contains(one, "Re-issue this token") || !strings.Contains(one, `"old-phone"`) || !strings.Contains(one, "agent-deck connect list") {
		t.Fatalf("one legacy token: %q", one)
	}
	if two := legacyTokenNotice([]string{"a", "b"}); !strings.Contains(two, "2 assistant tokens") {
		t.Fatalf("two legacy tokens: %q", two)
	}
}

// The TUI footer names refused (no_owner_auth) tokens too: the startup
// warning about them goes to stderr, which the TUI hides.
func TestRefusedTokenNotice(t *testing.T) {
	if got := refusedTokenNotice(nil); got != "" {
		t.Fatalf("notice without refused tokens = %q, want none", got)
	}
	one := refusedTokenNotice([]string{"planted"})
	if !strings.Contains(one, "Refused") || !strings.Contains(one, `"planted"`) || !strings.Contains(one, "agent-deck connect list") {
		t.Fatalf("one refused token: %q", one)
	}
	if two := refusedTokenNotice([]string{"a", "b"}); !strings.Contains(two, "2 assistant tokens") {
		t.Fatalf("two refused tokens: %q", two)
	}
}

// `connect list` says which tokens an owner-token server refuses now and
// which are legacy (accepted for now), each with the command to fix it; a
// CLI token gets no line.
func TestConnectListNotes(t *testing.T) {
	recs := []assistant.Record{
		{Name: "planted", Assistant: "any", Scopes: []assistant.Scope{assistant.ScopeRead}, MintedVia: assistant.MintedViaWeb, NoOwnerAuth: true},
		{Name: "old-phone", Assistant: "mcp", Scopes: []assistant.Scope{assistant.ScopeRead}},
		{Name: "cli", Assistant: "mcp", Scopes: []assistant.Scope{assistant.ScopeRead}, MintedVia: assistant.MintedViaCLI},
	}
	lines := connectListNotes(recs)
	if len(lines) != 2 {
		t.Fatalf("notes = %q, want one for planted and one for old-phone", lines)
	}
	if !strings.HasPrefix(lines[0], "Refused:") || !strings.Contains(lines[0], `"planted"`) || !strings.Contains(lines[0], "connect revoke planted") {
		t.Fatalf("refused note: %q", lines[0])
	}
	if !strings.HasPrefix(lines[1], "Re-issue this token:") || !strings.Contains(lines[1], `"old-phone"`) {
		t.Fatalf("legacy note: %q", lines[1])
	}
}
