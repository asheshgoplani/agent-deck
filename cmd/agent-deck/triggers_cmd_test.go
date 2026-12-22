package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func TestTriggerScanIncompleteSource(t *testing.T) {
	t.Setenv("AGENTDECK_EVENTS_BUS", "0")
	for _, failure := range []string{"unit", "directory", "script", "script directory", "budget", "oversize", "timer", "plist"} {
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
			plist := filepath.Join(dirs.LaunchAgents, "night.plist")
			write(script, "agent-deck session send ops hi --source heartbeat:poll\n")
			write(unit, "[Service]\nExecStart=/bin/sh "+script+"\n")
			write(plist, "<plist><dict><key>ProgramArguments</key><array><string>agent-deck</string><string>session</string><string>start</string><string>ops</string></array></dict></plist>")
			scan()
			id, other := "heartbeat:poll", "launchd:night"
			if failure == "plist" {
				id, other = other, id
			}
			until := time.Now().Add(time.Hour).Truncate(time.Second)
			if err := triggers.SetMute(db, "", id, until); err != nil {
				t.Fatal(err)
			}

			// Remove the other scheduler's unit normally. Its complete scan
			// should still prune that row.
			move := func(path string) {
				t.Helper()
				if err := os.Rename(path, path+".saved"); err != nil {
					t.Fatal(err)
				}
			}
			if failure == "plist" {
				move(unit)
				write(plist, "<plist><dict>")
			} else {
				move(plist)
				switch failure {
				case "unit":
					move(unit)
					// A directory in place of the file also fails as root.
					if err := os.Mkdir(unit, 0o755); err != nil {
						t.Fatal(err)
					}
				case "directory":
					move(dirs.SystemdUser)
				case "script":
					move(script)
				case "script directory":
					move(script)
					if err := os.Mkdir(script, 0o755); err != nil {
						t.Fatal(err)
					}
				case "timer":
					if err := os.Mkdir(filepath.Join(dirs.SystemdUser, "poll.timer"), 0o755); err != nil {
						t.Fatal(err)
					}
				case "oversize":
					write(unit, "[Service]\nExecStart=agent-deck session start ops --source heartbeat:poll\n"+strings.Repeat("#", triggers.MaxScriptSize+1))
				case "budget":
					for i := 0; i < triggers.MaxScanFiles; i++ {
						write(filepath.Join(dirs.SystemdUser, fmt.Sprintf("a%d.timer", i)), "")
					}
				}
			}
			if err := db.SetMeta("triggers_scanned_at", "1"); err != nil {
				t.Fatal(err)
			}
			scan()
			stale := triggers.ScanStale(db, time.Hour, time.Now())
			if stale != (failure != "directory") {
				t.Errorf("stale after %s = %v", failure, stale)
			}
			if row, err := db.GetTrigger(id); err != nil || row == nil || row.Scanned || row.Unit != "" || row.ConfigPath != "" || !row.MutedUntil.Equal(until) {
				t.Errorf("want %s muted without binding: %+v, %v", id, row, err)
			}
			if row, err := db.GetTrigger(other); err != nil || row != nil {
				t.Fatalf("complete scan kept %s: %+v, %v", other, row, err)
			}
		})
	}
}

