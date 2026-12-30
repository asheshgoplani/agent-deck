package triggers

import (
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// A heartbeat-style script passes its profile and target through shell
// variables and tags itself with --source heartbeat:<name>. The scan must
// resolve both variables and key the row on the --source, so the scanned
// unit and the sends it tags are one row (review of #2738, M1).
func TestScanResolvesProfileVarAndMergesOnSource(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "heartbeat.sh")
	writeFile(t, script, `#!/bin/bash
# Heartbeat for conductor: ops (profile: work)
SESSION="conductor-ops"
PROFILE="work"
if ! agent-deck -p "$PROFILE" conductor status "ops" --json 2>/dev/null | grep -q heartbeat; then exit 0; fi
if SEND_ERROR=$(agent-deck -p "$PROFILE" session send "$SESSION" "$MSG" --no-wait -q --source "heartbeat:ops" 2>&1); then
  exit 0
fi
`)
	sys := filepath.Join(dir, "systemd")
	writeFile(t, filepath.Join(sys, "agent-deck-conductor-heartbeat-ops.service"), "[Service]\nExecStart=/bin/bash "+script+"\n")
	writeFile(t, filepath.Join(sys, "agent-deck-conductor-heartbeat-ops.timer"), "[Timer]\nOnUnitActiveSec=15min\n")

	found := Scan(ScanDirs{SystemdUser: sys})
	if len(found) != 1 {
		t.Fatalf("found %d units, want 1: %+v", len(found), found)
	}
	f := found[0]
	if f.TargetProfile != "work" || f.Target != "conductor-ops" {
		t.Fatalf("target = %q profile = %q, want conductor-ops in work", f.Target, f.TargetProfile)
	}
	if f.ID() != "heartbeat:ops" || f.TriggerKind() != KindHeartbeat || f.Name() != "ops" {
		t.Fatalf("id/kind/name = %s/%s/%s, want heartbeat:ops/heartbeat/ops", f.ID(), f.TriggerKind(), f.Name())
	}
	tagged := Resolve("heartbeat:ops", "", Env{Getenv: func(string) string { return "" }})
	if tagged.ID() != f.ID() {
		t.Fatalf("a tagged heartbeat send keys %s, the scanned unit %s: two rows", tagged.ID(), f.ID())
	}

	db := openDB(t)
	if err := ApplyScan(db, "", "box", found); err != nil {
		t.Fatal(err)
	}
	views, err := Load(db, NewResolver([]ProfileSessions{{Profile: "work", Sessions: []Resolved{{SessionID: "aaaaaaaa-1", Title: "conductor-ops"}}}}), "box", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 || views[0].Health == HealthDeadTarget || !views[0].Runnable {
		t.Fatalf("heartbeat row: %+v", views)
	}
	if cmd, err := RunCommand(views[0], 501); err != nil || strings.Join(cmd, " ") != "systemctl --user start agent-deck-conductor-heartbeat-ops.service" {
		t.Fatalf("run = %v %v", cmd, err)
	}
}

// A dynamic value the script cannot resolve stays unknown, never literal.
func TestScanUnresolvableProfileIsUnknown(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "x.service"), "[Service]\nExecStart=/usr/bin/agent-deck -p \"$(cat /etc/p)\" session send ops hi\n")
	found := Scan(ScanDirs{SystemdUser: dir})
	if len(found) != 1 || found[0].TargetProfile != "" || found[0].Target != "ops" {
		t.Fatalf("profile = %+v", found)
	}
}

// Another app's plist with a weekday out of range must not crash the scan
// (review of #2738, M2), and one bad file never hides the others.
func TestScanBadWeekdayDoesNotPanic(t *testing.T) {
	dir := t.TempDir()
	plist := func(label string, weekday string) string {
		return `<?xml version="1.0"?><plist version="1.0"><dict>
<key>Label</key><string>` + label + `</string>
<key>ProgramArguments</key><array><string>/usr/local/bin/agent-deck</string><string>session</string><string>send</string><string>ops</string><string>tick</string></array>
<key>StartCalendarInterval</key><dict><key>Weekday</key><integer>` + weekday + `</integer><key>Hour</key><integer>9</integer><key>Minute</key><integer>0</integer></dict>
</dict></plist>`
	}
	writeFile(t, filepath.Join(dir, "a.plist"), plist("a", "-1"))
	writeFile(t, filepath.Join(dir, "b.plist"), plist("b", "7"))
	found := Scan(ScanDirs{LaunchAgents: dir})
	if len(found) != 2 {
		t.Fatalf("found %+v", found)
	}
	if found[0].Schedule != "weekly Sat 09:00" || found[1].Schedule != "weekly Sun 09:00" {
		t.Fatalf("schedules = %q, %q", found[0].Schedule, found[1].Schedule)
	}
}

// A FIFO named like a unit must not hang the scan (review nit).
func TestScanSkipsFIFO(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe.service"), 0o644); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	writeFile(t, filepath.Join(dir, "ok.service"), "[Service]\nExecStart=/usr/bin/agent-deck session send ops hi\n")
	done := make(chan []Found, 1)
	go func() { done <- Scan(ScanDirs{SystemdUser: dir}) }()
	select {
	case found := <-done:
		if len(found) != 1 || found[0].Unit != "ok" {
			t.Fatalf("found %+v", found)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("scan hung on a FIFO")
	}
}

// agent-deck named only in a comment is not a trigger; %h is the home dir.
func TestScanIgnoresCommentsAndExpandsHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeFile(t, filepath.Join(home, "bin", "retro.sh"), "#!/bin/sh\n# uses agent-deck notes, never sends\necho hi\n")
	writeFile(t, filepath.Join(home, "bin", "poll.sh"), "#!/bin/sh\nagent-deck session send inbox \"new mail\"\n")
	sys := filepath.Join(home, ".config", "systemd", "user")
	writeFile(t, filepath.Join(sys, "retro.service"), "[Service]\nExecStart=/bin/sh %h/bin/retro.sh\n")
	writeFile(t, filepath.Join(sys, "poll.service"), "[Service]\nExecStart=/bin/sh %h/bin/poll.sh\n")
	found := Scan(ScanDirs{SystemdUser: sys})
	if len(found) != 1 || found[0].Unit != "poll" || found[0].Target != "inbox" {
		t.Fatalf("found %+v", found)
	}
}

