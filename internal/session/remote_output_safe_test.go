package session

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/update"
)

// RS-3: a remote (possibly compromised) must never put terminal control
// sequences on the local terminal or into the TUI, and a malformed remote ID
// is refused, never rewritten. Each test below is a reviewer's PoC against
// the earlier attempt (pre-parse lexer), kept as a regression test of the
// parse-then-clean design (remote_safe.go).

// hasControl reports any C0/C1 control except newline and tab, DEL, and
// the bidi / invisible characters termtext drops.
func hasControl(s string) bool {
	for _, r := range s {
		switch {
		case r == '\n' || r == '\t':
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			return true
		case r == 0x200b || r == 0xfeff || r == 0x202e || r == 0x2066:
			return true
		}
	}
	return false
}

// timerFields lists every printable field of a timer status.
func timerFields(st update.TimerStatus) []string {
	return []string{st.Kind, st.Path, st.Detail, st.LegacyUnit, st.LegacyPath, st.LastRun, st.NextRun, st.Note}
}

// Review r1 F1 and r2 F1: an answer with leading text, or one starting with
// '[', put a decoded ESC (OSC 52, screen clear) into the timer kind and the
// install error that remote list --check and remote update --install-timer
// print. The whole sequence must go, not only its ESC.
func TestRemoteTimerAnswers_LeadingTextOrBracketCannotSmuggleEscapes(t *testing.T) {
	statusReplies := map[string]string{
		"leading text":    "notice\n{\"kind\":\"systemd\\u001b[2J\",\"installed\":true,\"active\":true}",
		"leading bracket": "[\" {\"kind\":\"\\u001b]52;c;cHduZWQ=\\u0007systemd\",\"installed\":true,\"active\":true}",
		"every field":     "{\"kind\":\"systemd\",\"installed\":true,\"active\":true,\"path\":\"/p\\u001b]8;;x\\u001b\\\\\",\"detail\":\"d\\u009b2J\",\"legacy_unit\":\"u\\u202e\",\"legacy_path\":\"l\\u0007\",\"last_run\":\"r\\u001b[H\",\"next_run\":\"n\\u001bc\",\"note\":\"x\\r\\ny\"}",
	}
	for name, reply := range statusReplies {
		r, _ := timerStubRunner(func([]string) ([]byte, error) { return []byte(reply), nil })
		st := r.FetchTimerStatus(context.Background())
		for _, f := range timerFields(st) {
			if hasControl(f) {
				t.Errorf("%s: FetchTimerStatus field %q keeps a terminal control (status %+v)", name, f, st)
			}
		}
		if st.Kind != "systemd" {
			t.Errorf("%s: Kind = %q, want \"systemd\" (the whole sequence dropped)", name, st.Kind)
		}
	}

	installReplies := map[string]string{
		"leading text":    "e {\"action\":\"installed\",\"error\":\"e\\u001b]52;c;cHduZWQ=\\u0007\\u001b[2J\",\"status\":{\"kind\":\"systemd\\u001b[2J\"}}",
		"leading bracket": "[\" {\"action\":\"installed\",\"error\":\"e\\u001b]52;c;cHduZWQ=\\u0007\\u001b[2J\",\"status\":{\"kind\":\"systemd\"}}",
	}
	for name, reply := range installReplies {
		r, _ := timerStubRunner(func([]string) ([]byte, error) { return []byte(reply), nil })
		inst, err := r.InstallUpdateTimer(context.Background(), false)
		if err == nil {
			t.Fatalf("%s: install error was lost", name)
		}
		if err.Error() != "e" {
			t.Errorf("%s: install error = %q, want \"e\"", name, err.Error())
		}
		for _, f := range append(timerFields(inst.Status), inst.Action, inst.Summary()) {
			if hasControl(f) {
				t.Errorf("%s: install answer field %q keeps a terminal control", name, f)
			}
		}
	}
}

