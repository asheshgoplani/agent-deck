package core

import (
	"context"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3781: the bridge matches a heartbeat's sessions on supervised_by, so
// every row builder must fill it from the full profile, also when only some
// rows are listed or the parent is left out as superseded.
func TestSessionRows_SupervisedBy(t *testing.T) {
	old := &session.Instance{ID: "c0", Title: "conductor-ops", IsConductor: true, ConductorName: "ops"}
	conductor := &session.Instance{ID: "c1", Title: "ops (renamed)", IsConductor: true, ConductorName: "ops"}
	old.SupersededBy, old.ArchivedAt = "c1", time.Now() // the pair the listing leaves out
	child := &session.Instance{ID: "w1", Title: "child", GroupPath: "billing", ParentSessionID: "c1"}
	earlier := &session.Instance{ID: "w2", Title: "earlier child", GroupPath: "billing", ParentSessionID: "c0"}
	loose := &session.Instance{ID: "w3", Title: "loose", GroupPath: "billing"}
	all := []*session.Instance{old, conductor, child, earlier, loose}
	want := map[string]string{"c1": "", "w1": "ops", "w2": "ops", "w3": ""}

	rows, _ := profileSessionRows(context.Background(), nil, "_test", all, SessionListIn{}, nil)
	if len(rows) != len(want) {
		t.Fatalf("got %d rows, want %d", len(rows), len(want))
	}
	for _, r := range rows {
		if r.SupervisedBy != want[r.ID] {
			t.Errorf("list: %s supervised by %q, want %q", r.ID, r.SupervisedBy, want[r.ID])
		}
	}

	part := []*session.Instance{loose, earlier}
	cached := map[*session.Instance]bool{loose: true, earlier: true}
	for _, r := range LiveSessionRows(context.Background(), "_test", part, all, cached, nil) {
		if r.SupervisedBy != want[r.ID] {
			t.Errorf("partial listing: %s supervised by %q, want %q", r.ID, r.SupervisedBy, want[r.ID])
		}
	}
}
