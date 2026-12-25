package statedb

import (
	"testing"
	"time"
)

// #3472: a web visit acks as of the time the status was read.
func TestSetAcknowledgedAt_StampsGivenTimeAndReportsRow(t *testing.T) {
	db := newTestDB(t)
	if err := db.SaveInstances([]*InstanceRow{ackRow("ack-at-given")}); err != nil {
		t.Fatalf("SaveInstances: %v", err)
	}
	acker, ok := any(db).(interface {
		SetAcknowledgedAt(string, time.Time) (bool, error)
	})
	if !ok {
		t.Fatal("StateDB has no SetAcknowledgedAt: a visit cannot be stamped with the time it was seen")
	}
	before := baselineLastModified(t, db)
	at := time.Now().Add(-3 * time.Second).Truncate(time.Millisecond)

	found, err := acker.SetAcknowledgedAt("ack-at-given", at)
	if err != nil || !found {
		t.Fatalf("SetAcknowledgedAt = %v, %v; want true, nil", found, err)
	}
	statuses, err := db.ReadAllStatuses()
	if err != nil {
		t.Fatalf("ReadAllStatuses: %v", err)
	}
	got := statuses["ack-at-given"]
	if !got.Acknowledged || !got.AcknowledgedAt.Equal(at) {
		t.Fatalf("row = ack %v at %v, want ack true at %v", got.Acknowledged, got.AcknowledgedAt, at)
	}
	// Other processes notice the write the way they notice SetAcknowledged.
	after, err := db.LastModified()
	if err != nil {
		t.Fatalf("LastModified: %v", err)
	}
	if after <= before {
		t.Fatalf("last_modified %d did not move past %d", after, before)
	}

	found, err = acker.SetAcknowledgedAt("no-such-row", at)
	if err != nil || found {
		t.Fatalf("unknown id: SetAcknowledgedAt = %v, %v; want false, nil", found, err)
	}
	// A row a writer has put back to work is not marked.
	for _, st := range []string{"running", "starting"} {
		row := ackRow("ack-at-" + st)
		row.Status = st
		if err := db.SaveInstances([]*InstanceRow{row}); err != nil {
			t.Fatalf("SaveInstances: %v", err)
		}
		found, err = acker.SetAcknowledgedAt(row.ID, at)
		if err != nil || found {
			t.Fatalf("%s row: SetAcknowledgedAt = %v, %v; want false, nil", st, found, err)
		}
		if statuses, _ := db.ReadAllStatuses(); statuses[row.ID].Acknowledged {
			t.Fatalf("%s row was marked seen", st)
		}
	}
	if _, err := acker.SetAcknowledgedAt("ack-at-given", time.Time{}); err == nil {
		t.Fatal("a zero visit time was accepted")
	}
}

// A visit write that arrives late, after a newer visit was stored, keeps the
// newer visit time: moving it back would make a turn the newer visit saw
// show as unseen again (#3754).
func TestSetAcknowledgedAt_KeepsNewerVisitTime(t *testing.T) {
	db := newTestDB(t)
	if err := db.SaveInstances([]*InstanceRow{ackRow("ack-newer")}); err != nil {
		t.Fatalf("SaveInstances: %v", err)
	}
	newer := time.Now().Truncate(time.Millisecond)
	older := newer.Add(-5 * time.Second)
	if found, err := db.SetAcknowledgedAt("ack-newer", newer); err != nil || !found {
		t.Fatalf("newer visit: SetAcknowledgedAt = %v, %v; want true, nil", found, err)
	}
	if found, err := db.SetAcknowledgedAt("ack-newer", older); err != nil || !found {
		t.Fatalf("delayed older visit: SetAcknowledgedAt = %v, %v; want true, nil", found, err)
	}
	statuses, err := db.ReadAllStatuses()
	if err != nil {
		t.Fatalf("ReadAllStatuses: %v", err)
	}
	if got := statuses["ack-newer"]; !got.Acknowledged || !got.AcknowledgedAt.Equal(newer) {
		t.Fatalf("row = ack %v at %v, want ack true at %v: a delayed visit moved the visit time back", got.Acknowledged, got.AcknowledgedAt, newer)
	}
}