// A legacy (text) answer keeps its text readable: braces, quotes,
// backslashes and words survive, only the escape sequences go (review r1 F6,
// r2 F3: the lexer mangled text containing '{').
func TestRemoteTimerInstall_LegacyTextKeptReadable(t *testing.T) {
	r, _ := timerStubRunner(func([]string) ([]byte, error) {
		return []byte("usage: timer {create|move} \"C:\\build\\run\"\x1b[2J\nsecond line\n"), nil
	})
	inst, err := r.InstallUpdateTimer(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if want := "usage: timer {create|move} \"C:\\build\\run\""; inst.Output != want {
		t.Fatalf("legacy output = %q, want %q", inst.Output, want)
	}
}

// Review r1 F2: tmux capture-pane -e emits OSC 8 hyperlinks; a pane preview
// keeps SGR colours only and drops every other sequence whole, so neither
// the link target nor "]8;;" junk is shown. The link text stays.
func TestFetchSessionPane_KeepsColoursDropsOSC8AndOtherSequencesWhole(t *testing.T) {
	content := "\x1b]8;;file:///tmp/x\x1b\\link\x1b]8;;\x1b\\ \x1b[31mred\x1b[0m\x1b]52;c;cHduZWQ=\a\x1b[2J\nnext"
	payload, _ := json.Marshal(map[string]string{"content": content})
	r := &SSHRunner{Host: "u@remote", lastStderr: &lastStderrBox{}, runFn: func(context.Context, ...string) ([]byte, error) {
		return payload, nil
	}}
	got, err := r.FetchSessionPane(context.Background(), "abc12345-1700000000")
	if err != nil {
		t.Fatal(err)
	}
	if want := "link \x1b[31mred\x1b[0m\nnext"; got != want {
		t.Fatalf("pane = %q, want %q", got, want)
	}
	out, err := r.FetchSessionOutput(context.Background(), "abc12345-1700000000")
	if err != nil {
		t.Fatal(err)
	}
	if want := "link red\nnext"; out != want {
		t.Fatalf("session output = %q, want %q", out, want)
	}
}

// The pushed pane event (channel path) gets the same treatment, and one
// naming a malformed session is refused.
func TestRemoteChannel_PanePushIsCleanedAndMalformedSessionRefused(t *testing.T) {
	agent := newFakeAgent(t, true, false)
	ch, events := newTestChannel(agent.dial)
	ch.ensureConnected()
	agent.pushPane("abc\x1b[2J", "evil", "")
	agent.pushPane("s1", "\x1b]8;;file:///tmp/x\x1b\\link\x1b]8;;\x1b\\ \x1b[31mred", "boom\x1b]52;c;cHduZWQ=\a")
	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev := <-events:
			if ev.Pane == nil {
				continue
			}
			if ev.Pane.Session != "s1" {
				t.Fatalf("pane event for malformed session %q was delivered", ev.Pane.Session)
			}
			if ev.Pane.Content != "link \x1b[31mred" || ev.Pane.Err != "boom" {
				t.Fatalf("pane event = %+v, want content %q and err %q", *ev.Pane, "link \x1b[31mred", "boom")
			}
			return
		case <-deadline:
			t.Fatal("no pane event")
		}
	}
}

// Review r1 F3: an ID whose only bad characters are controls or invisible
// characters was cleaned into a valid ID and accepted. It must be refused.
func TestRemoteSessionIDs_RefusedNotRewritten(t *testing.T) {
	answer := func(body string) *SSHRunner {
		return &SSHRunner{Host: "u@remote", lastStderr: &lastStderrBox{}, runFn: func(context.Context, ...string) ([]byte, error) {
			return []byte(body), nil
		}}
	}
	for _, bad := range []string{"abc12345-1700000000\\u0007", "abc\\u200b", "abc\\u001b[2J", "abc\\u202e", "abc def"} {
		if id, err := answer(`{"new_id":"`+bad+`"}`).ForkSession(context.Background(), "src"); err == nil {
			t.Errorf("ForkSession accepted %q as %q", bad, id)
		}
		if info, err := answer(`{"id":"`+bad+`","title":"t"}`).ResolveSession(context.Background(), "abc"); err == nil {
			t.Errorf("ResolveSession accepted %q as %q", bad, info.ID)
		}
		rows, err := parseRemoteSessions([]byte(`[{"id":"` + bad + `","title":"bad"},{"id":"good-1","title":"ok"}]`))
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].ID != "good-1" {
			t.Errorf("listing with id %q: rows = %+v, want only good-1", bad, rows)
		}
		rows, _ = parseRemoteSessions([]byte(`[{"id":"good-2","parent_session_id":"` + bad + `"}]`))
		if len(rows) != 0 {
			t.Errorf("row with parent id %q was kept: %+v", bad, rows)
		}
	}
	if info, err := answer(`{"id":"abc12345-1700000000","title":"t\u001b]52;c;eA==\u0007itle"}`).ResolveSession(context.Background(), "abc"); err != nil || info.ID != "abc12345-1700000000" || info.Title != "title" {
		t.Fatalf("a well-formed answer: %+v, %v", info, err)
	}
}

