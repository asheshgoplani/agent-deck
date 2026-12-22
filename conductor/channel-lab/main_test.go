package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/testutil"
)

func TestChannelLabChildReceipt(t *testing.T) {
	defer testutil.IsolateHome()()
	defer testutil.IsolateTmuxSocket()()
	home := t.TempDir()
	if err := os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("AGENTDECK_PROFILE", profile)
	t.Setenv("AGENTDECK_INSTANCE_ID", "")
	t.Setenv("AGENTDECK_CHANNEL_LAB", filepath.Join(home, "control"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	store, err := session.NewStorageWithProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	owner := session.NewInstanceWithTool(session.ConductorSessionTitle("demo"), home, "claude")
	owner.IsConductor = true
	owner.ConductorName = "demo"
	owner.Status = session.StatusStopped
	if err := store.InsertSessionAndVerify(owner, nil); err != nil {
		t.Fatal(err)
	}
	call := func(req request) any {
		t.Helper()
		req.Owner = owner.ID
		result, err := handle(req)
		if err != nil {
			t.Fatal(req.Action, err)
		}
		return result
	}
	id := call(request{Action: "child"}).(string)
	report := request{Action: "report", Child: id, Native: "34995c9d-1802-449b-b50c-b59cec85a634", Text: "Finished"}
	fp := call(report).(string)
	if call(report) != fp {
		t.Fatal("different receipt on replay")
	}
	pending := func(ack string) int {
		return len(call(request{Action: "inbox", Ack: ack}).([]session.TransitionNotificationEvent))
	}
	if pending("") != 1 || pending("unrelated") != 1 || pending(fp) != 0 || call(report) != fp || pending("") != 0 {
		t.Fatal("selective delivery or replay failed")
	}
	report.Owner = owner.ID
	report.Native = "abd77c38-3c11-4e16-a4cf-a910c9d60642"
	if _, err := handle(report); err == nil {
		t.Fatal("accepted different conversation on bound child")
	}
	t.Setenv("AGENTDECK_INSTANCE_ID", id)
	if _, err := handle(request{Action: "verify", Owner: owner.ID}); err == nil {
		t.Fatal("worker authorized")
	}
}
