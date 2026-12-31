package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/triggers"
)

// triggersDoc is `triggers --json` as a client reads it.
type triggersDoc struct {
	Triggers []struct {
		ID         string `json:"id"`
		Host       string `json:"host"`
		Kind       string `json:"kind"`
		Source     string `json:"source"`
		ConfigPath string `json:"config_path"`
		Verb       string `json:"verb"`
		Target     struct {
			AsWritten string `json:"as_written"`
			By        string `json:"by"`
			SessionID string `json:"session_id"`
			Title     string `json:"title"`
			Resolved  bool   `json:"resolved"`
		} `json:"target"`
		Origin       string   `json:"origin"`
		Inferred     bool     `json:"inferred"`
		LastFire     *string  `json:"last_fire"`
		LastLine     string   `json:"last_line"`
		LastOutcome  string   `json:"last_outcome"`
		Fires24h     int      `json:"fires_24h"`
		NoopShare24h *float64 `json:"noop_share_24h"`
		Health       string   `json:"health"`
		Muted        bool     `json:"muted"`
		MutedUntil   *string  `json:"muted_until"`
		Paused       *bool    `json:"paused"`
		Runnable     bool     `json:"runnable"`
	} `json:"triggers"`
	Hosts       map[string]string `json:"hosts"`
	Count       int               `json:"count"`
	GeneratedAt string            `json:"generated_at"`
}

func listTriggers(t *testing.T, home string, args ...string) triggersDoc {
	t.Helper()
	stdout, stderr, code := runAgentDeck(t, home, append([]string{"triggers", "--json"}, args...)...)
	if code != 0 {
		t.Fatalf("triggers --json %v: exit %d\n%s\n%s", args, code, stdout, stderr)
	}
	var doc triggersDoc
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("triggers JSON: %v\n%s", err, stdout)
	}
	if doc.Hosts == nil || doc.GeneratedAt == "" || doc.Count != len(doc.Triggers) {
		t.Fatalf("envelope: %+v", doc)
	}
	return doc
}

type firesDoc struct {
	TriggerID string `json:"trigger_id"`
	Count     int    `json:"count"`
	Fires     []struct {
		TS        string `json:"ts"`
		Target    string `json:"target"`
		SessionID string `json:"session_id"`
		Outcome   string `json:"outcome"`
		Line      string `json:"line"`
		Noop      bool   `json:"noop"`
	} `json:"fires"`
}

func listFires(t *testing.T, home, id string) firesDoc {
	t.Helper()
	stdout, stderr, code := runAgentDeck(t, home, "triggers", "fires", id, "--json")
	if code != 0 {
		t.Fatalf("triggers fires %s: exit %d\n%s\n%s", id, code, stdout, stderr)
	}
	var doc firesDoc
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("fires JSON: %v\n%s", err, stdout)
	}
	if doc.TriggerID != id || doc.Count != len(doc.Fires) {
		t.Fatalf("fires envelope: %+v", doc)
	}
	return doc
}

// A send tagged with --source records a fire under that source: the row,
// its target resolved to the session, and a fire with the first line.
// A stopped target makes the send fail (exit 1, unchanged): outcome failed.
func TestTriggersSendSourceRecordsFire(t *testing.T) {
	home := t.TempDir()
	id := addSessionJSON(t, home, "trig-target", "claude")
	_, _, code := runAgentDeck(t, home, "session", "send", id, "[agent-deck from:x] tick: 3 new mails\nbody", "--source", "channel:telegram")
	if code != 1 {
		t.Fatalf("send to a stopped session: exit %d, want 1 (unchanged)", code)
	}
	doc := listTriggers(t, home)
	if len(doc.Triggers) != 1 {
		t.Fatalf("rows = %+v", doc.Triggers)
	}
	row := doc.Triggers[0]
	if row.ID != "channel:telegram" || row.Kind != "channel" || row.Source != "telegram" || row.Inferred || row.Origin != "push" || row.Verb != "send" {
		t.Fatalf("row identity: %+v", row)
	}
	if row.Target.AsWritten != id || row.Target.By != "title" && row.Target.By != "id" || !row.Target.Resolved || row.Target.SessionID != id || row.Target.Title != "trig-target" {
		t.Fatalf("row target: %+v", row.Target)
	}
	if row.LastOutcome != "failed" || row.Health != "failing" || row.LastLine != "tick: 3 new mails" || row.Fires24h != 1 || row.LastFire == nil || row.Paused == nil || *row.Paused {
		t.Fatalf("row state: %+v", row)
	}
	if row.NoopShare24h == nil || *row.NoopShare24h != 0 {
		t.Fatalf("noop share: %v", row.NoopShare24h)
	}
	for _, v := range doc.Hosts {
		if v != "ok" {
			t.Fatalf("local host state: %v", doc.Hosts)
		}
	}
	fires := listFires(t, home, "channel:telegram")
	if len(fires.Fires) != 1 || fires.Fires[0].Outcome != "failed" || fires.Fires[0].SessionID != id || fires.Fires[0].Target != id || fires.Fires[0].Line != "tick: 3 new mails" || fires.Fires[0].Noop {
		t.Fatalf("fires: %+v", fires)
	}

	// AGENTDECK_SOURCE tags a send the same way; the same text again is a no-op.
	for i := 0; i < 2; i++ {
		if _, _, code := runAgentDeckEnv(t, home, "", []string{"AGENTDECK_SOURCE=watcher:gh"}, "session", "send", "trig-target", "same text"); code != 1 {
			t.Fatalf("send %d: exit %d", i, code)
		}
	}
	gh := listFires(t, home, "watcher:gh")
	if len(gh.Fires) != 2 || !gh.Fires[0].Noop || gh.Fires[1].Noop {
		t.Fatalf("AGENTDECK_SOURCE fires / no-op: %+v", gh)
	}
	// A plain shell send is a cli sender: kept, shown only with --all.
	if _, _, code := runAgentDeck(t, home, "session", "send", "trig-target", "hello"); code != 1 {
		t.Fatalf("plain send: exit %d", code)
	}
	if doc := listTriggers(t, home); len(doc.Triggers) != 2 {
		t.Fatalf("default list must hide the cli sender: %+v", doc.Triggers)
	}
	all := listTriggers(t, home, "--all")
	found := false
	for _, r := range all.Triggers {
		found = found || (r.Kind == "cli" && r.Inferred)
	}
	if len(all.Triggers) != 3 || !found {
		t.Fatalf("--all: %+v", all.Triggers)
	}
	// --session answers "what wakes" this session, by title.
	if doc := listTriggers(t, home, "--session", "trig-target"); len(doc.Triggers) != 2 {
		t.Fatalf("--session: %+v", doc.Triggers)
	}
	stdout, _, code := runAgentDeck(t, home, "triggers", "--session", "trig-target")
	if code != 0 || !strings.HasPrefix(stdout, "What wakes trig-target (") || !strings.Contains(stdout, "2 triggers · 0 dead targets · 2 failing") {
		t.Fatalf("--session table: exit %d\n%s", code, stdout)
	}
	if _, _, code := runAgentDeck(t, home, "triggers", "--session", "no-such-session"); code != 2 {
		t.Fatalf("--session of an unknown session: exit %d, want 2", code)
	}
}

