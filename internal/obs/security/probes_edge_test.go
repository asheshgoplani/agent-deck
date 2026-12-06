package security

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Edge cases from the first review round: probes that must not report a
// partial or unreadable source as a clean result, and key comments that
// must not carry free text into the table.

// journalFixture returns a journal dir holding one readable system journal
// file, the way journald lays out /var/log/journal/<machine-id>/.
func journalFixture(t *testing.T) []string {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "0123456789abcdef", "system.journal"), "LPKSHHRH", 0o640)
	return []string{dir}
}

// journalctl ORs matches on the same field (journalctl(1): "If two matches
// apply to the same field, then they are automatically matched as
// alternatives"), so _COMM=sshd _COMM=sshd-session covers both the old
// sshd and the split sshd-session process of OpenSSH 9.8+.
func TestFailedLoginsJournalArgv(t *testing.T) {
	r := &fakeRunner{out: map[string]string{"journalctl": ""}}
	since := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	env := Env{GOOS: "linux", Runner: r, JournalDirs: journalFixture(t), Since: since, Now: func() time.Time { return now }}
	if _, _, err := FailedLogins(context.Background(), env); err != nil {
		t.Fatalf("FailedLogins: %v", err)
	}
	want := "journalctl _COMM=sshd _COMM=sshd-session --since @" + "1796428800" + " -o short-iso --no-pager -q"
	if len(r.calls) != 1 || r.calls[0] != want {
		t.Fatalf("journalctl argv:\n got %q\nwant %q", r.calls, want)
	}
	// First run (zero Since): the last 24 h.
	r.calls = nil
	env.Since = time.Time{}
	if _, _, err := FailedLogins(context.Background(), env); err != nil {
		t.Fatalf("FailedLogins: %v", err)
	}
	if len(r.calls) != 1 || !strings.Contains(r.calls[0], "--since @1796472000 ") {
		t.Fatalf("zero Since must ask for the last 24 h, ran %q", r.calls)
	}
}

// The hourly count turns warn at failureWarnPerHour, and hours are UTC hours
// whatever zone the journal prints.
func TestFailedLoginsThresholdAndTimezone(t *testing.T) {
	var b strings.Builder
	for i := 0; i < failureWarnPerHour; i++ {
		// 11:00-11:19 at +0100 is 10:xx UTC.
		b.WriteString("2026-12-06T11:" + twoDigits(i) + ":00+0100 box sshd-session[1]: Failed password for root from 203.0.113.7 port 1 ssh2\n")
	}
	for i := 0; i < failureWarnPerHour-1; i++ {
		b.WriteString("2026-12-06T11:" + twoDigits(i) + ":00+0000 box sshd[2]: Invalid user x from 203.0.113.7 port 2\n")
	}
	// 10:59:59 at -0100 is 11:59:59 UTC: same UTC hour as the lines above.
	b.WriteString("2026-12-06T10:59:59-0100 box sshd[3]: Failed publickey for a from 203.0.113.7 port 3 ssh2\n")
	r := &fakeRunner{out: map[string]string{"journalctl": b.String()}}
	env := Env{GOOS: "linux", Runner: r, JournalDirs: journalFixture(t), Now: func() time.Time { return now }}
	sigs, count, err := FailedLogins(context.Background(), env)
	if err != nil {
		t.Fatalf("FailedLogins: %v", err)
	}
	if !count.Known || count.N != 2*failureWarnPerHour {
		t.Fatalf("want %d known failures, got %+v", 2*failureWarnPerHour, count)
	}
	m := byKey(sigs)
	if s := m["login_failures|2026-12-06T10"]; s.Meta.Count != failureWarnPerHour || s.Severity != SeverityWarn {
		t.Errorf("hour 10 UTC: want %d and warn, got %+v (all %v)", failureWarnPerHour, s, keysOf(sigs))
	}
	if s := m["login_failures|2026-12-06T11"]; s.Meta.Count != failureWarnPerHour || s.Severity != SeverityWarn {
		t.Errorf("hour 11 UTC: want %d and warn, got %+v", failureWarnPerHour, s)
	}
	if len(sigs) != 2 {
		t.Errorf("want 2 hours, got %v", keysOf(sigs))
	}

	r.out["journalctl"] = strings.Repeat("2026-12-06T09:00:00+0000 box sshd[1]: Invalid user x from 203.0.113.7 port 2\n", failureWarnPerHour-1)
	sigs, _, _ = FailedLogins(context.Background(), env)
	if len(sigs) != 1 || sigs[0].Severity != SeverityInfo {
		t.Errorf("one below the threshold: want info, got %+v", sigs)
	}
}

func twoDigits(i int) string {
	return string([]byte{byte('0' + i/10), byte('0' + i%10)})
}

