package main

import (
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/voicedesk"
)

// A configured [voice] home that names another person's session (by id,
// title or id prefix) is not used: voice never defaults to someone else's
// session. Home falls back to his conductor and says why.
func TestVoiceHomeConfiguredMustBeHis(t *testing.T) {
	cfg := voicedesk.Config{
		OwnerGroups: []string{"team/alex"},
		People:      map[string]voicedesk.Person{"sam": {Groups: []string{"team/sam"}}},
	}
	rows := []voiceHomeRow{
		{ID: "sam00001-1700000001", Title: "sam-notes", Group: "team/sam"},
		{ID: "c0000001-1700000002", Title: "conductor-alex", ConductorName: "alex", Group: "team/alex"},
		{ID: "a0000001-1700000003", Title: "alex-notes", Group: "team/alex"},
	}
	for _, want := range []string{"sam00001-1700000001", "sam-notes", "sam000"} {
		h := resolveVoiceHomeFor(cfg, want, "alex", rows)
		if h.ID == "sam00001-1700000001" {
			t.Errorf("configured home %q: home is Sam's session: %+v", want, h)
		}
		if h.ID != "c0000001-1700000002" || h.Error == "" {
			t.Errorf("configured home %q: want his conductor with an error, got %+v", want, h)
		}
	}
	if h := resolveVoiceHomeFor(cfg, "alex-notes", "alex", rows); h.ID != "a0000001-1700000003" || h.Source != "config" {
		t.Errorf("his own configured home: %+v", h)
	}
}
