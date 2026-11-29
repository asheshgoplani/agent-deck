package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// Review claude-r3 F1 (regression test from the reviewer PoC): `agent-deck triggers --host <remote>|all` forwards
// `triggers --json` to the remote and prints its rows (table or --json).
// The rows are decoded and printed without termtext; the table goes through
// agents.SanitizeForDisplay (C0/C1 only), --json through encoding/json.
type remoteTrigTriggersRunner struct{ out string }

func (r remoteTrigTriggersRunner) Run(context.Context, ...string) ([]byte, error) {
	return []byte(r.out), nil
}

const remoteTrigTriggersReply = `{"triggers":[{"id":"t1","host":"x","kind":"cron","source":"a\u001b]52;c;cHduZWQ=\u0007b\u009b2Jc‮evil","config_path":"/p","verb":"send","target":{"as_written":"w","title":"T"},"schedule":"\u001b[2Jhourly","origin":"o","last_line":"","last_outcome":"","fires_24h":0,"noop_share_24h":null,"health":"ok","muted":false,"paused":false,"runnable":true}]}`

func remoteTrigRows(t *testing.T) triggersListJSON {
	rows, state := fetchRemoteTriggers(context.Background(), remoteTrigTriggersRunner{remoteTrigTriggersReply}, "dev", nil)
	if state != "ok" || len(rows) != 1 {
		t.Fatalf("state=%q rows=%d", state, len(rows))
	}
	return triggersListJSON{Triggers: rows, Hosts: map[string]string{"dev": "ok"}, Count: 1}
}

func TestRemoteTriggers_TriggersTableFromRemote(t *testing.T) {
	table := renderTriggersTable(remoteTrigRows(t), "", time.Now())
	t.Logf("table=%q", table)
	if strings.ContainsAny(table, "\x1b\a\u009b") {
		t.Fatalf("remote trigger row put a control into the table: %q", table)
	}
	if strings.ContainsRune(table, '‮') {
		t.Errorf("remote trigger row put a bidi override into the table: %q", table)
	}
	if strings.Contains(table, "[2J") || strings.Contains(table, "]52;") {
		t.Errorf("remote trigger row left escape-sequence junk in the table: %q", table)
	}
}

func TestRemoteTriggers_TriggersJSONFromRemote(t *testing.T) {
	out, err := json.MarshalIndent(remoteTrigRows(t), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	t.Logf("json=%q", s)
	if strings.ContainsRune(s, '\u009b') {
		t.Errorf("--json output carries a raw UTF-8 C1 CSI (U+009B) from the remote")
	}
	if strings.ContainsRune(s, '‮') {
		t.Errorf("--json output carries a raw bidi override from the remote")
	}
}