// journalctl -q exits 0 with no entries when the user cannot read the
// system journal (not root, not in adm/systemd-journal): that is an unknown
// count, not zero failed logins.
func TestFailedLoginsUnknownWhenSystemJournalNotReadable(t *testing.T) {
	r := &fakeRunner{out: map[string]string{"journalctl": ""}}

	// No system journal file at all (volatile storage off, a container).
	env := Env{GOOS: "linux", Runner: r, JournalDirs: []string{t.TempDir()}, Now: func() time.Time { return now }}
	_, count, err := FailedLogins(context.Background(), env)
	if err == nil || count.Known {
		t.Errorf("no system journal: want unknown and an error, got %+v, %v", count, err)
	}

	if os.Geteuid() != 0 {
		dirs := journalFixture(t)
		if err := os.Chmod(filepath.Join(dirs[0], "0123456789abcdef", "system.journal"), 0o000); err != nil {
			t.Fatal(err)
		}
		env.JournalDirs = dirs
		_, count, err = FailedLogins(context.Background(), env)
		if err == nil || count.Known {
			t.Errorf("unreadable system journal: want unknown and an error, got %+v, %v", count, err)
		}
	}

	// A user journal file alone is not the system journal.
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "0123456789abcdef", "user-1000.journal"), "x", 0o640)
	env.JournalDirs = []string{dir}
	if _, count, err := FailedLogins(context.Background(), env); err == nil || count.Known {
		t.Errorf("only a user journal: want unknown, got %+v, %v", count, err)
	}

	// Readable: zero is a real zero.
	env.JournalDirs = journalFixture(t)
	if _, count, err := FailedLogins(context.Background(), env); err != nil || !count.Known || count.N != 0 {
		t.Errorf("readable journal, no failures: want known 0, got %+v, %v", count, err)
	}

	rep := Collect(context.Background(), Env{GOOS: "linux", ProcRoot: t.TempDir(), Runner: r, JournalDirs: []string{t.TempDir()}, Now: func() time.Time { return now }})
	for _, p := range rep.Probes {
		if p.Name == probeFailedLogins && p.Status != ProbeUnavailable {
			t.Errorf("failed_logins probe: want unavailable, got %+v", p)
		}
	}
	if blob, _ := json.Marshal(rep); !strings.Contains(string(blob), `"failed_logins":"unknown"`) {
		t.Errorf("report must say failed_logins unknown: %s", blob)
	}
}

// A line longer than the scanner buffer stops bufio.Scanner early; the rest
// of the history was not read, so the probe must fail, not return a short
// list as complete.
func TestLoginsOverlongLineIsAnError(t *testing.T) {
	out := lastLinux + strings.Repeat("x", 1<<20) + "\n" + "late     pts/9        203.0.113.7      Sun Dec  6 11:00:00 2026   still logged in\n"
	r := &fakeRunner{out: map[string]string{"last": out}}
	env := Env{GOOS: "linux", Runner: r, Location: time.UTC, Now: func() time.Time { return now }}
	if got, err := Logins(context.Background(), env); err == nil {
		t.Fatalf("overlong `last` line: want an error, got %d logins and no error", len(got))
	}
}

func TestFailedLoginsOverlongLineIsAnError(t *testing.T) {
	out := journalSSHD + strings.Repeat("x", 2<<20) + "\n"
	r := &fakeRunner{out: map[string]string{"journalctl": out}}
	env := Env{GOOS: "linux", Runner: r, JournalDirs: journalFixture(t), Now: func() time.Time { return now }}
	if _, count, err := FailedLogins(context.Background(), env); err == nil || count.Known {
		t.Fatalf("overlong journal line: want unknown and an error, got %+v, %v", count, err)
	}
}

