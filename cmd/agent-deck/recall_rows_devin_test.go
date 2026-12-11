package main

import (
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/recall/query"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// `recall timeline <devin-session-id>` resolves to the deck session that
// recorded that Devin conversation, and reads it from Devin's store, without
// the recall index.
func TestRowsLookupResolvesDevinSessionID(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)

	other := &session.Instance{ID: "deck-other", Tool: "devin", Title: "other", ProjectPath: home, DevinSessionID: "devin-other"}
	inst := &session.Instance{ID: "deck-devin", Tool: "devin", Title: "devin rows", ProjectPath: home, DevinSessionID: "devin-conversation"}
	lk := &rowsLookup{profile: "_test", instances: []*session.Instance{other, inst}, inBatch: true}
	defer lk.close()

	target, err := lk.resolve("devin-conversation")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if target.inst != inst || target.session.ID != inst.ID || !target.direct {
		t.Fatalf("target = %+v, want deck session %s read directly", target.session, inst.ID)
	}
	if target.src.Harness != query.DevinHarness || target.src.NativeID != "devin-conversation" || target.src.Path != session.GetDevinSessionsDBPath() {
		t.Fatalf("source = %+v, want the Devin store for devin-conversation", target.src)
	}
}
