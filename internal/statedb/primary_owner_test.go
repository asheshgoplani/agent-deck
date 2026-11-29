package statedb

import (
	"os"
	"testing"
	"time"
)

// #3253: the "already running" exit must name the running dashboard so the
// user can take it over (or kill it) without hunting for a pid.

func insertHeartbeat(t *testing.T, db *StateDB, pid int, started, beat int64, primary int) {
	t.Helper()
	if _, err := db.DB().Exec(
		"INSERT OR REPLACE INTO instance_heartbeats (pid, started, heartbeat, is_primary) VALUES (?, ?, ?, ?)",
		pid, started, beat, primary,
	); err != nil {
		t.Fatalf("insert heartbeat: %v", err)
	}
}

func TestPrimaryOwner_ReturnsLiveOtherPrimary(t *testing.T) {
	db := newTestDB(t)
	owner := os.Getpid() // a genuinely live process
	db.pid = pickDeadPID(owner)
	started := time.Now().Add(-2 * time.Hour).Unix()
	insertHeartbeat(t, db, owner, started, time.Now().Unix(), 1)

	got, ok, err := db.PrimaryOwner(30 * time.Second)
	if err != nil {
		t.Fatalf("PrimaryOwner: %v", err)
	}
	if !ok {
		t.Fatal("PrimaryOwner: want a live primary, got none")
	}
	if got.PID != owner {
		t.Errorf("PID = %d, want %d", got.PID, owner)
	}
	if got.Started.Unix() != started {
		t.Errorf("Started = %v, want unix %d", got.Started, started)
	}
}

func TestPrimaryOwner_IgnoresDeadStaleAndSelf(t *testing.T) {
	cases := map[string]func(t *testing.T, db *StateDB){
		"dead pid with fresh heartbeat": func(t *testing.T, db *StateDB) {
			insertHeartbeat(t, db, pickDeadPID(db.pid), time.Now().Unix(), time.Now().Unix(), 1)
		},
		"live pid with stale heartbeat": func(t *testing.T, db *StateDB) {
			old := time.Now().Add(-time.Hour).Unix()
			insertHeartbeat(t, db, os.Getpid(), old, old, 1)
		},
		"live pid not primary": func(t *testing.T, db *StateDB) {
			insertHeartbeat(t, db, os.Getpid(), time.Now().Unix(), time.Now().Unix(), 0)
		},
		"self is primary": func(t *testing.T, db *StateDB) {
			db.pid = os.Getpid()
			insertHeartbeat(t, db, db.pid, time.Now().Unix(), time.Now().Unix(), 1)
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			db := newTestDB(t)
			db.pid = pickDeadPID(os.Getpid())
			setup(t, db)
			got, ok, err := db.PrimaryOwner(30 * time.Second)
			if err != nil {
				t.Fatalf("PrimaryOwner: %v", err)
			}
			if ok {
				t.Fatalf("PrimaryOwner: want none, got %+v", got)
			}
		})
	}
}
