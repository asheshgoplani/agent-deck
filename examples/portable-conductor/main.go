// Command portable-conductor demonstrates a durable single-session channel
// relay. Only a trusted local supervisor may operate it. The supervisor owns
// authentication, worker readiness, delivery and provider acknowledgements.
package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

type request struct {
	Op     string
	Worker string
	Epoch  int64
	Seq    int64
	Thread string
	Event  string
	Text   string
}

type result struct {
	Worker    string
	Candidate string
	Epoch     int64
	Seq       int64
	Thread    string
	Event     string
	Text      string
}

const schema = `
CREATE TABLE IF NOT EXISTS route (
 id INTEGER PRIMARY KEY CHECK(id=1), profile TEXT NOT NULL, owner TEXT NOT NULL,
 worker TEXT NOT NULL, candidate TEXT NOT NULL DEFAULT '', epoch INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE IF NOT EXISTS mail (
 seq INTEGER PRIMARY KEY, thread TEXT NOT NULL, event TEXT NOT NULL,
 body TEXT NOT NULL, state TEXT NOT NULL DEFAULT 'queued', reply TEXT,
 UNIQUE(thread,event)
);
`

func main() {
	if len(os.Args) != 4 {
		fmt.Fprintln(os.Stderr, "usage: portable-conductor DB PROFILE SESSION_ID < request.json")
		os.Exit(2)
	}
	var r request
	decoder := json.NewDecoder(os.Stdin)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&r); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	res, err := run(os.Args[1], os.Args[2], os.Args[3], r)
	if err == nil {
		err = json.NewEncoder(os.Stdout).Encode(res)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(path, profile, owner string, r request) (result, error) {
	var res result
	if profile == "" || owner == "" || !filepath.IsAbs(path) {
		return res, errors.New("absolute database path, effective profile and full session ID required")
	}
	// Use a private supervisor-owned directory. A URI prevents filenames
	// containing '?' from being interpreted as driver options.
	if r.Op == "init" {
		if r.Worker == "" {
			return res, errors.New("initial worker required")
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return res, err
		}
		if err = f.Close(); err != nil {
			return res, err
		}
	}
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=rw&_txlock=immediate&_pragma=busy_timeout(5000)"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return res, err
	}
	defer db.Close()
	// BEGIN IMMEDIATE serializes the read of the active generation with
	// claim, cutover and completion. No external I/O occurs inside this lock.
	tx, err := db.Begin()
	if err != nil {
		return res, err
	}
	defer func() { _ = tx.Rollback() }()
	if r.Op == "init" {
		if _, err = tx.Exec(schema); err != nil {
			return res, err
		}
		if _, err = tx.Exec("INSERT INTO route(id,profile,owner,worker) VALUES(1,?,?,?)", profile, owner, r.Worker); err != nil {
			return res, err
		}
	}
	err = tx.QueryRow("SELECT worker,candidate,epoch FROM route WHERE profile=? AND owner=?", profile, owner).Scan(&res.Worker, &res.Candidate, &res.Epoch)
	if err != nil {
		return res, fmt.Errorf("read session route: %w", err)
	}
	err = tx.QueryRow("SELECT seq,thread,event,body FROM mail WHERE state='claimed'").Scan(&res.Seq, &res.Thread, &res.Event, &res.Text)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return res, err
	}
	if err = apply(tx, r, &res); err != nil {
		return result{}, err
	}
	return res, tx.Commit()
}

func apply(tx *sql.Tx, r request, res *result) error {
	switch r.Op {
	case "init", "status":
		return nil
	case "begin":
		if res.Candidate != "" || res.Seq != 0 || r.Epoch != res.Epoch || r.Worker == "" || r.Worker == res.Worker {
			return errors.New("stale, busy or invalid switch")
		}
		res.Candidate = r.Worker
		res.Epoch++
	case "settle", "abort":
		if res.Candidate == "" || res.Candidate != r.Worker || res.Epoch != r.Epoch {
			return errors.New("stale switch")
		}
		if r.Op == "settle" {
			res.Worker = res.Candidate
		}
		res.Candidate = ""
	case "put":
		if r.Thread == "" || r.Event == "" || r.Text == "" {
			return errors.New("thread, event and text required")
		}
		_, err := tx.Exec("INSERT INTO mail(thread,event,body) VALUES(?,?,?) ON CONFLICT(thread,event) DO NOTHING", r.Thread, r.Event, r.Text)
		if err != nil {
			return err
		}
		*res = result{}
		return tx.QueryRow("SELECT seq FROM mail WHERE thread=? AND event=? AND body=?", r.Thread, r.Event, r.Text).Scan(&res.Seq)
	case "claim":
		if res.Candidate != "" || res.Seq != 0 {
			return errors.New("switch or outstanding delivery")
		}
		return tx.QueryRow(`UPDATE mail SET state='claimed' WHERE seq=(SELECT min(seq) FROM mail WHERE state='queued')
   RETURNING seq,thread,event,body`).Scan(&res.Seq, &res.Thread, &res.Event, &res.Text)
	case "reply":
		if res.Seq == 0 || r.Seq != res.Seq || r.Worker != res.Worker || r.Epoch != res.Epoch || r.Text == "" {
			return errors.New("invalid or stale reply")
		}
		_, err := tx.Exec("UPDATE mail SET state='outbox',reply=? WHERE seq=?", r.Text, r.Seq)
		*res = result{Seq: r.Seq}
		return err
	case "outbox":
		*res = result{}
		return tx.QueryRow("SELECT seq,thread,event,reply FROM mail WHERE state='outbox' ORDER BY seq LIMIT 1").Scan(&res.Seq, &res.Thread, &res.Event, &res.Text)
	case "ack":
		*res = result{}
		return tx.QueryRow("UPDATE mail SET state='sent' WHERE state='outbox' AND seq=? RETURNING seq", r.Seq).Scan(&res.Seq)
	default:
		return errors.New("unknown relay operation")
	}
	_, err := tx.Exec("UPDATE route SET worker=?,candidate=?,epoch=? WHERE id=1", res.Worker, res.Candidate, res.Epoch)
	return err
}