// An unreadable /proc/net/tcp6 must not throw away the IPv4 listeners
// already read: they are returned with an error that marks the probe
// incomplete.
func TestListeningPortsTCP6UnreadableKeepsIPv4(t *testing.T) {
	root := fakeProc(t)
	tcp6 := filepath.Join(root, "net", "tcp6")
	if err := os.Remove(tcp6); err != nil {
		t.Fatal(err)
	}
	// A directory in its place fails to read even as root.
	if err := os.Mkdir(tcp6, 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := ListeningPorts(context.Background(), Env{GOOS: "linux", ProcRoot: root, Runner: &fakeRunner{}})
	if err == nil {
		t.Fatal("unreadable tcp6: want an error")
	}
	if _, ok := byKey(got)["listen_port|tcp4/any/22"]; !ok || len(got) != 5 {
		t.Errorf("want the 5 IPv4 listeners kept, got %v", keysOf(got))
	}
	rep := Collect(context.Background(), Env{GOOS: "linux", ProcRoot: root, Runner: &fakeRunner{}, Now: func() time.Time { return now }})
	for _, p := range rep.Probes {
		if p.Name == probeListenPorts && (p.Status != ProbeUnavailable || !strings.Contains(p.Reason, "IPv4")) {
			t.Errorf("listen_ports probe: want unavailable with an IPv4-kept reason, got %+v", p)
		}
	}
	if _, ok := byKey(rep.Signals)["listen_port|tcp4/any/22"]; !ok {
		t.Errorf("Collect must keep the IPv4 listeners, got %v", keysOf(rep.Signals))
	}

	// Missing tcp6 (IPv6 disabled) stays a clean result.
	if err := os.Remove(tcp6); err != nil {
		t.Fatal(err)
	}
	if _, err := ListeningPorts(context.Background(), Env{GOOS: "linux", ProcRoot: root, Runner: &fakeRunner{}}); err != nil {
		t.Errorf("missing tcp6: want no error, got %v", err)
	}
}

// Secret-file candidates that are symlinks are not followed out of the
// home and agent-deck roots: a link to a file elsewhere is not stat'ed and
// not reported under the in-root name. A link that stays inside the roots
// is checked.
func TestSecretFilesDoNotFollowSymlinksOutOfRoots(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	outside := filepath.Join(root, "elsewhere")
	writeFile(t, filepath.Join(outside, "world-readable"), "x", 0o644)
	writeFile(t, filepath.Join(home, ".ssh", "real_key"), "x", 0o644)
	if err := os.Symlink(filepath.Join(outside, "world-readable"), filepath.Join(home, ".ssh", "id_out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, ".ssh", "real_key"), filepath.Join(home, ".ssh", "id_in")); err != nil {
		t.Fatal(err)
	}
	adDir := filepath.Join(home, ".agent-deck")
	if err := os.MkdirAll(adDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "world-readable"), filepath.Join(adDir, "config.toml")); err != nil {
		t.Fatal(err)
	}

	got, err := SecretFiles(Env{Home: home, ConfigDirs: []string{adDir}})
	if err != nil {
		t.Fatalf("SecretFiles: %v", err)
	}
	m := byKey(got)
	if _, ok := m["secret_file_mode|~/.ssh/id_out@0644"]; ok {
		t.Errorf("symlink out of the roots was followed: %v", keysOf(got))
	}
	if _, ok := m["secret_file_mode|~/.agent-deck/config.toml@0644"]; ok {
		t.Errorf("config-dir symlink out of the roots was followed: %v", keysOf(got))
	}
	if _, ok := m["secret_file_mode|~/.ssh/id_in@0644"]; !ok {
		t.Errorf("symlink inside home must be checked, got %v", keysOf(got))
	}
	if blob, _ := json.Marshal(got); strings.Contains(string(blob), "elsewhere") || strings.Contains(string(blob), root) {
		t.Errorf("signals name the outside target: %s", blob)
	}
}

// Relative config dirs are ignored: the roots are absolute paths only.
func TestSecretFilesIgnoreRelativeConfigDirs(t *testing.T) {
	home := t.TempDir()
	got, err := SecretFiles(Env{Home: home, ConfigDirs: []string{"relative/agent-deck", "."}})
	if err != nil || len(got) != 0 {
		t.Errorf("relative config dirs: want ignored, got %v, %v", keysOf(got), err)
	}
}

// ~/.claude.json is a file every Claude Code user has: the ~/.claude* glob
// matches it, and ~/.claude.json/.credentials.json (ENOTDIR) is a missing
// candidate, not an unreadable source.
func TestSecretFilesClaudeJSONFileIsNotUnreadable(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, ".claude.json"), "{}", 0o644)
	writeFile(t, filepath.Join(home, ".claude", ".credentials.json"), "x", 0o600)
	got, err := SecretFiles(Env{Home: home})
	if err != nil || len(got) != 0 {
		t.Errorf("~/.claude.json present: want clean result, got %v, %v", keysOf(got), err)
	}
}

// An authorized_keys comment is free text written by whoever added the
// key. Only a single user@host-style or label token is kept; anything else
// becomes "[redacted]", so private words never reach the table.
func TestAuthorizedKeyCommentIsAllowlisted(t *testing.T) {
	k := "ssh-ed25519 " + edBlob
	for comment, want := range map[string]string{
		"ashesh@laptop":                          "ashesh@laptop",
		"deckbox-telemetry":                      "deckbox-telemetry",
		"ci_bot+deploy@build-01.lan":             "ci_bot+deploy@build-01.lan",
		"laptop key two":                         commentRedacted,
		"my bank pin is 4921":                    commentRedacted,
		"ghp_PLANTEDGITHUBTOKEN1234567890abcdef": commentRedacted,
		"user@host:/srv/secret-path":             commentRedacted,
		"pass=hunter2":                           commentRedacted,
		`"quoted"`:                               commentRedacted,
		strings.Repeat("a", 65):                  commentRedacted,
		"lap\x00top":                             commentRedacted,
		"":                                       "",
	} {
		got, ok := parseAuthorizedKeyLine(strings.TrimSpace(k + " " + comment))
		if !ok {
			t.Fatalf("%q: key not parsed", comment)
		}
		if got.comment != want {
			t.Errorf("comment %q: want %q, got %q", comment, want, got.comment)
		}
	}
}