func TestTriggerScanPerFileRetention(t *testing.T) {
	t.Setenv("AGENTDECK_EVENTS_BUS", "0")
	for _, cause := range []string{"missing binary", "shell directory", "missing directory", "unreadable unit"} {
		t.Run(cause, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			db := openRunTestDB(t)
			dir := triggers.DefaultScanDirs(home).SystemdUser
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			write := func(name, command string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, name+".service"), []byte("[Service]\nExecStart="+command+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			move := func(path string) {
				t.Helper()
				if err := os.Rename(path, path+".saved"); err != nil {
					t.Fatal(err)
				}
			}
			scan := func() {
				t.Helper()
				if _, err := runTriggerScan(db, ""); err != nil {
					t.Fatal(err)
				}
			}
			for _, name := range []string{"gone", "flaky", "good"} {
				write(name, "agent-deck session start ops")
			}
			scan()
			move(filepath.Join(dir, "gone.service"))
			if err := db.SetMeta("triggers_scanned_at", "1"); err != nil {
				t.Fatal(err)
			}
			switch cause {
			case "missing binary":
				write("other", "/opt/removed-app/bin/app --serve")
			case "shell directory":
				write("other", "/bin/sh -c 'cd /var/log && rotate'")
			case "missing directory":
				move(dir)
			case "unreadable unit":
				path := filepath.Join(dir, "flaky.service")
				move(path)
				if err := os.Mkdir(path, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			scan()
			if row, err := db.GetTrigger("systemd:gone"); err != nil || row != nil {
				t.Errorf("removed job still present: %+v, %v", row, err)
			}
			if stale := triggers.ScanStale(db, time.Hour, time.Now()); stale != (cause == "unreadable unit") {
				t.Errorf("stale = %v", stale)
			}
			if cause == "missing directory" {
				return
			}
			if row, err := db.GetTrigger("systemd:good"); err != nil || row == nil || !row.Scanned || row.Unit != "good" {
				t.Errorf("healthy job = %+v, %v", row, err)
			}
			if cause != "unreadable unit" {
				return
			}
			for miss := 1; miss <= 3; miss++ {
				if miss > 1 {
					scan()
				}
				row, err := db.GetTrigger("systemd:flaky")
				if err != nil || (row != nil) != (miss < 3) || row != nil && (row.Scanned || row.Unit != "" || row.UnitKind != "" || row.ConfigPath != "") {
					t.Errorf("miss %d: want unbound until third miss, got %+v, %v", miss, row, err)
				}
			}
		})
	}
}

func TestTriggerScanLegacyAndAgeBound(t *testing.T) {
	t.Setenv("AGENTDECK_EVENTS_BUS", "0")
	home := t.TempDir()
	t.Setenv("HOME", home)
	db := openRunTestDB(t)
	dir := triggers.DefaultScanDirs(home).SystemdUser
	path := filepath.Join(dir, "old.service")
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	old := statedb.TriggerRow{ID: "heartbeat:old", Kind: "heartbeat", Source: "old", Unit: "old", ConfigPath: path, Target: "ops"}
	gone := statedb.TriggerRow{ID: "heartbeat:gone", Kind: "heartbeat", Source: "gone", Unit: "gone", ConfigPath: filepath.Join(dir, "gone.service")}
	if err := db.ReplaceScannedTriggers([]statedb.TriggerRow{old, gone}); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Hour).Truncate(time.Second)
	if err := triggers.SetMute(db, "", old.ID, until); err != nil {
		t.Fatal(err)
	}
	eightDaysAgo := time.Now().Add(-8 * 24 * time.Hour).Unix()
	if _, err := db.DB().Exec("UPDATE triggers SET verified_at = ?, updated_at = ?", eightDaysAgo, eightDaysAgo); err != nil {
		t.Fatal(err)
	}
	if _, err := runTriggerScan(db, ""); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.DB().QueryRow("SELECT COUNT(*) FROM triggers").Scan(&count); err != nil || count != 0 {
		t.Errorf("retained %d stale scan rows: %v", count, err)
	}
	if got := triggers.MutedUntil(db, old.ID, time.Now()); !got.Equal(until) {
		t.Errorf("mute after age bound = %v, want %v", got, until)
	}
	if err := os.Rename(path, path+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("[Service]\nExecStart=agent-deck session start ops\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runTriggerScan(db, ""); err != nil {
		t.Fatal(err)
	}
	if got := triggers.MutedUntil(db, "systemd:old", time.Now()); !got.Equal(until) {
		t.Errorf("rekeyed legacy mute = %v, want %v", got, until)
	}
}

func TestTriggerSharedMuteReceiver(t *testing.T) {
	t.Setenv("AGENTDECK_EVENTS_BUS", "0")
	db := openRunTestDB(t)
	a := triggers.Found{Kind: "systemd", Unit: "a", Target: "ops", TargetProfile: "work", Source: "heartbeat:poll"}
	b := a
	b.Unit = "b"
	if err := triggers.ApplyScan(db, "", "box", []triggers.Found{a}); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Hour).Truncate(time.Second)
	if err := triggers.SetMute(db, "", a.ID(), until); err != nil {
		t.Fatal(err)
	}
	if err := triggers.ApplyScan(db, "", "box", []triggers.Found{a, b}); err != nil {
		t.Fatal(err)
	}
	fire := sendTriggerFire{db: db, source: triggers.Source{Kind: "heartbeat", Name: "poll", UnitKind: "systemd", Unit: "a"}, target: "ops", targetProfile: "work"}
	if got, _ := fire.mutedUntil(); !got.Equal(until) {
		t.Errorf("a mute = %v, want %v", got, until)
	}
	fire.source.Unit = "b"
	if got, _ := fire.mutedUntil(); !got.IsZero() {
		t.Errorf("b incorrectly muted until %v", got)
	}
}

func TestTriggerSharedMuteCLI(t *testing.T) {
	home := t.TempDir()
	dir := triggers.DefaultScanDirs(home).SystemdUser
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, unit := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(dir, unit+".service"), []byte("[Service]\nExecStart=agent-deck session send ops hi --source heartbeat:poll\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) string {
		t.Helper()
		out, stderr, code := runAgentDeck(t, home, append([]string{"triggers"}, args...)...)
		if code != 0 {
			t.Fatalf("%v: exit %d: %s %s", args, code, out, stderr)
		}
		return out
	}
	type member struct {
		ID    string     `json:"mute_id"`
		Unit  string     `json:"unit"`
		Until *time.Time `json:"muted_until"`
	}
	list := func() []member {
		t.Helper()
		var doc struct {
			Triggers []struct {
				Members []member `json:"mute_targets"`
			} `json:"triggers"`
		}
		out := run("--all", "--json")
		if err := json.Unmarshal([]byte(out), &doc); err != nil || len(doc.Triggers) != 1 || len(doc.Triggers[0].Members) != 2 {
			t.Fatalf("want two individual mute targets: %s (%v)", out, err)
		}
		return doc.Triggers[0].Members
	}
	run("scan")
	m := list()
	if m[0].Unit != "a" || m[1].Unit != "b" || m[0].ID == "" || m[0].ID == m[1].ID {
		t.Fatalf("indistinguishable targets: %+v", m)
	}
	run("mute", m[0].ID, "--for", "2h")
	if got := list(); got[0].Until == nil || got[1].Until != nil {
		t.Fatalf("mute leaked: %+v", got)
	}
	run("mute", m[1].ID, "--for", "1h")
	both := list()
	if both[1].Until == nil || !both[0].Until.After(*both[1].Until) {
		t.Fatalf("independent deadlines: %+v", both)
	}
	if err := os.Rename(dir, dir+".saved"); err != nil {
		t.Fatal(err)
	}
	run("scan")
	got := list()
	table := run("--all")
	for i, target := range got {
		if target.Until == nil || !target.Until.Equal(*both[i].Until) || !strings.Contains(table, target.ID) {
			t.Errorf("missing retained target %v in %s", target, table)
		}
	}
	run("unmute", m[0].ID)
	run("scan")
	if rows := listTriggers(t, home, "--all").Triggers; len(rows) != 1 || rows[0].MutedUntil == nil || *rows[0].MutedUntil != both[1].Until.Format(time.RFC3339) {
		t.Errorf("unmuting a changed b: %+v", rows)
	}
}

func TestTriggerProbeStampThroughPruning(t *testing.T) {
	t.Setenv("AGENTDECK_EVENTS_BUS", "0")
	home := t.TempDir()
	t.Setenv("HOME", home)
	db := openRunTestDB(t)
	dir := triggers.DefaultScanDirs(home).SystemdUser
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(home, "poll.sh")
	if err := os.WriteFile(script, []byte("agent-deck session send ops hi\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "poll.service"), []byte("[Service]\nExecStart=/bin/sh "+script+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	scan := func() int {
		t.Helper()
		n, err := runTriggerScan(db, "")
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if scan() != 1 {
		t.Fatal("script not discovered")
	}
	if err := db.SetMeta("triggers_scanned_at", "1"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(script, script+".saved"); err != nil {
		t.Fatal(err)
	}
	for miss := 1; miss <= 6; miss++ {
		if scan() != 0 {
			t.Fatal("unreadable script discovered")
		}
		if stamp, err := db.GetMeta("triggers_scanned_at"); err != nil || stamp != "1" {
			t.Errorf("miss %d advanced stamp to %q: %v", miss, stamp, err)
		}
		if row, err := db.GetTrigger("systemd:poll"); err != nil || miss >= 3 && row != nil {
			t.Errorf("miss %d retained row %+v: %v", miss, row, err)
		}
	}
	if err := os.Rename(script+".saved", script); err != nil {
		t.Fatal(err)
	}
	if scan() != 1 || triggers.ScanStale(db, time.Hour, time.Now()) {
		t.Fatal("successful probe did not restore complete stamp")
	}
}

// Finding 1 CLI regression: a push-only mute stays effective after the first
// scan discovers multiple units sharing that source, survives a second scan,
// and clears when the source-level mute_id is unmuted.
func TestTriggerPushOnlyMuteToSharedCLI(t *testing.T) {
	home := t.TempDir()
	addSessionJSON(t, home, "ops", "claude")

	// Push-only send creates the trigger row; mute it before any scan discovers units.
	if _, _, code := runAgentDeck(t, home, "session", "send", "ops", "ping", "--source", "heartbeat:poll"); code != 1 {
		t.Fatalf("initial send to stopped session: exit %d, want 1", code)
	}
	if out, stderr, code := runAgentDeck(t, home, "triggers", "mute", "heartbeat:poll", "--for", "2h", "--json"); code != 0 {
		t.Fatalf("mute push-only: exit %d %s %s", code, out, stderr)
	}

	// First scan discovers two units sharing heartbeat:poll.
	dir := triggers.DefaultScanDirs(home).SystemdUser
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, unit := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(dir, unit+".service"),
			[]byte("[Service]\nExecStart=agent-deck session send ops hi --source heartbeat:poll\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if out, stderr, code := runAgentDeck(t, home, "triggers", "scan"); code != 0 {
		t.Fatalf("first scan: exit %d %s %s", code, out, stderr)
	}

	assertMutedSend := func(stage string) {
		t.Helper()
		out, stderr, code := runAgentDeck(t, home, "session", "send", "ops", "ping", "--source", "heartbeat:poll", "--json")
		if code != 0 || !strings.Contains(out, `"muted": true`) {
			t.Fatalf("%s: expected muted send (exit 0), got exit %d\n%s\n%s", stage, code, out, stderr)
		}
	}
	assertMutedSend("after first shared scan")

	// Second scan must preserve the source-level mute.
	if out, stderr, code := runAgentDeck(t, home, "triggers", "scan"); code != 0 {
		t.Fatalf("second scan: exit %d %s %s", code, out, stderr)
	}
	assertMutedSend("after second shared scan")

	// Locate the source-level mute_id from triggers --all --json (Unit == "").
	out, stderr, code := runAgentDeck(t, home, "triggers", "--all", "--json")
	if code != 0 {
		t.Fatalf("triggers --all: exit %d %s %s", code, out, stderr)
	}
	var doc struct {
		Triggers []struct {
			ID      string `json:"id"`
			Muted   bool   `json:"muted"`
			Members []struct {
				ID    string     `json:"mute_id"`
				Unit  string     `json:"unit"`
				Until *time.Time `json:"muted_until"`
			} `json:"mute_targets"`
		} `json:"triggers"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil || len(doc.Triggers) != 1 || !doc.Triggers[0].Muted {
		t.Fatalf("triggers --all doc: %v\n%s", err, out)
	}
	var srcMuteID string
	for _, m := range doc.Triggers[0].Members {
		if m.Unit == "" {
			if m.Until == nil {
				t.Fatalf("source-level mute target missing deadline: %+v", m)
			}
			srcMuteID = m.ID
		} else if m.Until != nil {
			t.Fatalf("unit %q unexpectedly inherited source mute: %+v", m.Unit, m)
		}
	}
	if srcMuteID == "" {
		t.Fatalf("missing source-level mute_id in %+v", doc.Triggers[0].Members)
	}

	// Unmute the source-level policy and verify delivery resumes (exit 1 on stopped session).
	if out, stderr, code := runAgentDeck(t, home, "triggers", "unmute", srcMuteID, "--json"); code != 0 {
		t.Fatalf("unmute source policy: exit %d %s %s", code, out, stderr)
	}
	if out, stderr, code := runAgentDeck(t, home, "session", "send", "ops", "after-unmute", "--source", "heartbeat:poll"); code != 1 {
		t.Fatalf("send after unmute: exit %d, want 1 (stopped session)\n%s\n%s", code, out, stderr)
	}
}

// Finding 2 CLI regression: implicit and explicit effective profiles match in
// both directions (including a custom config default_profile), while two
// genuinely different profiles do not share a mute.
func TestTriggerMuteEffectiveProfileCLI(t *testing.T) {
	t.Run("default profile implicit vs explicit both directions", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			unitLine string
			sendArgs []string
			sendEnv  []string
		}{
			{
				name:     "scan without -p muted on explicit -p default send",
				unitLine: "ExecStart=/usr/bin/agent-deck session send ops hi --source heartbeat:poll",
				sendArgs: []string{"-p", "default", "session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json"},
				sendEnv:  []string{"AGENTDECK_PROFILE=", "XPC_SERVICE_NAME="},
			},
			{
				name:     "scan with -p default muted on implicit send",
				unitLine: "ExecStart=/usr/bin/agent-deck -p default session send ops hi --source heartbeat:poll",
				sendArgs: []string{"session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json"},
				sendEnv:  []string{"AGENTDECK_PROFILE="},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				home := t.TempDir()
				addSessionJSON(t, home, "ops", "claude")
				dir := triggers.DefaultScanDirs(home).SystemdUser
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "poll.service"),
					[]byte("[Service]\n"+tc.unitLine+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				if out, stderr, code := runAgentDeckEnv(t, home, "", []string{"AGENTDECK_PROFILE="}, "triggers", "scan"); code != 0 {
					t.Fatalf("scan: exit %d %s %s", code, out, stderr)
				}
				if out, stderr, code := runAgentDeckEnv(t, home, "", []string{"AGENTDECK_PROFILE="}, "triggers", "mute", "heartbeat:poll", "--for", "2h"); code != 0 {
					t.Fatalf("mute: exit %d %s %s", code, out, stderr)
				}
				out, stderr, code := runAgentDeckEnv(t, home, "", tc.sendEnv, tc.sendArgs...)
				if code != 0 || !strings.Contains(out, `"muted": true`) {
					t.Fatalf("expected muted send, got exit %d\n%s\n%s", code, out, stderr)
				}
			})
		}
	})

	t.Run("custom config default_profile work", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
		t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
		t.Setenv("AGENTDECK_PROFILE", "")
		if err := session.SaveConfig(&session.Config{DefaultProfile: "work"}); err != nil {
			t.Fatal(err)
		}

		// Create session "ops" in profile "work" (configured default) and in "default" (a different profile).
		if out, stderr, code := runAgentDeckEnv(t, home, "", []string{"AGENTDECK_PROFILE="}, "-p", "work", "add", "-t", "ops", "-c", "claude", "--json", home); code != 0 {
			t.Fatalf("add work session: exit %d %s %s", code, out, stderr)
		}
		if out, stderr, code := runAgentDeckEnv(t, home, "", []string{"AGENTDECK_PROFILE="}, "-p", "default", "add", "-t", "ops", "-c", "claude", "--json", home); code != 0 {
			t.Fatalf("add default session: exit %d %s %s", code, out, stderr)
		}

		dir := triggers.DefaultScanDirs(home).SystemdUser
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		// Unit without -p: targets configured default "work".
		if err := os.WriteFile(filepath.Join(dir, "poll.service"),
			[]byte("[Service]\nExecStart=/usr/bin/agent-deck session send ops hi --source heartbeat:poll\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		// Scan and mute in the configured default profile ("work").
		if out, stderr, code := runAgentDeckEnv(t, home, "", []string{"AGENTDECK_PROFILE="}, "triggers", "scan"); code != 0 {
			t.Fatalf("scan work: exit %d %s %s", code, out, stderr)
		}
		if out, stderr, code := runAgentDeckEnv(t, home, "", []string{"AGENTDECK_PROFILE="}, "triggers", "mute", "heartbeat:poll", "--for", "2h"); code != 0 {
			t.Fatalf("mute work: exit %d %s %s", code, out, stderr)
		}

		// Explicit -p work send must be muted.
		if out, stderr, code := runAgentDeckEnv(t, home, "", []string{"AGENTDECK_PROFILE="}, "-p", "work", "session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json"); code != 0 || !strings.Contains(out, `"muted": true`) {
			t.Fatalf("explicit -p work send not muted: exit %d\n%s\n%s", code, out, stderr)
		}
		// Explicit -p default send is a different profile and must NOT be muted (exit 1 on stopped session).
		if out, stderr, code := runAgentDeckEnv(t, home, "", []string{"AGENTDECK_PROFILE="}, "-p", "default", "session", "send", "ops", "hi", "--source", "heartbeat:poll"); code != 1 {
			t.Fatalf("different profile -p default was muted or errored unexpectedly: exit %d\n%s\n%s", code, out, stderr)
		}
	})
}

// Sonnet M1 (all five inputs), M2, M3, and Neon MF3: an unreadable/dynamic
// profile is unknown (matches any profile in the DB where it was muted),
// env clearing/wrapper profiles work end-to-end, and changing config.json
// default_profile later never drops or shifts an active mute.
func TestTriggerMuteUnknownProfileAndDefaultChangeCLI(t *testing.T) {
	runClean := func(t *testing.T, home string, extraEnv []string, args ...string) (string, int) {
		t.Helper()
		base := []string{"AGENTDECK_PROFILE=", "XPC_SERVICE_NAME=", "INVOCATION_ID=", "CLAUDE_CONFIG_DIR="}
		out, stderr, code := runAgentDeckEnv(t, home, "", append(base, extraEnv...), args...)
		return out + stderr, code
	}

	t.Run("muted job cannot send across unknown and env-wrapped profiles", func(t *testing.T) {
		cases := []struct {
			name, unit, profile string
			sendEnv             []string
		}{
			{"control_implicit", "ExecStart=/usr/bin/agent-deck session send ops hi --source heartbeat:poll\n", "default", nil},
			{"env_u_with_Environment", "Environment=AGENTDECK_PROFILE=work\nExecStart=/usr/bin/env -u AGENTDECK_PROFILE agent-deck session send ops hi --source heartbeat:poll\n", "default", nil},
			{"env_i_with_Environment", "Environment=AGENTDECK_PROFILE=work\nExecStart=/usr/bin/env -i agent-deck session send ops hi --source heartbeat:poll\n", "default", nil},
			{"env_empty_assign_with_Environment", "Environment=AGENTDECK_PROFILE=work\nExecStart=/usr/bin/env AGENTDECK_PROFILE= agent-deck session send ops hi --source heartbeat:poll\n", "default", nil},
			{"profile_from_EnvironmentFile", "EnvironmentFile=%h/deck.env\nExecStart=/usr/bin/agent-deck session send ops hi --source heartbeat:poll\n", "work", []string{"AGENTDECK_PROFILE=work"}},
			{"profile_from_manager_env", "ExecStart=/usr/bin/agent-deck session send ops hi --source heartbeat:poll\n", "work", []string{"AGENTDECK_PROFILE=work"}},
			{"dynamic_env_profile", "Environment=P=work\nExecStart=/usr/bin/env AGENTDECK_PROFILE=${P} agent-deck session send ops hi --source heartbeat:poll\n", "work", []string{"AGENTDECK_PROFILE=work"}},
			{"shell_quoted_env_assign", "ExecStart=/usr/bin/env \"AGENTDECK_PROFILE=work\" /bin/sh -c \"agent-deck session send ops --source heartbeat:poll hi\"\n", "work", []string{"AGENTDECK_PROFILE=work"}},
			{"shell_env_S_assign", "ExecStart=/usr/bin/env -S \"AGENTDECK_PROFILE=work /bin/sh -c 'agent-deck session send ops --source heartbeat:poll hi'\"\n", "work", []string{"AGENTDECK_PROFILE=work"}},
			{"dynamic_p_flag", "Environment=P=work\nExecStart=/usr/bin/agent-deck -p ${P} session send ops hi --source heartbeat:poll\n", "work", []string{"AGENTDECK_PROFILE=work"}},
			{"CLAUDE_CONFIG_DIR_inferred", "Environment=CLAUDE_CONFIG_DIR=%h/.claude-work\nExecStart=/usr/bin/agent-deck session send ops hi --source heartbeat:poll\n", "work", []string{"CLAUDE_CONFIG_DIR=/nonexist/.claude-work"}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				home := t.TempDir()
				for _, p := range []string{"default", "work"} {
					if out, code := runClean(t, home, nil, "-p", p, "add", "-t", "ops", "-c", "claude", "--no-parent", "--json", home); code != 0 {
						t.Fatalf("add %s: %d %s", p, code, out)
					}
				}
				dir := triggers.DefaultScanDirs(home).SystemdUser
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "poll.service"), []byte("[Service]\n"+tc.unit), 0o600); err != nil {
					t.Fatal(err)
				}
				if out, code := runClean(t, home, nil, "-p", tc.profile, "triggers", "scan"); code != 0 {
					t.Fatalf("scan: %d %s", code, out)
				}
				if out, code := runClean(t, home, nil, "-p", tc.profile, "triggers", "mute", "heartbeat:poll", "--for", "2h"); code != 0 {
					t.Fatalf("mute: %d %s", code, out)
				}
				out, code := runClean(t, home, tc.sendEnv, "session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json")
				if code != 0 || !strings.Contains(out, `"muted": true`) {
					t.Fatalf("muted job sent: exit %d\n%s", code, out)
				}
			})
		}
	})

	t.Run("changing config default_profile later keeps active mutes and lists unknown profile", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
		t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
		t.Setenv("AGENTDECK_PROFILE", "")

		for _, p := range []string{"default", "work"} {
			if out, code := runClean(t, home, nil, "-p", p, "add", "-t", "ops", "-c", "claude", "--no-parent", "--json", home); code != 0 {
				t.Fatalf("add %s: %d %s", p, code, out)
			}
		}
		dir := triggers.DefaultScanDirs(home).SystemdUser
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "poll.service"),
			[]byte("[Service]\nExecStart=/usr/bin/agent-deck session send ops hi --source heartbeat:poll\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		// Scan and mute while default_profile is "default".
		if out, code := runClean(t, home, nil, "-p", "default", "triggers", "scan"); code != 0 {
			t.Fatalf("scan: %d %s", code, out)
		}
		if out, code := runClean(t, home, nil, "-p", "default", "triggers", "mute", "heartbeat:poll", "--for", "2h"); code != 0 {
			t.Fatalf("mute: %d %s", code, out)
		}
		// Change config.json default_profile to "work".
		if err := session.SaveConfig(&session.Config{DefaultProfile: "work"}); err != nil {
			t.Fatal(err)
		}
		// Explicit -p default send must still be muted.
		out, code := runClean(t, home, nil, "-p", "default", "session", "send", "ops", "hi", "--source", "heartbeat:poll", "--json")
		if code != 0 || !strings.Contains(out, `"muted": true`) {
			t.Fatalf("mute lost on -p default after default_profile changed: exit %d\n%s", code, out)
		}

		// Add a second unit sharing heartbeat:poll and rescan in default:
		// list must show unknown profile (not "default" or "work") and keep poll muted.
		if err := os.WriteFile(filepath.Join(dir, "poll2.service"),
			[]byte("[Service]\nExecStart=/usr/bin/agent-deck session send ops hi --source heartbeat:poll\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, code := runClean(t, home, nil, "-p", "default", "triggers", "scan"); code != 0 {
			t.Fatalf("rescan: %d %s", code, out)
		}
		table, code := runClean(t, home, nil, "-p", "default", "triggers", "--all")
		if code != 0 || !strings.Contains(table, "profile unknown") {
			t.Fatalf("triggers --all should show unknown profile: exit %d\n%s", code, table)
		}
		jsonOut, code := runClean(t, home, nil, "-p", "default", "triggers", "--all", "--json")
		if code != 0 {
			t.Fatalf("triggers --all --json: %d %s", code, jsonOut)
		}
		var doc struct {
			Triggers []struct {
				ID      string `json:"id"`
				Members []struct {
					Unit    string     `json:"unit"`
					Profile string     `json:"target_profile"`
					Present bool       `json:"present"`
					Until   *time.Time `json:"muted_until"`
				} `json:"mute_targets"`
			} `json:"triggers"`
		}
		if err := json.Unmarshal([]byte(jsonOut), &doc); err != nil || len(doc.Triggers) != 1 || len(doc.Triggers[0].Members) != 2 {
			t.Fatalf("unexpected shared list after default_profile change: %v\n%s", err, jsonOut)
		}
		for _, m := range doc.Triggers[0].Members {
			if m.Profile != "" {
				t.Errorf("unit %s guessed target_profile=%q, want empty (unknown)", m.Unit, m.Profile)
			}
			if !m.Present {
				t.Errorf("unit %s became absent after default_profile change: %+v", m.Unit, m)
			}
			if m.Unit == "poll" && m.Until == nil {
				t.Errorf("unit poll lost its mute after default_profile change: %+v", m)
			}
		}
	})
}
