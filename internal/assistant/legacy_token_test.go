package assistant

import (
	"encoding/json"
	"os"
	"testing"
)

// stripProvenance rewrites the store file as a release before minted_via
// existed wrote it.
func stripProvenance(t *testing.T, store *Store) {
	t.Helper()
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
}

// A token from a release before provenance was recorded keeps working on an
// owner-token server for this release, with one warning per token per
// process asking for a re-issue. A token known to be minted without owner
// auth (no_owner_auth) stays refused.
func TestService_LegacyTokenAcceptedWithOneTimeWarning(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)
	legacy, _, err := store.Create("old-phone", "mcp", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	stripProvenance(t, store)

	svc := NewService(NewStore(dir), nil, "test")
	svc.RefuseNoOwnerAuth = true
	var warned []string
	svc.OnLegacyToken = func(rec Record) { warned = append(warned, rec.Name) }
	for i := 0; i < 3; i++ {
		rec, err := svc.Authenticate(legacy)
		if err != nil {
			t.Fatalf("legacy token call %d on an owner-token server: %v, want accepted", i, err)
		}
		if !rec.NeedsReissue() {
			t.Fatalf("legacy record not marked for re-issue: %+v", rec)
		}
	}
	if len(warned) != 1 || warned[0] != "old-phone" {
		t.Fatalf("legacy warnings = %v, want exactly one for old-phone", warned)
	}

	cli, _, err := NewStore(dir).Create("new-cli", "mcp", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if rec, err := svc.Authenticate(cli); err != nil || rec.NeedsReissue() {
		t.Fatalf("CLI token: rec=%+v err=%v, want accepted and not marked", rec, err)
	}
	if len(warned) != 1 {
		t.Fatalf("CLI token produced a legacy warning: %v", warned)
	}
}

func TestService_NoOwnerAuthTokenStaysRefused(t *testing.T) {
	dir := t.TempDir()
	conn, err := Issue(NewStore(dir), ConnectOptions{Kind: "any", Name: "planted", Scopes: []Scope{ScopeRead}, Command: "/usr/local/bin/agent-deck", MintedVia: MintedViaWeb, NoOwnerAuth: true})
	if err != nil {
		t.Fatal(err)
	}
	tok := conn.Token
	svc := NewService(NewStore(dir), nil, "test")
	svc.RefuseNoOwnerAuth = true
	if _, err := svc.Authenticate(tok); err != ErrUnknownToken {
		t.Fatalf("no_owner_auth token on an owner-token server: err=%v, want ErrUnknownToken", err)
	}
}
