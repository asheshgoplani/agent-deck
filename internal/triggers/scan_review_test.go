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
	if got := MutedUntil(db, found[0].ID(), now); !got.Equal(until) {
		t.Fatalf("mute after upgrade = %v, want %v", got, until)
	}
	if row, err := db.GetTrigger(old.ID()); err != nil || row != nil {
		t.Fatalf("stale scan-only row = %+v, %v", row, err)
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

func TestScanExtractsAgentDeckProfileEnv(t *testing.T) {
	t.Run("systemd Environment sets profile unless -p overrides", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "env-only.service"),
			"[Service]\nEnvironment=\"FOO=1\" \"AGENTDECK_PROFILE=work\"\nExecStart=/usr/local/bin/agent-deck session send ops hi\n")
		writeFile(t, filepath.Join(dir, "flag-wins.service"),
			"[Service]\nEnvironment=AGENTDECK_PROFILE=work\nExecStart=/usr/local/bin/agent-deck -p home session send ops hi\n")
		writeFile(t, filepath.Join(dir, "dynamic-flag-wins.service"),
			"[Service]\nEnvironment=AGENTDECK_PROFILE=work\nExecStart=/usr/local/bin/agent-deck -p \"$(cat /etc/p)\" session send ops hi\n")

		found := Scan(ScanDirs{SystemdUser: dir})
		byUnit := map[string]Found{}
		for _, f := range found {
			byUnit[f.Unit] = f
		}
		if f := byUnit["env-only"]; f.TargetProfile != "work" {
			t.Errorf("env-only profile = %q, want work", f.TargetProfile)
		}
		if f := byUnit["flag-wins"]; f.TargetProfile != "home" {
			t.Errorf("flag-wins profile = %q, want home", f.TargetProfile)
		}
		if f := byUnit["dynamic-flag-wins"]; f.TargetProfile != "" {
			t.Errorf("dynamic-flag-wins profile = %q, want empty", f.TargetProfile)
		}
	})

	t.Run("launchd EnvironmentVariables and env wrapper", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "envvars.plist"), `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>com.example.envvars</string>
<key>EnvironmentVariables</key><dict><key>AGENTDECK_PROFILE</key><string>work</string></dict>
<key>ProgramArguments</key><array><string>/usr/local/bin/agent-deck</string><string>session</string><string>send</string><string>ops</string><string>hi</string></array>
</dict></plist>`)
		writeFile(t, filepath.Join(dir, "envwrap.plist"), `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>com.example.envwrap</string>
<key>ProgramArguments</key><array><string>/usr/bin/env</string><string>AGENTDECK_PROFILE=work</string><string>agent-deck</string><string>session</string><string>send</string><string>ops</string><string>hi</string></array>
</dict></plist>`)
		writeFile(t, filepath.Join(dir, "envunset.plist"), `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>com.example.envunset</string>
<key>EnvironmentVariables</key><dict><key>AGENTDECK_PROFILE</key><string>work</string></dict>
<key>ProgramArguments</key><array><string>/usr/bin/env</string><string>-u</string><string>AGENTDECK_PROFILE</string><string>agent-deck</string><string>session</string><string>send</string><string>ops</string><string>hi</string></array>
</dict></plist>`)

		found := Scan(ScanDirs{LaunchAgents: dir})
		byUnit := map[string]Found{}
		for _, f := range found {
			byUnit[f.Unit] = f
		}
		if f := byUnit["com.example.envvars"]; f.TargetProfile != "work" {
			t.Errorf("envvars profile = %q, want work", f.TargetProfile)
		}
		if f := byUnit["com.example.envwrap"]; f.TargetProfile != "work" {
			t.Errorf("envwrap profile = %q, want work", f.TargetProfile)
		}
		if f := byUnit["com.example.envunset"]; f.TargetProfile != "" {
			t.Errorf("envunset profile = %q, want empty", f.TargetProfile)
		}
	})

	t.Run("script export and inline AGENTDECK_PROFILE", func(t *testing.T) {
		dir := t.TempDir()
		s1 := filepath.Join(dir, "export.sh")
		writeFile(t, s1, "#!/bin/sh\nexport AGENTDECK_PROFILE=work\nagent-deck session send ops hi\n")
		s2 := filepath.Join(dir, "inline.sh")
		writeFile(t, s2, "#!/bin/sh\nAGENTDECK_PROFILE=home agent-deck session send ops hi\n")
		sys := filepath.Join(dir, "systemd")
		writeFile(t, filepath.Join(sys, "s1.service"), "[Service]\nExecStart=/bin/sh "+s1+"\n")
		writeFile(t, filepath.Join(sys, "s2.service"), "[Service]\nExecStart=/bin/sh "+s2+"\n")

		found := Scan(ScanDirs{SystemdUser: sys})
		byUnit := map[string]Found{}
		for _, f := range found {
			byUnit[f.Unit] = f
		}
		if f := byUnit["s1"]; f.TargetProfile != "work" {
			t.Errorf("s1 profile = %q, want work", f.TargetProfile)
		}
		if f := byUnit["s2"]; f.TargetProfile != "home" {
			t.Errorf("s2 profile = %q, want home", f.TargetProfile)
		}
	})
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
			if got := strings.Join(unwrapEnvArgs(append([]string{"/usr/bin/env"}, tc.args...)).args, " "); got != tc.want {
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

func TestUnwrapEnvArgsProfile(t *testing.T) {
	for _, tc := range []struct {
		env     string
		profile string
		cleared bool
	}{
		{"env AGENTDECK_PROFILE=work agent-deck", "work", false},
		{"env -i AGENTDECK_PROFILE=work agent-deck", "work", false},
		{"env -S 'AGENTDECK_PROFILE=work agent-deck'", "work", false},
		{"env -S 'AGENTDECK_PROFILE=${P} agent-deck'", "", true},
		{"env - agent-deck", "", true},
		{"env -vi agent-deck", "", true},
		{"env -uAGENTDECK_PROFILE agent-deck", "", true},
		{"env -u OTHER agent-deck", "", false},
		{"env --unset=AGENTDECK_PROFILE agent-deck", "", true},
	} {
		got := unwrapEnvArgs(splitQuotedWords(tc.env))
		if len(got.args) != 1 || got.profile != tc.profile || got.cleared != tc.cleared {
			t.Errorf("%s: got %+v, want profile=%q cleared=%v", tc.env, got, tc.profile, tc.cleared)
		}
	}
}

func TestScanSystemdEnvWrapperProfile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "send.service"),
		"[Service]\nExecStart=/usr/bin/env AGENTDECK_PROFILE=work agent-deck session send ops ping\n")
	found := Scan(ScanDirs{SystemdUser: dir})
	if len(found) != 1 || found[0].TargetProfile != "work" {
		t.Fatalf("found %+v, want profile work", found)
	}
}