// A send to a title no session has records a dead-target fire before it
// exits with its unchanged code.
func TestTriggersSendDeadTarget(t *testing.T) {
	home := t.TempDir()
	addSessionJSON(t, home, "alive", "claude")
	stdout, stderr, code := runAgentDeck(t, home, "session", "send", "overnight-orchestrator", "tick", "--source", "heartbeat:ops", "--json")
	if code != 2 {
		t.Fatalf("send to a dead title: exit %d, want 2 (unchanged)\n%s\n%s", code, stdout, stderr)
	}
	var res map[string]any
	if err := json.Unmarshal([]byte(stdout), &res); err != nil || res["code"] != ErrCodeNotFound {
		t.Fatalf("dead-target JSON changed: %v %s", err, stdout)
	}
	doc := listTriggers(t, home)
	if len(doc.Triggers) != 1 {
		t.Fatalf("rows: %+v", doc.Triggers)
	}
	row := doc.Triggers[0]
	if row.ID != "heartbeat:ops" || row.Health != "dead-target" || row.LastOutcome != "dead-target" || row.Target.AsWritten != "overnight-orchestrator" || row.Target.Resolved {
		t.Fatalf("dead row: %+v", row)
	}
	fires := listFires(t, home, "heartbeat:ops")
	if len(fires.Fires) != 1 || fires.Fires[0].Outcome != "dead-target" || fires.Fires[0].SessionID != "" {
		t.Fatalf("dead fires: %+v", fires)
	}
	table, _, code := runAgentDeck(t, home, "triggers")
	if code != 0 || !strings.Contains(table, "overnight-orchestrator ✗") || !strings.Contains(table, "dead target") ||
		!strings.Contains(table, "1 triggers · 1 dead targets · 0 failing") || !strings.Contains(table, "HOST     KIND      NAME") {
		t.Fatalf("table:\n%s", table)
	}
	if _, _, code := runAgentDeck(t, home, "triggers", "--health", "problems", "--json"); code != 0 {
		t.Fatalf("--health problems: exit %d", code)
	}
	if doc := listTriggers(t, home, "--health", "ok"); len(doc.Triggers) != 0 {
		t.Fatalf("--health ok kept a dead trigger: %+v", doc.Triggers)
	}
	if _, _, code := runAgentDeck(t, home, "triggers", "--health", "bogus"); code != 2 {
		t.Fatalf("--health bogus: exit %d", code)
	}
}

// A muted trigger's send is accepted (exit 0, success JSON with muted), logged
// with outcome muted, and not delivered: the stopped target is never even
// asked. Unmute restores the normal send.
func TestTriggersMutedSendNotDelivered(t *testing.T) {
	home := t.TempDir()
	id := addSessionJSON(t, home, "mute-target", "claude")
	if _, _, code := runAgentDeck(t, home, "session", "send", id, "first", "--source", "poller"); code != 1 {
		t.Fatalf("first send: exit %d", code)
	}
	if _, _, code := runAgentDeck(t, home, "triggers", "mute", "job:missing", "--json"); code != 2 {
		t.Fatalf("mute of an unknown trigger: exit %d, want 2", code)
	}
	stdout, stderr, code := runAgentDeck(t, home, "triggers", "mute", "job:poller", "--for", "2h", "--json")
	if code != 0 {
		t.Fatalf("mute: exit %d %s %s", code, stdout, stderr)
	}
	var muted struct {
		Success    bool   `json:"success"`
		TriggerID  string `json:"trigger_id"`
		Muted      bool   `json:"muted"`
		MutedUntil string `json:"muted_until"`
	}
	if err := json.Unmarshal([]byte(stdout), &muted); err != nil || !muted.Success || !muted.Muted || muted.TriggerID != "job:poller" {
		t.Fatalf("mute JSON: %v %s", err, stdout)
	}
	until, err := time.Parse(time.RFC3339, muted.MutedUntil)
	if err != nil || until.Sub(time.Now()) < 110*time.Minute || until.Sub(time.Now()) > 121*time.Minute {
		t.Fatalf("muted_until = %q", muted.MutedUntil)
	}

	stdout, stderr, code = runAgentDeck(t, home, "session", "send", id, "second", "--source", "poller", "--json")
	if code != 0 {
		t.Fatalf("muted send: exit %d, want 0\n%s\n%s", code, stdout, stderr)
	}
	var res struct {
		Success    bool   `json:"success"`
		Muted      bool   `json:"muted"`
		MutedUntil string `json:"muted_until"`
		TriggerID  string `json:"trigger_id"`
		Delivery   string `json:"delivery"`
	}
	if err := json.Unmarshal([]byte(stdout), &res); err != nil || !res.Success || !res.Muted || res.TriggerID != "job:poller" || res.MutedUntil == "" || res.Delivery != "" {
		t.Fatalf("muted send JSON: %v %s", err, stdout)
	}
	// A waiting caller (the chat bridge's --wait --json) gets a complete
	// reply naming the mute, not a failure (review of #2738).
	stdout, stderr, code = runAgentDeck(t, home, "session", "send", id, "second", "--source", "poller", "--wait", "--json")
	if code != 0 {
		t.Fatalf("muted --wait send: exit %d\n%s\n%s", code, stdout, stderr)
	}
	var waited struct {
		Success    bool   `json:"success"`
		Muted      bool   `json:"muted"`
		Completion string `json:"completion"`
		Content    string `json:"content"`
	}
	if err := json.Unmarshal([]byte(stdout), &waited); err != nil || !waited.Success || !waited.Muted || waited.Completion != "complete" || !strings.Contains(waited.Content, "muted") {
		t.Fatalf("muted --wait JSON: %v %s", err, stdout)
	}
	fires := listFires(t, home, "job:poller")
	if len(fires.Fires) != 3 || fires.Fires[0].Outcome != "muted" || fires.Fires[1].Outcome != "muted" || fires.Fires[1].Line != "second" || fires.Fires[2].Outcome != "failed" {
		t.Fatalf("fires after a muted send: %+v", fires)
	}
	doc := listTriggers(t, home)
	if len(doc.Triggers) != 1 || !doc.Triggers[0].Muted || doc.Triggers[0].MutedUntil == nil || doc.Triggers[0].LastOutcome != "muted" {
		t.Fatalf("muted row: %+v", doc.Triggers)
	}

	stdout, _, code = runAgentDeck(t, home, "triggers", "unmute", "job:poller", "--json")
	if code != 0 || !strings.Contains(stdout, `"muted": false`) {
		t.Fatalf("unmute: exit %d %s", code, stdout)
	}
	if _, _, code := runAgentDeck(t, home, "session", "send", id, "third", "--source", "poller"); code != 1 {
		t.Fatalf("send after unmute must try delivery again: exit %d", code)
	}
	if doc := listTriggers(t, home); doc.Triggers[0].Muted || doc.Triggers[0].MutedUntil != nil || doc.Triggers[0].LastOutcome != "failed" {
		t.Fatalf("row after unmute: %+v", doc.Triggers[0])
	}
}