// A muted fire must not make a failing trigger look healthy (review 5).
func TestHealthIgnoresMutedFires(t *testing.T) {
	db := openDB(t)
	src := Source{Kind: "job", Name: "poller"}
	now := time.Now()
	for i, outcome := range []string{OutcomeFailed, OutcomeMuted} {
		if err := Record(db, "", "box", Fire{Source: src, Message: string(rune('a' + i)), Outcome: outcome}); err != nil {
			t.Fatal(err)
		}
	}
	views, err := Load(db, nil, "box", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 || views[0].Health != HealthFailing || views[0].LastOutcome != OutcomeMuted {
		t.Fatalf("health after failed+muted = %+v", views)
	}
}

// A job's mute holds whatever --source it passes (review minor).
func TestResolveKeepsUnitForNamedSource(t *testing.T) {
	env := Env{Getenv: func(k string) string {
		if k == "XPC_SERVICE_NAME" {
			return "com.example.poller"
		}
		return ""
	}}
	src := Resolve("channel:custom", "", env)
	if src.ID() != "channel:custom" || src.UnitID() != "launchd:com.example.poller" {
		t.Fatalf("id %s unit %s", src.ID(), src.UnitID())
	}
	bare := Resolve("poller", "", env)
	if bare.ID() != "launchd:com.example.poller" || bare.UnitID() != bare.ID() {
		t.Fatalf("bare id %s unit %s", bare.ID(), bare.UnitID())
	}
}

func openDB(t *testing.T) *statedb.StateDB {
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

// Units that only run agent-deck for something other than waking a session
// (update, notes), or only name it in a path, are not triggers.
func TestScanSkipsNonWakingAgentDeckUnits(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "agent-deck-autoupdate.service"), "[Service]\nExecStart=/usr/local/bin/agent-deck update --yes\n")
	writeFile(t, filepath.Join(dir, "retro.service"), "[Service]\nExecStart=/usr/bin/python3 /home/u/.agent-deck/retro/run.py --out /home/u/agent-deck-notes\n")
	writeFile(t, filepath.Join(dir, "wake.service"), "[Service]\nExecStart=/usr/local/bin/agent-deck session start ops\n")
	found := Scan(ScanDirs{SystemdUser: dir})
	if len(found) != 1 || found[0].Unit != "wake" || found[0].Verb != "start" {
		t.Fatalf("found %+v", found)
	}
}

func TestScanSystemdExecStartResetAndLinePrefixes(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "wake.sh")
	writeFile(t, script, "#!/bin/sh\nagent-deck session send ops \"tick\"\n")
	sys := filepath.Join(dir, "systemd")
	// Standard systemd drop-in/reset pattern: empty ExecStart= followed by a
	// prefixed command on the next ExecStart= line.
	writeFile(t, filepath.Join(sys, "reset-wake.service"),
		"[Service]\nExecStart=\nExecStart=-"+script+"\n")

	found := Scan(ScanDirs{SystemdUser: sys})
	if len(found) != 1 || found[0].Unit != "reset-wake" || found[0].Verb != "send" || found[0].Target != "ops" {
		t.Fatalf("found %+v, want reset-wake targeting ops", found)
	}
}

