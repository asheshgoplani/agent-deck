package main

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestDiscordChannelReply(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dm.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE route(profile,mode,worker,epoch,candidate);
 INSERT INTO route VALUES('lab','lab','agy',2,'');
 CREATE TABLE mail(event,state,worker,epoch,ticket,reply);
 INSERT INTO mail VALUES('100','claimed','agy',2,'allowed',NULL)`)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		profile, event, ticket string
		allowed                bool
	}{
		{"other", "100", "allowed", false}, {"lab", "101", "allowed", false}, {"lab", "100", "denied", false},
		{"lab", "100", "allowed", true}, {"lab", "100", "allowed", false},
	} {
		if err := queueChannelReply(path, c.profile, c.event, c.ticket, "pong"); (err == nil) != c.allowed {
			t.Fatalf("%+v: %v", c, err)
		}
	}
	var reply string
	if err = db.QueryRow("SELECT reply FROM mail WHERE state='outbox' AND ticket IS NULL").Scan(&reply); err != nil || reply != "pong" {
		t.Fatal(err, reply)
	}
}

func TestDiscordChannelReplyExclusiveOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "owner.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE route(profile,mode,worker,epoch,candidate);
 INSERT INTO route VALUES('test','owner','second',3,'');
 CREATE TABLE mail(event,state,worker,epoch,ticket,reply);
 INSERT INTO mail VALUES('9','claimed','second',3,'active',NULL);
 INSERT INTO mail VALUES('8','claimed','first',2,'late',NULL)`)
	if err != nil {
		t.Fatal(err)
	}
	if err := queueChannelReply(path, "test", "8", "late", "late reply"); err == nil {
		t.Fatal("stale worker accepted")
	}
	if err := queueChannelReply(path, "test", "9", "active", "reply"); err != nil {
		t.Fatal(err)
	}
}