// `triggers scan` finds a systemd user unit under HOME that calls
// agent-deck; `run` refuses a trigger that is not a scanned unit.
func TestTriggersScanAndRunRefusal(t *testing.T) {
	home := t.TempDir()
	unitDir := filepath.Join(home, ".config", "systemd", "user")
	if err := os.MkdirAll(unitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unitDir, "nightly.service"), []byte("[Service]\nExecStart=/usr/bin/agent-deck session send gone-title \"tick\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code := runAgentDeck(t, home, "triggers", "scan", "--json")
	if code != 0 {
		t.Fatalf("scan: exit %d %s %s", code, stdout, stderr)
	}
	var doc triggersDoc
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil || len(doc.Triggers) != 1 {
		t.Fatalf("scan JSON: %v %s", err, stdout)
	}
	row := doc.Triggers[0]
	if row.ID != "systemd:nightly" || row.Origin != "scan" || !row.Runnable || row.Health != "dead-target" || row.ConfigPath != filepath.Join(unitDir, "nightly.service") || row.LastFire != nil {
		t.Fatalf("scanned row: %+v", row)
	}

	if _, _, code := runAgentDeck(t, home, "session", "send", "gone-title", "x", "--source", "cli-job"); code != 2 {
		t.Fatalf("send: exit %d", code)
	}
	stdout, _, code = runAgentDeck(t, home, "triggers", "run", "job:cli-job", "--json")
	if code != 1 || !strings.Contains(stdout, "cannot be run") {
		t.Fatalf("run of a push-only trigger: exit %d %s", code, stdout)
	}
	if _, _, code := runAgentDeck(t, home, "triggers", "run"); code != 2 {
		t.Fatalf("run without an id: exit %d, want 2", code)
	}
	if _, _, code := runAgentDeck(t, home, "triggers", "bogus"); code != 2 {
		t.Fatalf("unknown subcommand: exit %d, want 2", code)
	}
	stdout, _, code = runAgentDeck(t, home, "session", "send", "--help")
	if code != 0 || !strings.Contains(stdout, "-source") {
		t.Fatalf("send --help lacks --source: %s", stdout)
	}
}

func openRunTestDB(t *testing.T) *statedb.StateDB {
	t.Helper()
	db, err := statedb.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// `triggers run` executes only the start argv of a scanned unit through the
// injectable runner, and never anything that pauses or stops it.
func TestTriggersRunUsesRunner(t *testing.T) {
	db := openRunTestDB(t)
	if err := db.ReplaceScannedTriggers([]statedb.TriggerRow{
		{ID: "systemd:nightly", Kind: "systemd", Source: "nightly", Unit: "nightly"},
		{ID: "launchd:com.x.poll", Kind: "launchd", Source: "com.x.poll", Unit: "com.x.poll"},
	}); err != nil {
		t.Fatal(err)
	}
	var ran [][]string
	fake := func(argv []string) ([]byte, error) {
		ran = append(ran, argv)
		return []byte("started\n"), nil
	}
	resolve := triggers.NewResolver(nil)
	data, err := runTrigger(db, resolve, "systemd:nightly", 1000, fake)
	if err != nil || strings.Join(ran[0], " ") != "systemctl --user start nightly.service" || data["output"] != "started" || data["success"] != true {
		t.Fatalf("systemd run: %v %v %v", ran, data, err)
	}
	if _, err := runTrigger(db, resolve, "launchd:com.x.poll", 501, fake); err != nil || strings.Join(ran[1], " ") != "launchctl kickstart gui/501/com.x.poll" {
		t.Fatalf("launchd run: %v %v", ran, err)
	}
	for _, argv := range ran {
		for _, a := range argv {
			for _, bad := range []string{"stop", "disable", "bootout", "unload", "kill"} {
				if a == bad {
					t.Fatalf("run issued %q: %v", bad, argv)
				}
			}
		}
	}
	failing := func(argv []string) ([]byte, error) { return []byte("unit not found"), errors.New("exit status 5") }
	data, err = runTrigger(db, resolve, "systemd:nightly", 1000, failing)
	if err == nil || data["success"] != false || data["output"] != "unit not found" {
		t.Fatalf("failed run: %v %v", data, err)
	}
	if _, err := runTrigger(db, resolve, "systemd:missing", 1000, fake); err == nil {
		t.Fatal("run of an unknown trigger succeeded")
	}
}

// fakeTriggersRemote answers one forwarded command per remote.
type fakeTriggersRemote struct {
	out  string
	err  error
	args *[]string
}

func (f fakeTriggersRemote) Run(_ context.Context, args ...string) ([]byte, error) {
	if f.args != nil {
		*f.args = args
	}
	return []byte(f.out), f.err
}

// --host all merges every remote; a remote that cannot say (an old binary
// that exits 2 on the unknown command, non-JSON, an unreachable host, a
// JSON error) is "unknown" with no rows, never guessed.
func TestTriggersRemoteMergeAndUnknown(t *testing.T) {
	okJSON := `{"triggers":[{"id":"systemd:agentdeck-overnight","host":"g14-real-hostname","kind":"systemd","source":"agentdeck-overnight",
		"target":{"as_written":"overnight-orchestrator","by":"title","session_id":"","title":"","resolved":false},
		"origin":"push+scan","inferred":false,"fires_24h":288,"noop_share_24h":1,"health":"dead-target","muted":false,"paused":false,"runnable":true,"future_field":1}],
		"hosts":{"g14-real-hostname":"ok"},"count":1,"generated_at":"2026-10-18T09:00:00Z"}`
	var forwarded []string
	remotes := map[string]fakeTriggersRemote{
		"g14":      {out: okJSON, args: &forwarded},
		"old":      {out: "", err: errors.New("exit status 2")},
		"garbled":  {out: "Unknown command: triggers\nUsage: agent-deck ..."},
		"offline":  {err: errors.New("ssh: connect to host: Connection refused")},
		"errjson":  {out: `{"success":false,"error":"boom","code":"INVALID_OPERATION"}`},
		"emptyset": {out: `{"triggers":[],"hosts":{},"count":0,"generated_at":"2026-10-18T09:00:00Z"}`},
	}
	orig := newTriggersRemoteRunner
	t.Cleanup(func() { newTriggersRemoteRunner = orig })
	newTriggersRemoteRunner = func(name string, _ session.RemoteConfig) triggersRemoteRunner { return remotes[name] }

	cfgs := map[string]session.RemoteConfig{}
	for name := range remotes {
		cfgs[name] = session.RemoteConfig{Host: name + "@remote.invalid"}
	}
	opts := triggersListOptions{kind: "systemd", health: "problems", all: true}
	rows, hosts := collectRemoteTriggers(cfgs, opts.filterArgs())
	want := map[string]string{"g14": "ok", "old": "unknown", "garbled": "unknown", "offline": "unknown", "errjson": "unknown", "emptyset": "ok"}
	for name, state := range want {
		if hosts[name] != state {
			t.Errorf("hosts[%s] = %q, want %q", name, hosts[name], state)
		}
	}
	if len(rows) != 1 || rows[0].ID != "systemd:agentdeck-overnight" || rows[0].Host != "g14" || rows[0].Health != "dead-target" || rows[0].Fires24h != 288 {
		t.Fatalf("merged rows: %+v", rows)
	}
	if got := strings.Join(forwarded, " "); got != "triggers --json --kind systemd --health problems --all" {
		t.Fatalf("forwarded args = %q", got)
	}

	// With --session, a remote without that session answers NOT_FOUND
	// (exit 2 with JSON): it is "ok" with no rows, unlike an old remote.
	remotes["nosession"] = fakeTriggersRemote{out: `{"success":false,"error":"session not found","code":"NOT_FOUND"}`, err: errors.New("exit status 2")}
	_, hosts = collectRemoteTriggers(map[string]session.RemoteConfig{"nosession": {}, "old": {}}, []string{"--session", "inbox"})
	if hosts["nosession"] != "ok" || hosts["old"] != "unknown" {
		t.Fatalf("--session hosts = %v", hosts)
	}

	table := renderTriggersTable(triggersListJSON{Triggers: rows, Hosts: hosts}, "", time.Now())
	if !strings.Contains(table, "host old: unknown") || !strings.Contains(table, "overnight-orchestrator ✗") || !strings.Contains(table, "100%") {
		t.Fatalf("table:\n%s", table)
	}
}

func TestRemoteTriggersAllowlist(t *testing.T) {
	ok := [][]string{
		{"triggers", "--json"},
		{"triggers", "list", "--json", "--all"},
		{"triggers", "--kind", "systemd", "--health=problems", "--session", "inbox", "--json"},
		{"triggers", "--help"},
	}
	for _, args := range ok {
		if _, err := remoteCommandArgs(args); err != nil {
			t.Errorf("%v refused: %v", args, err)
		}
	}
	refused := [][]string{
		{"triggers", "mute", "systemd:x"},
		{"triggers", "unmute", "systemd:x"},
		{"triggers", "run", "systemd:x"},
		{"triggers", "scan"},
		{"triggers", "fires", "systemd:x"},
		{"triggers", "--host", "all", "--json"},
		{"triggers", "--json=false"},
		{"triggers", "--kind"},
		{"triggers", "--bogus"},
	}
	for _, args := range refused {
		if _, err := remoteCommandArgs(args); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
}

// Command-level verification of simple source-ID trigger mutes: covers every
// "sent" reproduction from both rechecks (misread profile, variable target,
// second sender with another target, profile change between scans, removed and
// returned unit, default profile changed), shared-source mute messaging,
// unmute really unmuting, and concurrent two-process scan + send.
func TestSimpleTriggerMuteCLI(t *testing.T) {
	runClean := func(t *testing.T, home string, extraEnv []string, args ...string) (string, int) {
		t.Helper()
		base := []string{"AGENTDECK_PROFILE=", "XPC_SERVICE_NAME=", "INVOCATION_ID=", "CLAUDE_CONFIG_DIR="}
		out, stderr, code := runAgentDeckEnv(t, home, "", append(base, extraEnv...), args...)
		return out + stderr, code
	}

	setupHome := func(t *testing.T, profiles ...string) (string, string) {
		t.Helper()
		home := t.TempDir()
		for _, p := range profiles {
			if out, code := runClean(t, home, nil, "-p", p, "add", "-t", "ops", "-c", "claude", "--no-parent", "--json", home); code != 0 {
				t.Fatalf("add %s/ops: %d %s", p, code, out)
			}
		}
		dir := triggers.DefaultScanDirs(home).SystemdUser
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		return home, dir
	}

	assertMuted := func(t *testing.T, home string, env []string, sendArgs ...string) {
		t.Helper()
		out, code := runClean(t, home, env, sendArgs...)
		if code != 0 || !strings.Contains(out, `"muted": true`) {
			t.Fatalf("MUTED JOB SENT: exit %d\n%s", code, out)
		}
	}

	assertDeliveredAttempt := func(t *testing.T, home string, env []string, sendArgs ...string) {
		t.Helper()
		out, code := runClean(t, home, env, sendArgs...)
		if code != 1 || strings.Contains(out, `"muted": true`) {
			t.Fatalf("expected unmuted delivery attempt (exit 1 on stopped session), got exit %d\n%s", code, out)
		}
	}

	t.Run("misread_profile_cases", func(t *testing.T) {
		cases := []struct {
			name, unit, script, dropIn, profile string
			sendEnv                             []string
		}{
			{
				name:    "drop_in_overrides_Environment",
				unit:    "Environment=AGENTDECK_PROFILE=other\nExecStart=/usr/bin/agent-deck session send ops hi --source heartbeat:poll\n",
				dropIn:  "[Service]\nEnvironment=AGENTDECK_PROFILE=work\n",
				profile: "work",
				sendEnv: []string{"AGENTDECK_PROFILE=work"},
			},
			{
				name:    "EnvironmentFile_overrides_Environment",
				unit:    "Environment=AGENTDECK_PROFILE=other\nEnvironmentFile=%h/deck.env\nExecStart=/usr/bin/agent-deck session send ops hi --source heartbeat:poll\n",
				profile: "work",
				sendEnv: []string{"AGENTDECK_PROFILE=work"},
			},
			{
				name:    "script_defaulted_export",
				unit:    "Environment=AGENTDECK_PROFILE=work\nExecStart=/bin/sh %h/wake.sh\n",
				script:  "#!/bin/sh\nexport AGENTDECK_PROFILE=${AGENTDECK_PROFILE:-other}\nagent-deck session send ops hi --source heartbeat:poll\n",
				profile: "work",
				sendEnv: []string{"AGENTDECK_PROFILE=work"},
			},
			{
				name:    "script_conditional_export",
				unit:    "ExecStart=/bin/sh %h/wake.sh\n",
				script:  "#!/bin/sh\nif false; then export AGENTDECK_PROFILE=other; fi\nagent-deck session send ops hi --source heartbeat:poll\n",
				profile: "work",
				sendEnv: []string{"AGENTDECK_PROFILE=work"},
			},
			{
				name:    "sh_c_inner_env_u",
				unit:    "Environment=AGENTDECK_PROFILE=work\nExecStart=/bin/sh -c \"env -u AGENTDECK_PROFILE agent-deck session send ops --source heartbeat:poll hi\"\n",
				profile: "default",
			},
			{
				name:    "env_u_with_Environment",
				unit:    "Environment=AGENTDECK_PROFILE=work\nExecStart=/usr/bin/env -u AGENTDECK_PROFILE agent-deck session send ops hi --source heartbeat:poll\n",
				profile: "default",
			},
			{
				name:    "manager_env_only",
				unit:    "ExecStart=/usr/bin/agent-deck session send ops hi --source heartbeat:poll\n",
				profile: "work",
				sendEnv: []string{"AGENTDECK_PROFILE=work"},
			},
			{
				name:    "dynamic_p_flag",
				unit:    "Environment=P=work\nExecStart=/usr/bin/agent-deck -p ${P} session send ops hi --source heartbeat:poll\n",
				profile: "work",
				sendEnv: []string{"AGENTDECK_PROFILE=work"},
			},
			{
				name:    "CLAUDE_CONFIG_DIR_inferred",
				unit:    "Environment=CLAUDE_CONFIG_DIR=%h/.claude-work\nExecStart=/usr/bin/agent-deck session send ops hi --source heartbeat:poll\n",
				profile: "work",
				sendEnv: []string{"CLAUDE_CONFIG_DIR=/nonexist/.claude-work"},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				home, dir := setupHome(t, "default", "work")
				if tc.script != "" {
					if err := os.WriteFile(filepath.Join(home, "wake.sh"), []byte(tc.script), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(filepath.Join(dir, "poll.service"), []byte("[Service]\n"+tc.unit), 0o600); err != nil {
					t.Fatal(err)
				}
				if tc.dropIn != "" {
					dropDir := filepath.Join(dir, "poll.service.d")
					if err := os.MkdirAll(dropDir, 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(dropDir, "override.conf"), []byte(tc.dropIn), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if out, code := runClean(t, home, nil, "-p", tc.profile, "triggers", "scan"); code != 0 {
					t.Fatalf("scan: %d %s", code, out)
				}
				if out, code := runClean(t, home, nil, "-p", tc.profile, "triggers", "mute", "heartbeat:poll", "--for", "2h"); code != 0 {
					t.Fatalf("mute: %d %s", code, out)
				}
				assertMuted(t, home, tc.sendEnv, "session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json")
				if out, code := runClean(t, home, nil, "-p", tc.profile, "triggers", "unmute", "heartbeat:poll"); code != 0 {
					t.Fatalf("unmute: %d %s", code, out)
				}
				assertDeliveredAttempt(t, home, tc.sendEnv, "session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json")
			})
		}
	})

	t.Run("variable_target_cases", func(t *testing.T) {
		for _, tc := range []struct {
			name, unit, script string
		}{
			{"direct_var", "ExecStart=/usr/bin/agent-deck session send ${T} --source heartbeat:poll hi\n", ""},
			{"script_var", "ExecStart=/bin/sh %h/wake.sh\n", "#!/bin/sh\nagent-deck session send \"$T\" --source heartbeat:poll hi\n"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				home, dir := setupHome(t, "default")
				if tc.script != "" {
					if err := os.WriteFile(filepath.Join(home, "wake.sh"), []byte(tc.script), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(filepath.Join(dir, "poll.service"), []byte("[Service]\n"+tc.unit), 0o600); err != nil {
					t.Fatal(err)
				}
				if out, code := runClean(t, home, nil, "triggers", "scan"); code != 0 {
					t.Fatalf("scan: %d %s", code, out)
				}
				if out, code := runClean(t, home, nil, "triggers", "mute", "heartbeat:poll", "--for", "2h"); code != 0 {
					t.Fatalf("mute: %d %s", code, out)
				}
				assertMuted(t, home, nil, "session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json")
			})
		}
	})

	t.Run("second_sender_with_another_target", func(t *testing.T) {
		home, dir := setupHome(t, "default")
		if out, code := runClean(t, home, nil, "-p", "default", "add", "-t", "other", "-c", "claude", "--no-parent", "--json", home); code != 0 {
			t.Fatalf("add other: %d %s", code, out)
		}
		if err := os.WriteFile(filepath.Join(dir, "poll.service"),
			[]byte("[Service]\nExecStart=/usr/bin/agent-deck session send other hi --source heartbeat:poll\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, code := runClean(t, home, nil, "triggers", "scan"); code != 0 {
			t.Fatalf("scan: %d %s", code, out)
		}
		// Cron-like sender pushes to ops before mute.
		assertDeliveredAttempt(t, home, nil, "session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json")
		if out, code := runClean(t, home, nil, "triggers", "mute", "heartbeat:poll", "--for", "2h"); code != 0 {
			t.Fatalf("mute: %d %s", code, out)
		}
		assertMuted(t, home, nil, "session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json")
		assertMuted(t, home, nil, "session", "send", "other", "hi", "--source", "heartbeat:poll", "--json")
		if out, code := runClean(t, home, nil, "triggers", "unmute", "heartbeat:poll"); code != 0 {
			t.Fatalf("unmute: %d %s", code, out)
		}
		assertDeliveredAttempt(t, home, nil, "session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json")
	})

	t.Run("profile_change_between_scans", func(t *testing.T) {
		home, dir := setupHome(t, "default", "work")
		unitPath := filepath.Join(dir, "poll.service")
		if err := os.WriteFile(unitPath,
			[]byte("[Service]\nExecStart=/usr/bin/agent-deck session send ops hi --source heartbeat:poll\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, code := runClean(t, home, nil, "-p", "work", "triggers", "scan"); code != 0 {
			t.Fatalf("scan 1: %d %s", code, out)
		}
		if out, code := runClean(t, home, nil, "-p", "work", "triggers", "mute", "heartbeat:poll", "--for", "2h"); code != 0 {
			t.Fatalf("mute: %d %s", code, out)
		}
		// Edit unit to explicit -p work and rescan.
		if err := os.WriteFile(unitPath,
			[]byte("[Service]\nExecStart=/usr/bin/agent-deck -p work session send ops hi --source heartbeat:poll\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, code := runClean(t, home, nil, "-p", "work", "triggers", "scan"); code != 0 {
			t.Fatalf("scan 2: %d %s", code, out)
		}
		listOut, code := runClean(t, home, nil, "-p", "work", "triggers", "--json")
		if code != 0 || !strings.Contains(listOut, `"muted": true`) {
			t.Fatalf("list after profile change should show muted: exit %d\n%s", code, listOut)
		}
		assertMuted(t, home, nil, "-p", "work", "session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json")
		if out, code := runClean(t, home, nil, "-p", "work", "triggers", "unmute", "heartbeat:poll"); code != 0 {
			t.Fatalf("unmute after profile change: %d %s", code, out)
		}
		assertDeliveredAttempt(t, home, nil, "-p", "work", "session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json")
	})

	t.Run("removed_and_returned_unit", func(t *testing.T) {
		home, dir := setupHome(t, "default")
		unitPath := filepath.Join(dir, "poll.service")
		body := "[Service]\nExecStart=/usr/bin/agent-deck session send ops hi --source heartbeat:poll\n"
		if err := os.WriteFile(unitPath, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, code := runClean(t, home, nil, "triggers", "scan"); code != 0 {
			t.Fatalf("scan 1: %d %s", code, out)
		}
		if out, code := runClean(t, home, nil, "triggers", "mute", "heartbeat:poll", "--for", "2h"); code != 0 {
			t.Fatalf("mute: %d %s", code, out)
		}
		// Remove unit file (never pushed!) and rescan.
		if err := os.Rename(unitPath, unitPath+".removed"); err != nil {
			t.Fatal(err)
		}
		if out, code := runClean(t, home, nil, "triggers", "scan"); code != 0 {
			t.Fatalf("scan while removed: %d %s", code, out)
		}
		// Default list hides absent muted trigger; --all shows it as muted & not runnable.
		if doc := listTriggers(t, home); len(doc.Triggers) != 0 {
			t.Fatalf("default list should hide absent trigger: %+v", doc.Triggers)
		}
		all := listTriggers(t, home, "--all")
		if len(all.Triggers) != 1 || all.Triggers[0].ID != "heartbeat:poll" || !all.Triggers[0].Muted || all.Triggers[0].Runnable || all.Triggers[0].Origin != "absent" {
			t.Fatalf("--all while removed = %+v", all.Triggers)
		}
		// Re-add unit and rescan: mute must still hold!
		if err := os.Rename(unitPath+".removed", unitPath); err != nil {
			t.Fatal(err)
		}
		if out, code := runClean(t, home, nil, "triggers", "scan"); code != 0 {
			t.Fatalf("scan after return: %d %s", code, out)
		}
		assertMuted(t, home, nil, "session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json")

		// Remove again and unmute by ID while gone.
		if err := os.Rename(unitPath, unitPath+".removed"); err != nil {
			t.Fatal(err)
		}
		if out, code := runClean(t, home, nil, "triggers", "scan"); code != 0 {
			t.Fatalf("scan before unmute: %d %s", code, out)
		}
		if out, code := runClean(t, home, nil, "triggers", "unmute", "heartbeat:poll"); code != 0 {
			t.Fatalf("unmute absent trigger by id: %d %s", code, out)
		}
		if err := os.Rename(unitPath+".removed", unitPath); err != nil {
			t.Fatal(err)
		}
		if out, code := runClean(t, home, nil, "triggers", "scan"); code != 0 {
			t.Fatalf("scan after unmute: %d %s", code, out)
		}
		assertDeliveredAttempt(t, home, nil, "session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json")
	})

	t.Run("default_profile_changed_later", func(t *testing.T) {
		home, dir := setupHome(t, "default", "work")
		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
		t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
		t.Setenv("AGENTDECK_PROFILE", "")

		if err := os.WriteFile(filepath.Join(dir, "poll.service"),
			[]byte("[Service]\nExecStart=/usr/bin/agent-deck session send ops hi --source heartbeat:poll\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, code := runClean(t, home, nil, "-p", "default", "triggers", "scan"); code != 0 {
			t.Fatalf("scan: %d %s", code, out)
		}
		if out, code := runClean(t, home, nil, "-p", "default", "triggers", "mute", "heartbeat:poll", "--for", "2h"); code != 0 {
			t.Fatalf("mute: %d %s", code, out)
		}
		if err := session.SaveConfig(&session.Config{DefaultProfile: "work"}); err != nil {
			t.Fatal(err)
		}
		if out, code := runClean(t, home, nil, "-p", "default", "triggers", "scan"); code != 0 {
			t.Fatalf("rescan after default change: %d %s", code, out)
		}
		assertMuted(t, home, nil, "-p", "default", "session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json")
		// Different profile's DB is isolated and not muted.
		assertDeliveredAttempt(t, home, nil, "-p", "work", "session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json")
	})

	t.Run("shared_source_plain_message_and_one_mute", func(t *testing.T) {
		home, dir := setupHome(t, "default")
		for _, unit := range []string{"a", "b"} {
			if err := os.WriteFile(filepath.Join(dir, unit+".service"),
				[]byte("[Service]\nExecStart=/usr/bin/agent-deck session send ops hi --source heartbeat:poll\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if out, code := runClean(t, home, nil, "triggers", "scan"); code != 0 {
			t.Fatalf("scan: %d %s", code, out)
		}
		muteOut, code := runClean(t, home, nil, "triggers", "mute", "heartbeat:poll", "--for", "2h")
		if code != 0 || !strings.Contains(strings.ToLower(muteOut), "shared") {
			t.Fatalf("shared mute output should plainly mention shared units: exit %d\n%s", code, muteOut)
		}
		assertMuted(t, home, nil, "session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json")
		if out, code := runClean(t, home, nil, "triggers", "unmute", "heartbeat:poll"); code != 0 {
			t.Fatalf("unmute: %d %s", code, out)
		}
		assertDeliveredAttempt(t, home, nil, "session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json")
	})

	t.Run("two_processes_concurrent_rename_mute_and_send", func(t *testing.T) {
		home, dir := setupHome(t, "default")
		unitPath := filepath.Join(dir, "poll.service")
		bodyA := "[Service]\nExecStart=/usr/bin/agent-deck session send ops hi --source heartbeat:poll\n"
		bodyB := "[Service]\nExecStart=/usr/bin/agent-deck session send ops hi --source heartbeat:poll2\n"
		if err := os.WriteFile(unitPath, []byte(bodyA), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, code := runClean(t, home, nil, "triggers", "scan"); code != 0 {
			t.Fatalf("scan: %d %s", code, out)
		}
		if out, code := runClean(t, home, nil, "triggers", "mute", "heartbeat:poll", "--for", "2h"); code != 0 {
			t.Fatalf("mute: %d %s", code, out)
		}
		// Rename source heartbeat:poll -> heartbeat:poll2 and run scan first (copying mute to poll2 while keeping poll).
		if err := os.WriteFile(unitPath, []byte(bodyB), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, code := runClean(t, home, nil, "triggers", "scan"); code != 0 {
			t.Fatalf("rename scan: %d %s", code, out)
		}
		// Two processes contend: one alternates removing/restoring unit and scanning,
		// while the other sends on both heartbeat:poll and heartbeat:poll2.
		// On 6faf9754, heartbeat:poll was deleted on rename and immediately escaped.
		errCh := make(chan error, 2)
		go func() {
			for i := 0; i < 4; i++ {
				if i%2 == 0 {
					_ = os.Rename(unitPath, unitPath+".removed")
				} else {
					_ = os.Rename(unitPath+".removed", unitPath)
				}
				if out, code := runClean(t, home, nil, "triggers", "scan"); code != 0 {
					errCh <- fmt.Errorf("scan %d failed: %d %s", i, code, out)
					return
				}
			}
			errCh <- nil
		}()
		go func() {
			for i := 0; i < 4; i++ {
				for _, src := range []string{"heartbeat:poll", "heartbeat:poll2"} {
					out, code := runClean(t, home, nil, "session", "send", "ops", "hi", "--source", src, "--json")
					if code != 0 || !strings.Contains(out, `"muted": true`) {
						errCh <- fmt.Errorf("send %d (%s) escaped mute during concurrent scan: %d %s", i, src, code, out)
						return
					}
				}
			}
			errCh <- nil
		}()
		for range 2 {
			if err := <-errCh; err != nil {
				t.Fatal(err)
			}
		}
	})

	t.Run("mutedUntil_fails_closed_only_for_trigger_or_unit", func(t *testing.T) {
		logDir := t.TempDir()
		logging.Shutdown()
		logging.Init(logging.Config{LogDir: logDir, Debug: true, Level: "debug", Format: "json"})
		t.Cleanup(logging.Shutdown)

		db := openRunTestDB(t)
		_ = db.Close()

		// Trigger and unit sends fail closed.
		for _, tc := range []struct {
			name string
			src  triggers.Source
		}{
			{"named_trigger", triggers.Source{Kind: triggers.KindHeartbeat, Name: "ops"}},
			{"inferred_unit", triggers.Source{Kind: triggers.KindLaunchd, Name: "com.example.poll", Inferred: true}},
			{"explicit_cli_inside_unit", triggers.Source{Kind: triggers.KindCLI, Name: "cli", UnitKind: triggers.KindSystemd, Unit: "poll"}},
		} {
			fire := sendTriggerFire{db: db, source: tc.src}
			if _, _, err := fire.mutedUntil(); err == nil {
				t.Fatalf("%s: expected error on closed DB so session send refuses delivery, got nil", tc.name)
			}
		}

		// Normal sends (person at shell or session-to-session, no source, no unit) go on with a warning.
		for _, tc := range []struct {
			name string
			src  triggers.Source
		}{
			{"person_cli", triggers.Source{Kind: triggers.KindCLI, Name: "cli", Inferred: true}},
			{"session_send", triggers.Source{Kind: triggers.KindSession, Name: "sess-12345678"}},
		} {
			fire := sendTriggerFire{db: db, source: tc.src}
			until, id, err := fire.mutedUntil()
			if err != nil || !until.IsZero() || id != "" {
				t.Fatalf("%s: mutedUntil() = (%v, %q, %v), want (zero, \"\", nil)", tc.name, until, id, err)
			}
		}

		logging.Shutdown()
		data, err := os.ReadFile(filepath.Join(logDir, "debug.log"))
		if err != nil {
			t.Fatalf("read debug.log: %v", err)
		}
		if !strings.Contains(string(data), "trigger_mute_check_failed") {
			t.Fatalf("expected trigger_mute_check_failed warning in debug.log, got:\n%s", data)
		}
	})

	t.Run("damaged_mute_table_allows_normal_send_but_refuses_trigger_and_unit", func(t *testing.T) {
		home, _ := setupHome(t, "default")
		var dbPath string
		_ = filepath.WalkDir(home, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() && d.Name() == "state.db" {
				dbPath = p
			}
			return nil
		})
		if dbPath == "" {
			t.Fatalf("no state.db found under %s", home)
		}
		rawDB, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = rawDB.Close() })
		if _, err := rawDB.Exec(`ALTER TABLE trigger_mutes RENAME COLUMN muted_until TO broken_until`); err != nil {
			t.Fatal(err)
		}
		_ = rawDB.Close()

		// Person at shell (no --source, no unit) must NOT be refused by check trigger mute.
		out, code := runClean(t, home, nil, "session", "send", "ops", "hi", "--json")
		if code == 0 || strings.Contains(out, "check trigger mute") {
			t.Fatalf("person send should proceed to delivery attempt, not fail mute check: exit %d\n%s", code, out)
		}
		// Session-to-session send (no --source, no unit) must NOT be refused by check trigger mute.
		out, code = runClean(t, home, []string{"AGENTDECK_INSTANCE_ID=sender-12345678"}, "session", "send", "ops", "hi", "--json")
		if code == 0 || strings.Contains(out, "check trigger mute") {
			t.Fatalf("session send should proceed to delivery attempt, not fail mute check: exit %d\n%s", code, out)
		}
		for _, tc := range []struct {
			name       string
			env, flags []string
			refuse     bool
		}{
			{"ssh", []string{"SSH_CONNECTION=client 123 server 22"}, nil, false},
			{"command_center", nil, []string{"--source", "command-center"}, false},
			{"unit_command_center", []string{"XPC_SERVICE_NAME=com.example.poll"}, []string{"--source", "command-center"}, true},
			{"named_ssh", nil, []string{"--source", "ssh:job"}, true},
			{"unit", []string{"XPC_SERVICE_NAME=com.example.poll"}, []string{"--source", "cli:cli"}, true},
		} {
			for _, queue := range []bool{false, true} {
				name := tc.name
				args := append([]string{"session", "send", "ops", "hi", "--json"}, tc.flags...)
				if queue {
					name += "_queue"
					args = append(args, "--queue")
				}
				t.Run(name, func(t *testing.T) {
					out, code := runClean(t, home, tc.env, args...)
					if strings.Contains(out, "check trigger mute") != tc.refuse || (tc.refuse && code != 1) {
						t.Fatalf("want mute refusal %v, exit %d: %s", tc.refuse, code, out)
					}
				})
			}
		}
		// Named trigger send MUST fail closed with check trigger mute.
		out, code = runClean(t, home, nil, "session", "send", "ops", "hi", "--source", "heartbeat:ops", "--json")
		if code != 1 || !strings.Contains(out, "check trigger mute") {
			t.Fatalf("trigger send should fail closed on damaged mute table: exit %d\n%s", code, out)
		}
		// Inferred launchd unit send MUST fail closed with check trigger mute.
		out, code = runClean(t, home, []string{"XPC_SERVICE_NAME=com.example.poll"}, "session", "send", "ops", "hi", "--json")
		if code != 1 || !strings.Contains(out, "check trigger mute") {
			t.Fatalf("unit send should fail closed on damaged mute table: exit %d\n%s", code, out)
		}
	})

	t.Run("unit_id_accepted_in_mute_and_unmute_when_live_under_named_source", func(t *testing.T) {
		home, _ := setupHome(t, "default")
		launchDir := filepath.Join(home, "Library", "LaunchAgents")
		if err := os.MkdirAll(launchDir, 0o755); err != nil {
			t.Fatal(err)
		}
		plistPath := filepath.Join(launchDir, "com.example.poll.plist")
		plistNoSrc := `<plist><dict><key>Label</key><string>com.example.poll</string><key>ProgramArguments</key><array><string>/usr/bin/agent-deck</string><string>session</string><string>send</string><string>ops</string><string>hi</string></array></dict></plist>`
		plistNamed := `<plist><dict><key>Label</key><string>com.example.poll</string><key>ProgramArguments</key><array><string>/usr/bin/agent-deck</string><string>session</string><string>send</string><string>ops</string><string>hi</string><string>--source</string><string>heartbeat:poll</string></array></dict></plist>`
		if err := os.WriteFile(plistPath, []byte(plistNoSrc), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, code := runClean(t, home, nil, "triggers", "scan"); code != 0 {
			t.Fatalf("initial scan: %d %s", code, out)
		}
		if out, code := runClean(t, home, nil, "triggers", "mute", "launchd:com.example.poll", "--for", "24h"); code != 0 {
			t.Fatalf("mute unit id: %d %s", code, out)
		}
		// Unit gains --source heartbeat:poll (still pushed=0).
		if err := os.WriteFile(plistPath, []byte(plistNamed), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, code := runClean(t, home, nil, "triggers", "scan"); code != 0 {
			t.Fatalf("second scan: %d %s", code, out)
		}
		// Unit send is muted and reports trigger_id = launchd:com.example.poll.
		sendOut, code := runClean(t, home, []string{"XPC_SERVICE_NAME=com.example.poll"}, "session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json")
		if code != 0 {
			t.Fatalf("muted send: exit %d\n%s", code, sendOut)
		}
		var mutedResp struct {
			Muted     bool   `json:"muted"`
			TriggerID string `json:"trigger_id"`
		}
		if err := json.Unmarshal([]byte(sendOut), &mutedResp); err != nil || !mutedResp.Muted || mutedResp.TriggerID != "launchd:com.example.poll" {
			t.Fatalf("unexpected muted send response: %s (%v)", sendOut, err)
		}
		// Another sender with the same --source is NOT muted when only the unit id is muted.
		assertDeliveredAttempt(t, home, nil, "session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json")

		// Whatever trigger_id session send reported must work in mute and unmute.
		if out, code := runClean(t, home, nil, "triggers", "mute", mutedResp.TriggerID, "--for", "1h"); code != 0 {
			t.Fatalf("mute by reported unit trigger_id %q failed: exit %d\n%s", mutedResp.TriggerID, code, out)
		}
		if out, code := runClean(t, home, nil, "triggers", "unmute", mutedResp.TriggerID); code != 0 {
			t.Fatalf("unmute by reported unit trigger_id %q failed: exit %d\n%s", mutedResp.TriggerID, code, out)
		}
		assertDeliveredAttempt(t, home, []string{"XPC_SERVICE_NAME=com.example.poll"}, "session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json")

		// Muting the unit id directly while the live row is heartbeat:poll mutes only that unit; muting the source stops both.
		if out, code := runClean(t, home, nil, "triggers", "mute", "launchd:com.example.poll", "--for", "2h"); code != 0 {
			t.Fatalf("direct unit-id mute failed: exit %d\n%s", code, out)
		}
		assertMuted(t, home, []string{"XPC_SERVICE_NAME=com.example.poll"}, "session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json")
		assertDeliveredAttempt(t, home, nil, "session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json")
		if out, code := runClean(t, home, nil, "triggers", "mute", "heartbeat:poll", "--for", "2h"); code != 0 {
			t.Fatalf("source mute failed: exit %d\n%s", code, out)
		}
		assertMuted(t, home, []string{"XPC_SERVICE_NAME=com.example.poll"}, "session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json")
		assertMuted(t, home, nil, "session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json")
		if out, code := runClean(t, home, nil, "triggers", "unmute", "heartbeat:poll"); code != 0 {
			t.Fatalf("source unmute failed: exit %d\n%s", code, out)
		}
		assertDeliveredAttempt(t, home, []string{"XPC_SERVICE_NAME=com.example.poll"}, "session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json")
		assertDeliveredAttempt(t, home, nil, "session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json")
	})
}

// Partial scans: real read errors (unit dir/oversize/corrupted previously-listed plist/budget)
// unbind the unit, keep its mute, clean up other removed units, keep healthy units runnable,
// and leave triggers_scanned_at unchanged; deleted scripts count as normal absence.
func TestTriggerPartialScanCLI(t *testing.T) {
	t.Setenv("AGENTDECK_EVENTS_BUS", "0")
	for _, failure := range []string{"unit", "deleted_script", "oversize", "plist", "budget"} {
		t.Run(failure, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			db := openRunTestDB(t)
			dirs := triggers.DefaultScanDirs(home)
			write := func(path, body string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			scan := func() {
				t.Helper()
				if _, err := runTriggerScan(db, ""); err != nil {
					t.Fatal(err)
				}
			}
			script := filepath.Join(home, "poll.sh")
			unit := filepath.Join(dirs.SystemdUser, "poll.service")
			gone := filepath.Join(dirs.SystemdUser, "gone.service")
			good := filepath.Join(dirs.SystemdUser, "good.service")
			plist := filepath.Join(dirs.LaunchAgents, "night.plist")
			write(script, "agent-deck session send ops hi --source heartbeat:poll\n")
			write(unit, "[Service]\nExecStart=/bin/sh "+script+"\n")
			write(gone, "[Service]\nExecStart=agent-deck session start ops\n")
			write(good, "[Service]\nExecStart=agent-deck session start ops\n")
			write(plist, "<plist><dict><key>ProgramArguments</key><array><string>agent-deck</string><string>session</string><string>start</string><string>ops</string></array></dict></plist>")
			scan()

			id := "heartbeat:poll"
			if failure == "plist" {
				id = "launchd:night"
			}
			until := time.Now().Add(time.Hour).Truncate(time.Second)
			if err := triggers.SetMute(db, "", id, until); err != nil {
				t.Fatal(err)
			}
			// Remove gone.service normally: one unreadable file must not block its cleanup.
			if err := os.Rename(gone, gone+".removed"); err != nil {
				t.Fatal(err)
			}
			switch failure {
			case "unit":
				if err := os.Rename(unit, unit+".saved"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(unit, 0o755); err != nil {
					t.Fatal(err)
				}
			case "deleted_script":
				if err := os.Rename(script, script+".saved"); err != nil {
					t.Fatal(err)
				}
			case "oversize":
				write(unit, "[Service]\nExecStart=agent-deck session start ops --source heartbeat:poll\n"+strings.Repeat("#", triggers.MaxScriptSize+1))
			case "plist":
				write(plist, "<plist><dict>")
			case "budget":
				for i := 0; i < triggers.MaxScanFiles; i++ {
					write(filepath.Join(dirs.SystemdUser, fmt.Sprintf("a%d.timer", i)), "")
				}
			}
			if err := db.SetMeta(statedb.TriggerScanStampKey, "1"); err != nil {
				t.Fatal(err)
			}
			scan()

			wantStale := failure != "deleted_script"
			if triggers.ScanStale(db, time.Hour, time.Now()) != wantStale {
				t.Errorf("%s: ScanStale = %v, want %v", failure, !wantStale, wantStale)
			}
			if row, err := db.GetTrigger(id); err != nil || row == nil || row.Scanned || row.Unit != "" || !row.MutedUntil.Equal(until) {
				t.Errorf("%s: want %s unbound and muted until %v, got %+v (%v)", failure, id, until, row, err)
			}
			if row, err := db.GetTrigger("systemd:gone"); err != nil || row != nil {
				t.Errorf("%s: removed gone.service was not cleaned up: %+v (%v)", failure, row, err)
			}
			if failure != "budget" {
				if row, err := db.GetTrigger("systemd:good"); err != nil || row == nil || !row.Scanned || row.Unit != "good" {
					t.Errorf("%s: healthy good.service lost binding: %+v (%v)", failure, row, err)
				}
			}
		})
	}
}

func TestTriggerMuteMoveWarning(t *testing.T) {
	for _, mode := range []string{"scan", "list", "muted"} {
		t.Run(mode, func(t *testing.T) {
			home := t.TempDir()
			dir := triggers.DefaultScanDirs(home).SystemdUser
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			unit := func(name, source string) {
				t.Helper()
				writeFile(t, filepath.Join(dir, name+".service"), "[Service]\nExecStart=/usr/bin/agent-deck session send ops hi --source heartbeat:"+source+"\n", 0600)
			}
			run := func(args ...string) string {
				t.Helper()
				out, stderr, code := runAgentDeckEnv(t, home, "", nil, args...)
				if code != 0 {
					t.Fatalf("%v: %s %s", args, out, stderr)
				}
				return out
			}
			run("add", "-t", "ops", "-c", "claude", "--no-parent", home)
			unit("one", "old")
			unit("two", "shared")
			run("triggers", "scan")
			run("triggers", "mute", "heartbeat:old", "--for", "2h")
			if mode == "muted" {
				run("triggers", "mute", "heartbeat:shared", "--for", "1h")
			}
			unit("one", "shared")
			args := []string{"triggers", "scan"}
			if mode == "list" {
				args = []string{"triggers", "--json"}
				var path string
				if err := filepath.WalkDir(home, func(p string, d os.DirEntry, e error) error {
					if e == nil && d.Name() == "state.db" {
						path = p
					}
					return e
				}); err != nil {
					t.Fatal(err)
				}
				db, err := sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				_, err = db.Exec("UPDATE metadata SET value='1' WHERE key=?", statedb.TriggerScanStampKey)
				_ = db.Close()
				if err != nil {
					t.Fatal(err)
				}
			}
			msg := run(args...)
			want := mode != "muted"
			if strings.Contains(msg, "triggers mute") != want || want && (!strings.Contains(msg, "systemd:one") || !strings.Contains(msg, "heartbeat:shared")) {
				t.Fatalf("move warning wanted=%v, got %s", want, msg)
			}
			if msg := run("triggers", "scan"); strings.Contains(msg, "triggers mute") {
				t.Fatalf("reported twice: %s", msg)
			}
		})
	}
}