func TestScanSystemdEnvClearingAndWrapperProfile(t *testing.T) {
	dir := t.TempDir()
	wake := filepath.Join(dir, "wake.sh")
	writeFile(t, wake, "#!/bin/sh\nagent-deck session send ops ping\n")

	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{"env -i clears Environment", "Environment=AGENTDECK_PROFILE=work\nExecStart=/usr/bin/env -i /usr/local/bin/agent-deck session send ops ping\n", ""},
		{"env - clears Environment", "Environment=AGENTDECK_PROFILE=work\nExecStart=/usr/bin/env - /usr/local/bin/agent-deck session send ops ping\n", ""},
		{"env -u clears Environment", "Environment=AGENTDECK_PROFILE=work\nExecStart=/usr/bin/env -u AGENTDECK_PROFILE agent-deck session send ops ping\n", ""},
		{"env --unset= clears Environment", "Environment=AGENTDECK_PROFILE=work\nExecStart=/usr/bin/env --unset=AGENTDECK_PROFILE agent-deck session send ops ping\n", ""},
		{"env --unset clears Environment", "Environment=AGENTDECK_PROFILE=work\nExecStart=/usr/bin/env --unset AGENTDECK_PROFILE agent-deck session send ops ping\n", ""},
		{"env empty assign clears Environment", "Environment=AGENTDECK_PROFILE=work\nExecStart=/usr/bin/env AGENTDECK_PROFILE= agent-deck session send ops ping\n", ""},
		{"env -S dynamic assign clears Environment", "Environment=AGENTDECK_PROFILE=work\nExecStart=/usr/bin/env -S 'AGENTDECK_PROFILE=${P} /usr/local/bin/agent-deck session send ops ping'\n", ""},
		{"env -S -u clears Environment", "Environment=AGENTDECK_PROFILE=work\nExecStart=/usr/bin/env -S \"-u AGENTDECK_PROFILE agent-deck session send ops ping\"\n", ""},
		{"env -i shell wrapper clears Environment", "Environment=AGENTDECK_PROFILE=work\nExecStart=/usr/bin/env -i /bin/sh -c '/usr/local/bin/agent-deck session send ops ping'\n", ""},
		{"env -u shell wrapper clears Environment", "Environment=AGENTDECK_PROFILE=work\nExecStart=/usr/bin/env -u AGENTDECK_PROFILE /bin/sh -c \"agent-deck session send ops ping\"\n", ""},
		{"env sets profile for direct script wrapper", "ExecStart=/usr/bin/env AGENTDECK_PROFILE=work " + wake + "\n", "work"},
		{"env sets profile for shell script wrapper", "ExecStart=/usr/bin/env AGENTDECK_PROFILE=work /bin/sh " + wake + "\n", "work"},
		{"env quoted assign sets profile for shell -c", "ExecStart=/usr/bin/env \"AGENTDECK_PROFILE=work\" /bin/sh -c \"agent-deck session send ops ping\"\n", "work"},
		{"env -S sets profile for shell -c", "ExecStart=/usr/bin/env -S \"AGENTDECK_PROFILE=work /bin/sh -c 'agent-deck session send ops ping'\"\n", "work"},
		{"inline dynamic profile in shell -c overrides outer env", "ExecStart=/usr/bin/env AGENTDECK_PROFILE=outer /bin/sh -c 'AGENTDECK_PROFILE=\"$DYN\" agent-deck session send ops ping'\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sys := t.TempDir()
			writeFile(t, filepath.Join(sys, "job.service"), "[Service]\n"+tc.body)
			found := Scan(ScanDirs{SystemdUser: sys})
			if len(found) != 1 || found[0].Verb != "send" || found[0].Target != "ops" || found[0].TargetProfile != tc.want {
				t.Fatalf("got %+v, want single send ops with profile %q", found, tc.want)
			}
		})
	}

	t.Run("launchd inline dynamic profile in shell -c overrides outer env", func(t *testing.T) {
		launchDir := t.TempDir()
		plist := `<plist version="1.0"><dict>
<key>Label</key><string>com.example.dynsh</string>
<key>ProgramArguments</key><array>
  <string>/usr/bin/env</string><string>AGENTDECK_PROFILE=outer</string>
  <string>/bin/sh</string><string>-c</string><string>AGENTDECK_PROFILE="$DYN" agent-deck session send ops ping</string>
</array></dict></plist>`
		writeFile(t, filepath.Join(launchDir, "com.example.dynsh.plist"), plist)
		found := Scan(ScanDirs{LaunchAgents: launchDir})
		if len(found) != 1 || found[0].TargetProfile != "" {
			t.Fatalf("got %+v, want unknown profile", found)
		}
	})
}

