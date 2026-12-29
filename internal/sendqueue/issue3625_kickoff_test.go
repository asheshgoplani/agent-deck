package sendqueue

import (
	"testing"
	"time"
)

func TestAntigravityKickoffRecord(t *testing.T) {
	t.Setenv("AGENTDECK_EVENTS_BUS", "off")
	dir := t.TempDir()
	rec, err := Enqueue("work", dir, Send{SessionID: "child", Tool: "antigravity", Running: true, Message: "do work", KickoffRun: "pane/1/2", RequireInputPrompt: true}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(dir, rec.SendID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.KickoffRun != "pane/1/2" || !loaded.RequireInputPrompt || loaded.WaitWhileStopped {
		t.Error("kickoff queue guard lost")
	}
}