func TestScanLaunchdProgramArgumentsWithSpaces(t *testing.T) {
	dir := t.TempDir()
	launchDir := filepath.Join(dir, "LaunchAgents")

	// 1. Direct agent-deck call with spaces in profile, target title, and source.
	directPlist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>com.example.spaced-target</string>
<key>ProgramArguments</key><array>
  <string>/usr/local/bin/agent-deck</string>
  <string>-p</string>
  <string>my work</string>
  <string>session</string>
  <string>send</string>
  <string>my project</string>
  <string>hello world</string>
  <string>--source</string>
  <string>heartbeat:my ops</string>
</array>
</dict></plist>`
	writeFile(t, filepath.Join(launchDir, "com.example.spaced-target.plist"), directPlist)

	// 2. Wrapper script living in a directory with spaces.
	script := filepath.Join(dir, "My Scripts", "wake.sh")
	writeFile(t, script, "#!/bin/bash\nagent-deck session send \"inbox triage\" \"ping\"\n")
	scriptPlist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>com.example.spaced-script</string>
<key>ProgramArguments</key><array>
  <string>/bin/bash</string>
  <string>` + script + `</string>
</array>
</dict></plist>`
	writeFile(t, filepath.Join(launchDir, "com.example.spaced-script.plist"), scriptPlist)

	// 3. Shell -c inline command must keep its bare target intact.
	shPlist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>com.example.sh-c</string>
<key>ProgramArguments</key><array>
  <string>/bin/sh</string>
  <string>-c</string>
  <string>agent-deck session restart ops</string>
</array>
</dict></plist>`
	writeFile(t, filepath.Join(launchDir, "com.example.sh-c.plist"), shPlist)

	found := Scan(ScanDirs{LaunchAgents: launchDir})
	byUnit := map[string]Found{}
	for _, f := range found {
		byUnit[f.Unit] = f
	}
	direct, ok := byUnit["com.example.spaced-target"]
	if !ok {
		t.Fatalf("spaced-target plist not discovered: %+v", found)
	}
	if direct.TargetProfile != "my work" || direct.Target != "my project" || direct.Source != "heartbeat:my ops" {
		t.Fatalf("spaced-target = %+v, want profile='my work' target='my project' source='heartbeat:my ops'", direct)
	}
	wrapped, ok := byUnit["com.example.spaced-script"]
	if !ok {
		t.Fatalf("spaced-script plist not discovered: %+v", found)
	}
	if wrapped.Verb != "send" || wrapped.Target != "inbox triage" {
		t.Fatalf("spaced-script = %+v, want verb=send target='inbox triage'", wrapped)
	}
	shCmd, ok := byUnit["com.example.sh-c"]
	if !ok {
		t.Fatalf("sh-c plist not discovered: %+v", found)
	}
	if shCmd.Verb != "restart" || shCmd.Target != "ops" {
		t.Fatalf("sh-c = %+v, want verb=restart target=ops", shCmd)
	}
}

func TestScanReviewFindingsR1ToR5(t *testing.T) {
	t.Run("R1_launchd_apostrophe_script_with_following_arg", func(t *testing.T) {
		dir := t.TempDir()
		script := filepath.Join(dir, "alice's-wake.sh")
		writeFile(t, script, "#!/bin/bash\nagent-deck session send ops \"tick\"\n")
		launchDir := filepath.Join(dir, "LaunchAgents")
		plist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>com.example.apostrophe</string>
<key>ProgramArguments</key><array>
  <string>/bin/bash</string>
  <string>` + script + `</string>
  <string>--flag</string>
</array>
</dict></plist>`
		writeFile(t, filepath.Join(launchDir, "com.example.apostrophe.plist"), plist)

		found := Scan(ScanDirs{LaunchAgents: launchDir})
		if len(found) != 1 || found[0].Verb != "send" || found[0].Target != "ops" {
			t.Fatalf("found %+v, want com.example.apostrophe sending to ops", found)
		}
	})

	t.Run("R2_systemd_oneshot_prep_then_wake_wrapper", func(t *testing.T) {
		dir := t.TempDir()
		stale := filepath.Join(dir, "stale.sh")
		prep := filepath.Join(dir, "prep.sh")
		wake := filepath.Join(dir, "wake.sh")
		writeFile(t, stale, "#!/bin/sh\nagent-deck session send old-target \"stale\"\n")
		writeFile(t, prep, "#!/bin/sh\necho preparing environment\n")
		writeFile(t, wake, "#!/bin/sh\nagent-deck session send ops \"ready\"\n")
		sys := filepath.Join(dir, "systemd")
		unit := "[Service]\nType=oneshot\nExecStart=/bin/sh " + stale + "\nExecStart=\nExecStart=/bin/sh " + prep + "\nExecStart=/bin/sh " + wake + "\n"
		writeFile(t, filepath.Join(sys, "oneshot-wake.service"), unit)

		found := Scan(ScanDirs{SystemdUser: sys})
		if len(found) != 1 || found[0].Verb != "send" || found[0].Target != "ops" {
			t.Fatalf("found %+v, want oneshot-wake targeting ops", found)
		}
	})

	t.Run("R3_systemd_at_prefix_strips_explicit_argv0", func(t *testing.T) {
		dir := t.TempDir()
		sys := filepath.Join(dir, "systemd")
		writeFile(t, filepath.Join(sys, "at-direct.service"),
			"[Service]\nExecStart=@/usr/local/bin/agent-deck custom-argv0 session send ops hi\n")
		writeFile(t, filepath.Join(sys, "at-quoted-argv0.service"),
			"[Service]\nExecStart=-@/usr/local/bin/agent-deck \"custom argv0\" -p work session send \"my target\" hi\n")

		found := Scan(ScanDirs{SystemdUser: sys})
		byUnit := map[string]Found{}
		for _, f := range found {
			byUnit[f.Unit] = f
		}
		if f, ok := byUnit["at-direct"]; !ok || f.Verb != "send" || f.Target != "ops" {
			t.Fatalf("at-direct = %+v (found=%+v), want send ops", f, found)
		}
		if f, ok := byUnit["at-quoted-argv0"]; !ok || f.Verb != "send" || f.TargetProfile != "work" || f.Target != "my target" {
			t.Fatalf("at-quoted-argv0 = %+v (found=%+v), want work/my target", f, found)
		}
	})

	t.Run("R4_launchd_title_with_spaces_and_both_quote_types", func(t *testing.T) {
		dir := t.TempDir()
		launchDir := filepath.Join(dir, "LaunchAgents")
		wantTarget := `ops "team" 'alpha'`
		wantProfile := `work "a" 'b'`
		plist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>com.example.both-quotes</string>
<key>ProgramArguments</key><array>
  <string>/usr/local/bin/agent-deck</string>
  <string>-p</string>
  <string>work &quot;a&quot; &apos;b&apos;</string>
  <string>session</string>
  <string>send</string>
  <string>ops &quot;team&quot; &apos;alpha&apos;</string>
  <string>ping</string>
</array>
</dict></plist>`
		writeFile(t, filepath.Join(launchDir, "com.example.both-quotes.plist"), plist)

		found := Scan(ScanDirs{LaunchAgents: launchDir})
		if len(found) != 1 || found[0].Target != wantTarget || found[0].TargetProfile != wantProfile {
			t.Fatalf("found %+v, want target=%q profile=%q", found, wantTarget, wantProfile)
		}
	})

	t.Run("R5_launchd_preserves_leading_trailing_spaces_in_program_arguments", func(t *testing.T) {
		dir := t.TempDir()
		launchDir := filepath.Join(dir, "LaunchAgents")
		wantTarget := "  spaced target  "
		directPlist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>com.example.padded-target</string>
<key>ProgramArguments</key><array>
  <string>/usr/local/bin/agent-deck</string>
  <string>session</string>
  <string>send</string>
  <string>  spaced target  </string>
  <string>ping</string>
</array>
</dict></plist>`
		writeFile(t, filepath.Join(launchDir, "com.example.padded-target.plist"), directPlist)

		paddedScript := filepath.Join(dir, " wake.sh ")
		writeFile(t, paddedScript, "#!/bin/bash\nagent-deck session start ops\n")
		scriptPlist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>com.example.padded-script</string>
<key>ProgramArguments</key><array>
  <string>/bin/bash</string>
  <string>` + paddedScript + `</string>
</array>
</dict></plist>`
		writeFile(t, filepath.Join(launchDir, "com.example.padded-script.plist"), scriptPlist)

		found := Scan(ScanDirs{LaunchAgents: launchDir})
		byUnit := map[string]Found{}
		for _, f := range found {
			byUnit[f.Unit] = f
		}
		if f, ok := byUnit["com.example.padded-target"]; !ok || f.Target != wantTarget {
			t.Fatalf("padded-target = %+v, want target=%q", f, wantTarget)
		}
		if f, ok := byUnit["com.example.padded-script"]; !ok || f.Verb != "start" || f.Target != "ops" {
			t.Fatalf("padded-script = %+v, want start ops", f)
		}
	})
}

func TestScanReviewFindingsR6ToR8(t *testing.T) {
	t.Run("R6_launchd_single_dash_target", func(t *testing.T) {
		dir := t.TempDir()
		launchDir := filepath.Join(dir, "LaunchAgents")
		plist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>com.example.single-dash</string>
<key>ProgramArguments</key><array>
  <string>/usr/local/bin/agent-deck</string>
  <string>session</string>
  <string>send</string>
  <string>--no-wait</string>
  <string>-</string>
  <string>hello message</string>
</array>
</dict></plist>`
		writeFile(t, filepath.Join(launchDir, "com.example.single-dash.plist"), plist)

		found := Scan(ScanDirs{LaunchAgents: launchDir})
		if len(found) != 1 || found[0].Verb != "send" || found[0].Target != "-" || found[0].TargetBy != "title" {
			t.Fatalf("found %+v, want verb=send target=\"-\" by=title", found)
		}
	})

	t.Run("R7_launchd_and_systemd_value_options_before_target", func(t *testing.T) {
		dir := t.TempDir()
		launchDir := filepath.Join(dir, "LaunchAgents")
		sysDir := filepath.Join(dir, "systemd")

		sendPlist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>com.example.send-timeout</string>
<key>ProgramArguments</key><array>
  <string>/usr/local/bin/agent-deck</string>
  <string>session</string>
  <string>send</string>
  <string>--timeout</string>
  <string>30s</string>
  <string>--message-file</string>
  <string>-</string>
  <string>ops</string>
  <string>ping</string>
</array>
</dict></plist>`
		writeFile(t, filepath.Join(launchDir, "com.example.send-timeout.plist"), sendPlist)

		startPlist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>com.example.start-msg</string>
<key>ProgramArguments</key><array>
  <string>/usr/local/bin/agent-deck</string>
  <string>session</string>
  <string>start</string>
  <string>-m</string>
  <string>boot prompt</string>
  <string>ops-start</string>
</array>
</dict></plist>`
		writeFile(t, filepath.Join(launchDir, "com.example.start-msg.plist"), startPlist)

		restartPlist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>com.example.restart-env</string>
<key>ProgramArguments</key><array>
  <string>/usr/local/bin/agent-deck</string>
  <string>session</string>
  <string>restart</string>
  <string>--env</string>
  <string>FOO=bar</string>
  <string>ops-restart</string>
</array>
</dict></plist>`
		writeFile(t, filepath.Join(launchDir, "com.example.restart-env.plist"), restartPlist)

		writeFile(t, filepath.Join(sysDir, "send-timeout.service"),
			"[Service]\nExecStart=/usr/local/bin/agent-deck session send --timeout 30s ops-sys \"ping\"\n")

		found := Scan(ScanDirs{LaunchAgents: launchDir, SystemdUser: sysDir})
		byUnit := map[string]Found{}
		for _, f := range found {
			byUnit[f.Unit] = f
		}
		if f, ok := byUnit["com.example.send-timeout"]; !ok || f.Verb != "send" || f.Target != "ops" {
			t.Fatalf("send-timeout = %+v, want send ops", f)
		}
		if f, ok := byUnit["com.example.start-msg"]; !ok || f.Verb != "start" || f.Target != "ops-start" {
			t.Fatalf("start-msg = %+v, want start ops-start", f)
		}
		if f, ok := byUnit["com.example.restart-env"]; !ok || f.Verb != "restart" || f.Target != "ops-restart" {
			t.Fatalf("restart-env = %+v, want restart ops-restart", f)
		}
		if f, ok := byUnit["send-timeout"]; !ok || f.Verb != "send" || f.Target != "ops-sys" {
			t.Fatalf("systemd send-timeout = %+v, want send ops-sys", f)
		}
	})

	t.Run("R8_systemd_backslash_continuation_lines", func(t *testing.T) {
		dir := t.TempDir()
		sysDir := filepath.Join(dir, "systemd")

		writeFile(t, filepath.Join(sysDir, "continued.service"),
			"[Service]\nExecStart=/usr/local/bin/agent-deck \\\n  session send \\\n  ops \"hello\"\n")
		writeFile(t, filepath.Join(sysDir, "continued-comment.service"),
			"[Service]\n# comment ending in backslash \\\nExecStart=\\\n# inline comment inside continuation\n  /usr/local/bin/agent-deck -p work \\\n  session restart ops-comment\n")

		found := Scan(ScanDirs{SystemdUser: sysDir})
		byUnit := map[string]Found{}
		for _, f := range found {
			byUnit[f.Unit] = f
		}
		if f, ok := byUnit["continued"]; !ok || f.Verb != "send" || f.Target != "ops" {
			t.Fatalf("continued = %+v (found=%+v), want send ops", f, found)
		}
		if f, ok := byUnit["continued-comment"]; !ok || f.Verb != "restart" || f.TargetProfile != "work" || f.Target != "ops-comment" {
			t.Fatalf("continued-comment = %+v (found=%+v), want work restart ops-comment", f, found)
		}
	})
}

func TestScanReviewR9SystemdSessionOptions(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "send.service"),
		"[Service]\nExecStart=/usr/local/bin/agent-deck session send --timeout 30s ops-sys\n")
	found := Scan(ScanDirs{SystemdUser: dir})
	if len(found) != 1 || found[0].Verb != "send" || found[0].Target != "ops-sys" || found[0].TargetProfile != "" {
		t.Fatalf("found %+v, want send ops-sys", found)
	}
}

func TestScanRejectsSingleDashProfile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "send.service"),
		"[Service]\nExecStart=/usr/local/bin/agent-deck -profile work session send ops-b\n")
	if found := Scan(ScanDirs{SystemdUser: dir}); len(found) != 0 {
		t.Fatalf("global -profile does not dispatch session send: %+v", found)
	}
}

func TestScanRejectsSessionProfileFlags(t *testing.T) {
	// The CLI normalizes flags even after the target, then rejects them
	// because these session verbs have no profile flag.
	for _, args := range []string{
		"send -p work ops-b",
		"send ops-b -p work",
		"send --profile work ops-b ping",
		"send ops-b ping --profile=work",
		"start -p=work ops-b",
		"restart ops-b --profile work",
	} {
		t.Run(args, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "job.service"),
				"[Service]\nExecStart=/usr/bin/agent-deck session "+args+"\n")
			if found := Scan(ScanDirs{SystemdUser: dir}); len(found) != 0 {
				t.Fatalf("invalid session command produced a trigger: %+v", found)
			}
		})
	}
}

func TestScanLaunchParentDoesNotOverrideProfile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "child.plist"), `<plist><dict>
<key>Label</key><string>child</string>
<key>ProgramArguments</key><array>
<string>agent-deck</string><string>--profile=work</string><string>launch</string>
<string>.</string><string>-p</string><string>parent</string>
</array></dict></plist>`)
	found := Scan(ScanDirs{LaunchAgents: dir})
	if len(found) != 1 || found[0].Verb != "launch" || found[0].TargetProfile != "work" {
		t.Fatalf("found %+v, want launch in work", found)
	}
}

func TestScanUpgradePreservesMute(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nightly.plist")
	writeFile(t, path, `<plist><dict>
<key>Label</key><string>nightly</string>
<key>ProgramArguments</key><array>
<string>agent-deck</string><string>session</string><string>send</string>
<string>ops</string><string>ping</string>
<string>--source</string><string>heartbeat: night shift</string>
</array></dict></plist>`)

	// The old scanner joined the argument vector and read only "heartbeat:"
	// as the source, so the mute was stored under the launchd label.
	db := openDB(t)
	old := Found{Kind: KindLaunchd, Unit: "nightly", ConfigPath: path, Verb: "send", Target: "ops", TargetBy: "title"}
	if err := ApplyScan(db, "", "box", []Found{old}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	until := now.Add(time.Hour)
	if err := SetMute(db, "", old.ID(), until); err != nil {
		t.Fatal(err)
	}

	found := Scan(ScanDirs{LaunchAgents: dir})
	if len(found) != 1 || found[0].ID() != "heartbeat:night shift" {
		t.Fatalf("expected the complete source after upgrade, got %+v", found)
	}
	if err := ApplyScan(db, "", "box", found); err != nil {
		t.Fatal(err)
	}
	// Unit-id backstop stays active and the upgraded trigger shows its mute in lists.
	if got := MutedUntil(db, old.ID(), now); !got.Equal(until) {
		t.Fatalf("unit-id backstop after upgrade = %v, want %v", got, until)
	}
	if row, err := db.GetTrigger(found[0].ID()); err != nil || row == nil || !row.MutedUntil.Equal(until) {
		t.Fatalf("upgraded row = %+v (%v), want muted until %v", row, err, until)
	}
	if row, err := db.GetTrigger(old.ID()); err != nil || row == nil || row.ID != found[0].ID() || !row.MutedUntil.Equal(until) {
		t.Fatalf("unit-id lookup = %+v (%v), want live row %s muted until %v", row, err, found[0].ID(), until)
	}
	if rows, err := db.ListTriggers(); err != nil || len(rows) != 1 || rows[0].ID != found[0].ID() {
		t.Fatalf("ListTriggers() = %+v (%v), want only %s (no stale scan-only row)", rows, err, found[0].ID())
	}
	if err := SetMute(db, "", found[0].ID(), time.Time{}); err != nil {
		t.Fatal(err)
	}
	if got := MutedUntil(db, old.ID(), now); !got.IsZero() {
		t.Fatalf("unit-id backstop not cleared on unmute: %v", got)
	}
}

func TestScanAmbiguousSourceIsNotRunnable(t *testing.T) {
	db := openDB(t)
	a := Found{Kind: KindLaunchd, Unit: "a", Source: "heartbeat:ops"}
	b := Found{Kind: KindLaunchd, Unit: "b", Source: a.Source}
	scan := func(found ...Found) View {
		t.Helper()
		if err := ApplyScan(db, "", "box", found); err != nil {
			t.Fatal(err)
		}
		views, err := Load(db, nil, "box", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return viewByID(t, views, found[0].ID())
	}
	scan(a)
	for _, found := range [][]Found{{a, b}, {b, a}, {a, b, a}} {
		v := scan(found...)
		if cmd, err := RunCommand(v, 501); err == nil || v.Runnable {
			t.Errorf("shared source %s is runnable as %v", v.ID, cmd)
		}
	}
	if cmd, err := RunCommand(scan(a), 501); err != nil || strings.Join(cmd, " ") != "launchctl kickstart gui/501/a" {
		t.Fatalf("unique binding after rescan = %v, %v", cmd, err)
	}
}

func TestScanUnitIDCannotRunAnotherJob(t *testing.T) {
	db := openDB(t)
	b := Found{Kind: KindLaunchd, Unit: "B"}
	a := Found{Kind: KindLaunchd, Unit: "A", Source: "launchd: B"}
	for _, found := range [][]Found{{b}, {b, a}, {a}} {
		if err := ApplyScan(db, "", "box", found); err != nil {
			t.Fatal(err)
		}
		views, err := Load(db, nil, "box", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if len(views) != len(found) {
			t.Errorf("want one row per job, got %+v", views)
		}
		for _, job := range found {
			v := viewByID(t, views, "launchd:"+job.Unit)
			if cmd, err := RunCommand(v, 501); err != nil || strings.Join(cmd, " ") != "launchctl kickstart gui/501/"+job.Unit {
				t.Errorf("run %s = %v, %v", v.ID, cmd, err)
			}
		}
	}
}

func TestScanLaunchdEnvDoubleDashKeepsAssignments(t *testing.T) {
	for _, tc := range []struct{ name, args string }{
		{"assignment after --", "<string>--</string><string>MODE=prod</string>"},
		{"two assignments after --", "<string>-i</string><string>--</string><string>MODE=prod</string><string>LEVEL=2</string>"},
		{"no assignment", "<string>--</string>"},
		{"assignment without --", "<string>MODE=prod</string>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "com.example.env.plist"), `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>com.example.env</string>
<key>ProgramArguments</key><array><string>/usr/bin/env</string>`+tc.args+`<string>agent-deck</string><string>session</string><string>send</string><string>ops</string><string>ping</string></array>
</dict></plist>`)
			found := Scan(ScanDirs{LaunchAgents: dir})
			if len(found) != 1 || found[0].Verb != "send" || found[0].Target != "ops" {
				t.Fatalf("found %+v, want send ops", found)
			}
		})
	}
}

func TestScanSystemdQuotedOptions(t *testing.T) {
	for _, tc := range []struct{ args, target, profile, source string }{
		{`session send "--timeout" 30s ops-sys ping`, "ops-sys", "", ""},
		{`session send '--timeout' "30s" 'ops sys' ping`, "ops sys", "", ""},
		{`"-p" "my work" session send ops-sys ping`, "ops-sys", "my work", ""},
		{`"session" "send" "--source" "heartbeat:ops" ops-sys ping`, "ops-sys", "", "heartbeat:ops"},
		{`session send --source="heartbeat:my ops" ops-sys ping`, "ops-sys", "", "heartbeat:my ops"},
		// systemd removes one layer of quotes; the inner ones belong to the value.
		{`-p '"work"' session send --source '"heartbeat:x"' '"ops"' ping`, `"ops"`, `"work"`, `"heartbeat:x"`},
		{`session send "$TARGET" ping`, "", "", ""},
		{`session send "'ops'" ping`, `'ops'`, "", ""},
		{`session send "${VAR:-guessed}" ping`, "", "", ""},
		{`session send "--$FLAG" ops ping`, "", "", ""},
		{`session send --timeout=${T} ops-sys ping`, "ops-sys", "", ""},
		{`session send --message-file="$FILE" ops-sys`, "ops-sys", "", ""},
		{`session send "--source"="heartbeat:my ops" ops-sys ping`, "ops-sys", "", "heartbeat:my ops"},
		{`"-p"="my work" session send ops-sys ping`, "ops-sys", "my work", ""},
		{`session send --source=heartbeat:"my ops" ops-sys ping`, "ops-sys", "", "heartbeat:my ops"},
		{`session send --"timeout" 30s ops" sys" ping`, "ops sys", "", ""},
		{`session send "a \"b\" c" ping`, `a "b" c`, "", ""},
	} {
		t.Run(tc.args, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "send.service"), "[Service]\nExecStart=/usr/local/bin/agent-deck "+tc.args+"\n")
			found := Scan(ScanDirs{SystemdUser: dir})
			if len(found) != 1 || found[0].Verb != "send" || found[0].Target != tc.target ||
				found[0].TargetProfile != tc.profile || found[0].Source != tc.source {
				t.Fatalf("found %+v, want target=%q profile=%q source=%q", found, tc.target, tc.profile, tc.source)
			}
		})
	}
}

// launchd passes ProgramArguments literally: quote characters are part of the value.
func TestScanLaunchdKeepsLiteralQuotes(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "com.example.literal.plist"), `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>com.example.literal</string>
<key>ProgramArguments</key><array><string>/usr/local/bin/agent-deck</string><string>session</string><string>send</string><string>"--timeout"</string><string>30s</string></array>
</dict></plist>`)
	found := Scan(ScanDirs{LaunchAgents: dir})
	if len(found) != 1 || found[0].Target != `"--timeout"` {
		t.Fatalf("found %+v, want the literal quoted target", found)
	}
}

func TestUnwrapEnvArgs(t *testing.T) {
	deck := []string{"agent-deck", "session", "send", "ops"}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"split string", []string{"-S", "MODE=prod agent-deck session send ops"}, "agent-deck session send ops"},
		{"split string inline", []string{"--split-string=-i MODE=prod", "agent-deck", "session", "send", "ops"}, "agent-deck session send ops"},
		{"joined short options", []string{"-iS", "agent-deck session send ops"}, "agent-deck session send ops"},
		{"split string runs another program", append([]string{"-S", "MODE=prod /bin/echo"}, deck...), "/bin/echo agent-deck session send ops"},
		{"variable is unknown", append([]string{"-S", "${PROGRAM}"}, deck...), ""},
		{"variable in an assignment", append([]string{"-S", "DIR=${HOME}"}, deck...), "agent-deck session send ops"},
		{"variable in an argument is unknown", []string{"-S", "agent-deck session send ${TARGET}"}, ""},
		{"value options", append([]string{"-u", "A=B", "-C", "/tmp", "-P/bin"}, deck...), "agent-deck session send ops"},
		{"options end at an assignment", []string{"MODE=1", "-u", "agent-deck"}, "-u agent-deck"},
		{"missing value", []string{"-u"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := strings.Join(unwrapEnvArgs(append([]string{"/usr/bin/env"}, tc.args...)), " "); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestScanSystemdEnvWrapperQuotedOption(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "send.service"),
		"[Service]\nExecStart=/usr/bin/env MODE=prod agent-deck session send \"--timeout\" 30s ops ping\n")
	found := Scan(ScanDirs{SystemdUser: dir})
	if len(found) != 1 || found[0].Target != "ops" {
		t.Fatalf("found %+v, want ops", found)
	}
}

func TestDescribeArgsRejectsDoubleDashBeforeSubcommand(t *testing.T) {
	f := Found{Kind: KindLaunchd}
	if (&sourceScan{}).describeArgs(&f, []string{"agent-deck", "--", "session", "send", "ops"}) {
		t.Fatalf("the CLI does not dispatch after --: %+v", f)
	}
}

func TestScanSystemdEnvWithoutKnownCommand(t *testing.T) {
	for _, tc := range []struct {
		args string
		want int
	}{
		{`-S "${PROGRAM}" agent-deck session send ops ping`, 0},
		{`MODE=prod -- agent-deck session send ops ping`, 0},
		{`MODE=prod /bin/sh -c "agent-deck session send ops ping"`, 1},
		{`nice agent-deck session send ops ping`, 1},
	} {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "send.service"), "[Service]\nExecStart=/usr/bin/env "+tc.args+"\n")
		if found := Scan(ScanDirs{SystemdUser: dir}); len(found) != tc.want {
			t.Errorf("env %s: found %+v, want %d", tc.args, found, tc.want)
		}
	}
}

func TestScanLaunchdWrappedCommands(t *testing.T) {
	for _, tc := range []struct{ argv, verb, target string }{
		{"caffeinate|-i|agent-deck|session|send|ops|ping", "send", "ops"},
		{"nice|-n|5|agent-deck|session|send|ops|ping", "send", "ops"},
		{"/usr/bin/env|MODE=prod|/usr/bin/nice|-n|5|agent-deck|session|send|ops|ping", "send", "ops"},
		{"timeout|60|agent-deck|session|send|ops|ping", "send", "ops"},
		{"nohup|agent-deck|session|start|ops", "start", "ops"},
		{"ssh|box|agent-deck session send ops ping", "send", "ops"},
		{"fish|-c|agent-deck session send ops ping", "send", "ops"},
		{"/bin/bash|-eo|pipefail|-c|agent-deck session send ops ping", "send", "ops"},
		{"nice|-n|5|agent-deck|session|send|--timeout|30s|ops team|ping", "send", "ops team"},
		{"agent-deck|session|restart|--all", "restart", ""},
	} {
		t.Run(tc.argv, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "wrapped.plist"), `<plist><dict><key>Label</key><string>wrapped</string><key>ProgramArguments</key><array><string>`+strings.ReplaceAll(tc.argv, "|", "</string><string>")+`</string></array></dict></plist>`)
			found := Scan(ScanDirs{LaunchAgents: dir})
			if len(found) != 1 || found[0].Verb != tc.verb || found[0].Target != tc.target {
				t.Fatalf("found %+v, want %s %q", found, tc.verb, tc.target)
			}
		})
	}
}

func TestScanSystemdRestartAll(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "all.service"), "[Service]\nExecStart=agent-deck -p work session restart --all\n")
	found := Scan(ScanDirs{SystemdUser: dir})
	if len(found) != 1 || found[0].Verb != "restart" || found[0].Target != "" || found[0].TargetProfile != "work" {
		t.Fatalf("found %+v, want restart all in work", found)
	}
}

func TestScanLaunchdWrapperArgumentsAreNotCommands(t *testing.T) {
	for _, args := range [][]string{
		{"nice", "-n", "5", "echo", "agent-deck", "session", "send", "ops"},
		{"timeout", "60", "echo", "agent-deck", "session", "start", "ops"},
		{"nohup", "echo", "agent-deck", "session", "start", "ops"},
		{"caffeinate", "-i", "echo", "agent-deck", "session", "send", "ops"},
		{"echo", "agent-deck", "session", "send", "ops"},
		{"agent-deck", "session", "restart", "--all=false"},
		{"agent-deck", "session", "restart", "--env", "--all"},
		{"env", "MODE=prod", "--", "agent-deck", "session", "send", "ops"},
	} {
		f := Found{Kind: KindLaunchd}
		if (&sourceScan{}).describeArgs(&f, args) {
			t.Errorf("%q unexpectedly discovered as %+v", args, f)
		}
	}
}

func TestScanLaunchdWrapperChains(t *testing.T) {
	for _, prefix := range []string{
		"caffeinate -i sh -c", "nice -n 5 env MODE=ok bash -c", "arch -arm64", "flock -n lockfile", "sudo -u ops", "timeout -s TERM 60 nohup",
		"sh -c --", "bash +e -c", "bash -c -e", "bash -O extglob -c", "bash --rcfile config -c", "bash -co pipefail",
	} {
		args := strings.Fields(prefix)
		if strings.Contains(prefix, "-c") {
			args = append(args, "agent-deck session send ops ping")
		} else {
			args = append(args, "agent-deck", "session", "send", "ops", "ping")
		}
		f := Found{Kind: KindLaunchd}
		if !(&sourceScan{}).describeArgs(&f, args) || f.Target != "ops" || f.Verb != "send" {
			t.Errorf("%v: got %+v", args, f)
		}
	}
}

func TestScanWrapperNonCommands(t *testing.T) {
	for _, prefix := range []string{"ssh box echo", "arch -arm64 echo", "flock lockfile echo", "sudo -u ops echo", "nice -n 5 /bin/echo", "sh -c echo", "bash --rcfile agent-deck echo"} {
		f := Found{Kind: KindLaunchd}
		if (&sourceScan{}).describeArgs(&f, append(strings.Fields(prefix), "agent-deck", "session", "send", "ops")) {
			t.Errorf("%s unexpected %+v", prefix, f)
		}
	}
}

func TestScanSingleDashSource(t *testing.T) {
	for _, args := range [][]string{{"-source", "heartbeat:ops"}, {"-source=heartbeat:ops"}} {
		for _, kind := range []string{KindSystemd, KindLaunchd} {
			f := Found{Kind: kind}
			rest := append([]string{"session", "send"}, args...)
			if !describeAgentDeckArgs(&f, append(rest, "ops", "ping")) || f.Target != "ops" || f.ID() != "heartbeat:ops" {
				t.Errorf("%v got %+v", args, f)
			}
		}
	}
}

func TestScanSystemdExplicitArgvZeroQuotes(t *testing.T) {
	for _, zero := range []string{`"my \"test label\" arg"`, `my" test label"`, `my\ label`} {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "quoted.service"), "[Service]\nExecStart=@/bin/agent-deck "+zero+" session send --timeout 30s ops ping\n")
		found := Scan(ScanDirs{SystemdUser: dir})
		if len(found) != 1 || found[0].Target != "ops" {
			t.Errorf("%s got %+v", zero, found)
		}
	}
}

func TestScanLaunchdInterpreterScripts(t *testing.T) {
	script := filepath.Join(t.TempDir(), "wake job")
	writeFile(t, script, "agent-deck session send ops ping\n")
	for _, prefix := range []string{"python3 -u", "python3.12 -W ignore", "node", "ruby", "perl", "osascript", "direnv exec . python3 -u", "gtimeout 60 python3 -u", "time -p python3 -u"} {
		f := Found{Kind: KindLaunchd}
		if !(&sourceScan{}).describeArgs(&f, append(strings.Fields(prefix), script)) || f.Target != "ops" {
			t.Errorf("%s: %+v", prefix, f)
		}
	}
	for _, args := range [][]string{{"ssh", "box", "python3 -u '" + script + "'"}, {"python3", "-c", "pass", script}, {"echo", script}, {"node", "-e", "noop", script}} {
		f := Found{Kind: KindLaunchd}
		if (&sourceScan{}).describeArgs(&f, args) {
			t.Errorf("unexpected script read %q", args)
		}
	}
}

func TestScanSourceDispatch(t *testing.T) {
	for _, kind := range []string{KindSystemd, KindLaunchd} {
		for _, cmd := range []string{"-- session send ops --source heartbeat:ops", "session list --source heartbeat:ops", "skill list --source=heartbeat:ops", "orders tick -- --source orders", "update --source x"} {
			f := Found{Kind: kind}
			if (&sourceScan{}).describeArgs(&f, strings.Fields("agent-deck "+cmd)) {
				t.Errorf("%q: unexpected %+v", cmd, f)
			}
			if kind == KindSystemd && (&sourceScan{}).describe(&f, "agent-deck "+cmd) {
				t.Errorf("unit %q: unexpected %+v", cmd, f)
			}
		}
		f := Found{Kind: kind}
		if !(&sourceScan{}).describeArgs(&f, strings.Fields("agent-deck orders tick --all --source orders")) || f.Source != "orders" || f.Verb != "" {
			t.Errorf("orders: %+v", f)
		}
	}
}

func TestScanLaunchdShellOperands(t *testing.T) {
	for _, prefix := range [][]string{{"ssh", "box"}, {"flock", "lock", "-c"}} {
		for _, tc := range []struct{ command, target string }{
			{"cd /srv && agent-deck session send ops ping", "ops"},
			{"agent-deck -p $PROFILE session send $TARGET ping --source $SOURCE", ""},
			{"agent-deck session send `whoami` ping", ""},
		} {
			f := Found{Kind: KindLaunchd}
			if !(&sourceScan{}).describeArgs(&f, append(prefix, tc.command)) || f.Verb != "send" || f.Target != tc.target || f.Source != "" || f.TargetProfile != "" {
				t.Errorf("%s %q: %+v", prefix[0], tc.command, f)
			}
		}
	}
}

func TestScanShellCommandBoundary(t *testing.T) {
	for _, prefix := range [][]string{{"ssh", "box"}, {"flock", "lock", "-c"}} {
		for _, tc := range []struct{ cmd, target, source string }{
			{"agent-deck session send ops ping && logger -p user.info ok", "ops", ""},
			{"agent-deck session send ops ping --source heartbeat:ops || echo --source bad", "ops", "heartbeat:ops"},
			{"agent-deck session restart ops; echo --all", "ops", ""},
			{"cd /srv&&agent-deck session restart ops|logger -p user.info", "ops", ""},
			{"cd '/srv;x';agent-deck session send 'a;b && c' ping; echo --source bad", "a;b && c", ""},
			{"agent-deck session send a\\;b ping # --source bad", "a;b", ""},
			{"agent-deck session restart ops\necho --all", "ops", ""},
		} {
			f := Found{Kind: KindLaunchd}
			if !(&sourceScan{}).describeArgs(&f, append(prefix, tc.cmd)) || f.Target != tc.target || f.Source != tc.source {
				t.Errorf("%v %q: %+v", prefix, tc.cmd, f)
			}
		}
	}
}
func TestScanNoTargetWithSource(t *testing.T) {
	for _, verb := range []string{"send", "start", "restart"} {
		f := Found{Kind: KindLaunchd}
		if (&sourceScan{}).describeArgs(&f, []string{"agent-deck", "session", verb, "--source", "heartbeat:ops"}) {
			t.Errorf("%s unexpectedly matched %+v", verb, f)
		}
	}
}

// Common
// process wrappers, versioned script interpreters, semicolon-separated
// oneshot commands, and launchd caffeinate must keep being discovered.
func TestScanWrapperAndInterpreterRegressionGuards(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "wake.py")
	writeFile(t, script, "#!/usr/bin/env python3\nimport os\nos.system('agent-deck session send ops hi')\n")
	shScript := filepath.Join(dir, "wake.sh")
	writeFile(t, shScript, "#!/bin/sh\nagent-deck session send ops hi\n")

	systemdCases := []struct {
		name string
		body string
	}{
		// Process wrappers and interpreters.
		{"flock", "ExecStart=/usr/bin/flock -n /tmp/ops.lock /usr/local/bin/agent-deck session send ops ping\n"},
		{"systemd-inhibit", "ExecStart=/usr/bin/systemd-inhibit --why=wake /usr/local/bin/agent-deck session send ops ping\n"},
		{"stdbuf", "ExecStart=/usr/bin/stdbuf -oL /usr/local/bin/agent-deck session send ops ping\n"},
		{"setsid", "ExecStart=/usr/bin/setsid /usr/local/bin/agent-deck session send ops ping\n"},
		{"semicolon_oneshot", "Type=oneshot\nExecStart=/usr/bin/true ; /usr/local/bin/agent-deck session send ops ping\n"},
		{"timeout_joined_short", "ExecStart=/usr/bin/timeout -vk 5s 30s /usr/local/bin/agent-deck session send ops ping\n"},
		{"nice_negative", "ExecStart=/usr/bin/nice --10 /usr/local/bin/agent-deck session send ops ping\n"},
		// Additional launch forms.
		{"sudo", "ExecStart=/usr/bin/sudo -u me /usr/local/bin/agent-deck session send ops hi\n"},
		{"chrt", "ExecStart=/usr/bin/chrt -i 0 /usr/local/bin/agent-deck session send ops hi\n"},
		{"ionice_joined", "ExecStart=/usr/bin/ionice -tc3 /usr/local/bin/agent-deck session send ops hi\n"},
		{"python3.12_script", "ExecStart=/usr/bin/python3.12 " + script + "\n"},
		{"env_python3.11_script", "ExecStart=/usr/bin/env python3.11 " + script + "\n"},
		{"nodejs_script", "ExecStart=/usr/bin/nodejs " + shScript + "\n"},
		{"uv_run_script", "ExecStart=/usr/local/bin/uv run " + script + "\n"},
	}
	for _, tc := range systemdCases {
		t.Run("systemd_"+tc.name, func(t *testing.T) {
			sys := t.TempDir()
			writeFile(t, filepath.Join(sys, "job.service"), "[Service]\n"+tc.body)
			found := Scan(ScanDirs{SystemdUser: sys})
			if len(found) != 1 || found[0].Verb != "send" || found[0].Target != "ops" {
				t.Fatalf("missed real unit %s: got %+v", tc.name, found)
			}
		})
	}

	t.Run("launchd_caffeinate_script", func(t *testing.T) {
		launchDir := t.TempDir()
		plist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>com.example.caffeinate</string>
<key>ProgramArguments</key><array>
  <string>/usr/bin/caffeinate</string>
  <string>-s</string>
  <string>` + shScript + `</string>
</array></dict></plist>`
		writeFile(t, filepath.Join(launchDir, "com.example.caffeinate.plist"), plist)
		found := Scan(ScanDirs{LaunchAgents: launchDir})
		if len(found) != 1 || found[0].Verb != "send" || found[0].Target != "ops" {
			t.Fatalf("missed launchd caffeinate unit: got %+v", found)
		}
	})
}