func TestScanSystemdEnvNonWrapperProgramNotTrigger(t *testing.T) {
	dir := t.TempDir()
	wake := filepath.Join(dir, "wake.sh")
	writeFile(t, wake, "#!/bin/sh\nagent-deck session send ops ping\n")

	for _, tc := range []struct {
		name        string
		exec        string
		wantCount   int
		wantProfile string
	}{
		{"env -S /bin/echo not trigger", `/usr/bin/env -S "MODE=prod /bin/echo" agent-deck session send ops ping`, 0, ""},
		{"env /bin/echo not trigger", `/usr/bin/env /bin/echo agent-deck session send ops ping`, 0, ""},
		{"env bare echo with script path not trigger", `/usr/bin/env echo ` + wake, 0, ""},
		{"env nice -n 10 is trigger", `/usr/bin/env nice -n 10 agent-deck session send ops ping`, 1, ""},
		{"env profile + nice is trigger", `/usr/bin/env AGENTDECK_PROFILE=work nice agent-deck session send ops ping`, 1, "work"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sys := t.TempDir()
			writeFile(t, filepath.Join(sys, "job.service"), "[Service]\nExecStart="+tc.exec+"\n")
			found := Scan(ScanDirs{SystemdUser: sys})
			if len(found) != tc.wantCount {
				t.Fatalf("got %+v, want %d triggers", found, tc.wantCount)
			}
			if tc.wantCount == 1 && (found[0].Target != "ops" || found[0].TargetProfile != tc.wantProfile) {
				t.Fatalf("got %+v, want target=ops profile=%q", found[0], tc.wantProfile)
			}
		})
	}
}