// Every printable field of a listed row is cleaned after the decode, not
// only title and group.
func TestParseRemoteSessions_CleansEveryPrintableField(t *testing.T) {
	esc := `\u001b]52;c;cHduZWQ=\u0007\u001b[2J`
	body := `[{"id":"abc12345-1700000000","title":"t` + esc + `","group":"g` + esc + `","tool":"claude` + esc + `","status":"running` + esc + `","path":"/p` + esc + `","command":"c` + esc + `","account":"a` + esc + `","substate":"s` + esc + `","substate_detail":"d` + esc + `","conductor_name":"n` + esc + `","created_at":"x` + esc + `","viewers":[{"name":"v` + esc + `","tty":"/dev/pts/1` + esc + `","user":"u` + esc + `"}]}]`
	rows, err := parseRemoteSessions([]byte(body))
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows = %+v, err %v", rows, err)
	}
	r := rows[0]
	fields := []string{r.Title, r.Group, r.Tool, r.Status, r.Path, r.Command, r.Account, r.Substate, r.SubstateDetail, r.ConductorName, r.CreatedAt}
	for _, v := range *r.Viewers {
		fields = append(fields, v.Name, v.TTY, v.User)
	}
	for _, f := range fields {
		if hasControl(f) || strings.Contains(f, "[2J") || strings.Contains(f, "]52") {
			t.Errorf("field %q keeps a control or the body of a sequence", f)
		}
	}
	if r.Tool != "claude" || r.Status != "running" {
		t.Errorf("tool %q status %q", r.Tool, r.Status)
	}
}

// Review r1 F4: the sync path (FetchSessions = SyncSessions) skipped ID
// validation and cleaned only title and group.
func TestRemoteSync_RowsPassTheSameGate(t *testing.T) {
	f := newFakeSyncRemote(t)
	bad := fakeSyncRow("abc[2J;x y", 1, "idle", false)
	good := fakeSyncRow("abc12345-1700000000", 2, "running\x1b[2J", false)
	good.Title = "t\x1b]52;c;cHduZWQ=\aitle"
	good.Tool = "claude\x1b]8;;x\x1b\\"
	f.set(bad, good)
	r := newSyncTestRunner("", f)
	res := mustSync(t, r, RemoteSyncScopeAll)
	if got := syncIDs(res.Sessions); len(got) != 1 || got[0] != "abc12345-1700000000" {
		t.Fatalf("synced ids = %q, want only the well-formed one", got)
	}
	s := res.Sessions[0]
	if s.Title != "title" || s.Status != "running" || s.Tool != "claude" {
		t.Fatalf("synced row not cleaned: %+v", s)
	}
}

// Review r1 F4 (second half): rows loaded from a sync state file saved by an
// older build were never re-checked.
func TestRemoteSync_SavedStateRowsAreCheckedOnLoad(t *testing.T) {
	ident := remoteSyncIdentity{name: "box", host: "u@box", profile: "default", path: "agent-deck", scope: RemoteSyncScopeAll}
	file := filepath.Join(t.TempDir(), "box-all.json")
	bad := fakeSyncRow("abc\u200b", 1, "idle", false)
	good := fakeSyncRow("good-1", 2, "idle", false)
	good.Title = "t\x1b[2Jitle\u202e"
	st := remoteSyncState{V: remoteSyncStateVersion, Name: ident.name, Host: ident.host, Profile: ident.profile, Path: ident.path, Scope: ident.scope,
		Epoch: "e", Cursor: "e.1", Rows: []RemoteSyncRow{bad, good}}
	data, _ := json.Marshal(st)
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	slot := &remoteSyncSlot{sem: make(chan struct{}, 1), file: file}
	if err := slot.acquire(context.Background(), ident); err != nil {
		t.Fatal(err)
	}
	defer slot.release()
	if _, ok := slot.rows["abc\u200b"]; ok || len(slot.rows) != 1 {
		t.Fatalf("saved rows = %v, want only good-1", slot.rows)
	}
	if got := slot.rows["good-1"].Title; got != "title" {
		t.Fatalf("saved title = %q, want it cleaned on load", got)
	}
}