func TestScanParityWith45fc169aAndNormalFiles(t *testing.T) {
	t.Run("reads script even when command names agent-deck", func(t *testing.T) {
		for _, tc := range []struct {
			name, exec, script, wantID, wantTarget string
		}{
			{
				name:   "script_with_agentdeck_arg",
				exec:   `/bin/sh H/wake.sh /usr/local/bin/agent-deck`,
				script: "#!/bin/sh\nagent-deck session send ops hi --source heartbeat:poll\n",
				wantID: "heartbeat:poll", wantTarget: "ops",
			},
			{
				name:   "script_direct_agentdeck_arg",
				exec:   `H/wake.sh --bin=/usr/local/bin/agent-deck`,
				script: "#!/bin/sh\nagent-deck session send ops hi --source heartbeat:poll\n",
				wantID: "heartbeat:poll", wantTarget: "ops",
			},
			{
				name:   "script_agentdeck_word",
				exec:   `H/wake.sh agent-deck`,
				script: "#!/bin/sh\nagent-deck session send ops hi --source heartbeat:poll\n",
				wantID: "heartbeat:poll", wantTarget: "ops",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				home := t.TempDir()
				writeFile(t, filepath.Join(home, "wake.sh"), tc.script)
				sys := filepath.Join(home, "u")
				writeFile(t, filepath.Join(sys, "poll.service"), "[Service]\nExecStart="+strings.ReplaceAll(tc.exec, "H/", home+"/")+"\n")
				found, status := ScanWithStatus(ScanDirs{SystemdUser: sys})
				if len(found) != 1 || found[0].ID() != tc.wantID || found[0].Target != tc.wantTarget {
					t.Fatalf("got %+v, want id=%q target=%q", found, tc.wantID, tc.wantTarget)
				}
				if len(status.Failed) != 0 {
					t.Fatalf("unexpected failures: %+v", status)
				}
			})
		}

		t.Run("launchd_sh_c_script_with_agentdeck_echo", func(t *testing.T) {
			home := t.TempDir()
			wake := filepath.Join(home, "wake.sh")
			writeFile(t, wake, "#!/bin/sh\nagent-deck session send ops hi --source heartbeat:poll\n")
			la := filepath.Join(home, "la")
			plist := `<plist version="1.0"><dict>
<key>Label</key><string>com.example.wake</string>
<key>ProgramArguments</key><array>
  <string>/bin/sh</string><string>-c</string><string>` + wake + ` &amp;&amp; echo done agent-deck</string>
</array></dict></plist>`
			writeFile(t, filepath.Join(la, "com.example.wake.plist"), plist)
			found, status := ScanWithStatus(ScanDirs{LaunchAgents: la})
			if len(found) != 1 || found[0].ID() != "heartbeat:poll" || found[0].Target != "ops" {
				t.Fatalf("got %+v, want heartbeat:poll ops", found)
			}
			if len(status.Failed) != 0 {
				t.Fatalf("unexpected failures: %+v", status)
			}
		})
	})

	t.Run("large script uses truncated read like 45fc169a", func(t *testing.T) {
		home := t.TempDir()
		writeFile(t, filepath.Join(home, "big.sh"), "#!/bin/sh\nagent-deck session send ops hi\n"+strings.Repeat("# x\n", 100000))
		sys := filepath.Join(home, "u")
		writeFile(t, filepath.Join(sys, "poll.service"), "[Service]\nExecStart=/bin/sh "+filepath.Join(home, "big.sh")+"\n")
		found, status := ScanWithStatus(ScanDirs{SystemdUser: sys})
		if len(found) != 1 || found[0].Target != "ops" {
			t.Fatalf("large script missed: %+v", found)
		}
		if len(status.Failed) != 0 {
			t.Fatalf("large script marked failed: %+v", status)
		}
	})

	t.Run("masked timer keeps service with empty schedule", func(t *testing.T) {
		sys := t.TempDir()
		writeFile(t, filepath.Join(sys, "poll.service"), "[Service]\nExecStart=/usr/bin/agent-deck session send ops hi\n")
		if err := syscall.Symlink("/dev/null", filepath.Join(sys, "poll.timer")); err != nil {
			t.Fatal(err)
		}
		found, status := ScanWithStatus(ScanDirs{SystemdUser: sys})
		if len(found) != 1 || found[0].Target != "ops" || found[0].Schedule != "" {
			t.Fatalf("masked timer dropped service: %+v", found)
		}
		if len(status.Failed) != 0 {
			t.Fatalf("masked timer marked failed: %+v", status)
		}
	})

	t.Run("normal files do not mark scan incomplete", func(t *testing.T) {
		home := t.TempDir()
		sys := filepath.Join(home, "u")
		la := filepath.Join(home, "la")
		writeFile(t, filepath.Join(sys, "poll.service"), "[Service]\nExecStart=/usr/bin/agent-deck session send ops hi\n")
		if err := syscall.Symlink("/dev/null", filepath.Join(sys, "masked.service")); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Symlink("/nonexistent/missing.service", filepath.Join(sys, "dangling.service")); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(home, "bin", "tool"), "\x00"+strings.Repeat("x", 400000))
		writeFile(t, filepath.Join(sys, "tool.service"), "[Service]\nExecStart="+filepath.Join(home, "bin", "tool")+" --serve\n")
		writeFile(t, filepath.Join(sys, "deleted-script.service"), "[Service]\nExecStart=/bin/sh "+filepath.Join(home, "gone.sh")+"\n")
		writeFile(t, filepath.Join(la, "com.other.app.plist"), "bplist00\xd1\x01\x02_\x10\x05Label")

		found, status := ScanWithStatus(ScanDirs{SystemdUser: sys, LaunchAgents: la})
		if len(found) != 1 || found[0].ID() != "systemd:poll" {
			t.Fatalf("found = %+v, want only systemd:poll", found)
		}
		if len(status.Failed) != 0 {
			t.Fatalf("normal files marked Failed: %+v", status.Failed)
		}
		db := openDB(t)
		if err := db.SetMeta(statedb.TriggerScanStampKey, "1"); err != nil {
			t.Fatal(err)
		}
		if err := ApplyScan(db, "", "box", found, status); err != nil {
			t.Fatal(err)
		}
		if ScanStale(db, time.Hour, time.Now()) {
			t.Fatalf("normal files kept scan incomplete (stamp did not advance)")
		}
	})
}