// The saved remote version cache (remote list, the TUI header) is cleaned
// on load: an older build stored what the remote said.
func TestRemoteVersionCache_CleanedOnLoad(t *testing.T) {
	path, err := remoteVersionCachePath()
	if err != nil {
		t.Skip(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	prev, _ := os.ReadFile(path)
	t.Cleanup(func() {
		if prev != nil {
			_ = os.WriteFile(path, prev, 0o600)
		} else {
			_ = os.Remove(path)
		}
	})
	body := `{"remotes":{"box":{"version":"1.2.3\u001b]52;c;eA==\u0007","found":true,"timer":{"kind":"systemd\u001b[2J","installed":true}}},"polls":{"box":{"last_poll_error":"boom\u001b[2J\nline"}}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cache := loadRemoteVersionCache()
	got := cache.Remotes["box"]
	if got.Version != "1.2.3" || got.Timer == nil || got.Timer.Kind != "systemd" {
		t.Fatalf("cached state = %+v (timer %+v), want cleaned", got, got.Timer)
	}
	if e := cache.Polls["box"].LastPollError; e != "boom\nline" {
		t.Fatalf("poll error = %q", e)
	}
}

// RS3-ERR: remote stderr/stdout wrapped into an error drops whole escape
// sequences and keeps its lines readable. A fake ssh on PATH plays the
// remote.
func TestRemoteErrors_PlainTextDetailIsClean(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\nprintf 'boom\\033]52;c;cHduZWQ=\\007\\033[2J\\nC:\\\\build {create|move}\\tx\\n' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	r := NewSSHRunner("", RemoteConfig{Host: "user@example.invalid"})
	want := "boom\nC:\\build {create|move}\tx"
	checks := map[string]func() error{
		"run": func() error { _, err := r.run(context.Background(), "session", "stop", "x"); return err },
		"remoteExec": func() error {
			_, err := r.remoteExec(context.Background(), "true", nil)
			return err
		},
		"DetectPlatform": func() error { _, _, err := r.DetectPlatform(context.Background()); return err },
	}
	for name, call := range checks {
		err := call()
		if err == nil {
			t.Fatalf("%s: no error", name)
		}
		if hasControl(err.Error()) || strings.Contains(err.Error(), "]52") {
			t.Errorf("%s: error keeps remote controls: %q", name, err.Error())
		}
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %q lost the readable text %q", name, err.Error(), want)
		}
	}
}

// Names the controller passes back to the remote (accounts, MCPs, groups)
// are refused when they carry controls, not rewritten.
func TestRemoteNames_WithControlsAreRefused(t *testing.T) {
	names, err := parseRemoteAccountNames([]byte(`[{"name":"work"},{"name":"wo\u200brk"},{"name":"x\u001b[2J"}]`))
	if err != nil || len(names) != 1 || names[0] != "work" {
		t.Fatalf("accounts = %q, %v", names, err)
	}
	if got := parseRemoteMCPNames([]byte("fs\nf\x1b[2Js\n")); len(got) != 1 || got[0] != "fs" {
		t.Fatalf("mcps = %q", got)
	}
	var parsed groupListJSON
	_ = json.Unmarshal([]byte(`{"groups":[{"path":"work"},{"path":"wo\u001b]52;c;eA==\u0007rk"}]}`), &parsed)
	if got := parseGroupListPaths(parsed); len(got) != 1 || got[0] != "work" {
		t.Fatalf("groups = %q", got)
	}
}

// Review claude-r1 F2: `remote drain` prints pulled records (child id,
// profile, kind, done status, tier, trigger, text), and only title and
// statuses were cleaned. Every display field is cleaned now, and a record
// whose child ID is malformed is refused.
func TestRemoteRecords_EveryPrintedFieldCleanedAndMalformedIDRefused(t *testing.T) {
	raw := `[{"child_session_id":"c\u001b]52;c;cHduZWQ=\u0007","child_title":"bad id"},` +
		`{"child_session_id":"abc12345-1700000000","child_title":"t\u001b[2J","profile":"p\u001b[2J","kind":"done\u001b]0;t\u0007","done_status":"s\u001b[5n","tier":"t\u001b[?1049h","trigger":"g\u009b2J","source_remote":"r‮","target_kind":"reply\u001bc","done_summary":"sum\u001b[2J\nline","text":"line\u001b]52;c;cHduZWQ=\u0007\nnext"}]`
	r := &SSHRunner{Host: "u@remote", lastStderr: &lastStderrBox{}, runFn: func(context.Context, ...string) ([]byte, error) {
		return []byte(raw), nil
	}}
	records, err := r.FetchPendingRecords(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].ChildSessionID != "abc12345-1700000000" {
		t.Fatalf("records = %+v, want only the well-formed one", records)
	}
	e := records[0]
	for _, f := range []string{e.ChildTitle, e.Profile, e.Kind, e.DoneStatus, e.Tier, e.Trigger, e.SourceRemote, e.TargetKind, e.DoneSummary, e.Text} {
		if hasControl(f) || strings.Contains(f, "]52") || strings.Contains(f, "[2J") {
			t.Errorf("record field %q keeps a control or a sequence body", f)
		}
	}
	if e.Text != "line\nnext" || e.DoneSummary != "sum\nline" {
		t.Errorf("text %q summary %q: lines must stay", e.Text, e.DoneSummary)
	}
}
