package security

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// now is the fixed "current time" of every fixture.
var now = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

// fakeRunner answers probe commands from fixtures, keyed by command name.
// A missing name fails like a missing binary. calls records every argv.
type fakeRunner struct {
	out   map[string]string
	err   map[string]error
	calls []string
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, strings.TrimSpace(name+" "+strings.Join(args, " ")))
	if err, ok := f.err[name]; ok {
		return nil, err
	}
	out, ok := f.out[name]
	if !ok {
		return nil, errors.New("executable file not found")
	}
	return []byte(out), nil
}

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	// Chmod after the write: WriteFile's mode is filtered by the umask.
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func byKey(signals []Signal) map[string]Signal {
	m := make(map[string]Signal, len(signals))
	for _, s := range signals {
		m[string(s.Kind)+"|"+s.Key] = s
	}
	return m
}

func keysOf(signals []Signal) []string {
	var ks []string
	for _, s := range signals {
		ks = append(ks, string(s.Kind)+"|"+s.Key)
	}
	sort.Strings(ks)
	return ks
}

// --- logins ---------------------------------------------------------------

const lastLinux = `ashesh   pts/3        100.88.1.2       Sat Dec  5 10:11:12 2026 - Sat Dec  5 11:00:00 2026  (00:48)
deploy   pts/4        203.0.113.7      Sun Dec  6 09:00:00 2026   still logged in
ashesh   pts/5        192.168.1.10     Sun Dec  6 08:00:00 2026 - Sun Dec  6 08:30:00 2026  (00:30)
ashesh   tty1                          Sun Dec  6 07:00:00 2026   still logged in
ashesh   pts/6        :0               Sun Dec  6 07:10:00 2026   still logged in
ashesh   pts/7        build.example.com Sun Dec  6 07:20:00 2026 - Sun Dec  6 07:21:00 2026  (00:01)
ashesh   pts/8        ::1              Sun Dec  6 07:30:00 2026 - Sun Dec  6 07:31:00 2026  (00:01)
ashesh   pts/1        100.88.1.2       Mon Nov 30 10:00:00 2026 - Mon Nov 30 11:00:00 2026  (01:00)
reboot   system boot  6.8.0-139-generic Sat Dec  5 08:00:00 2026   still running

wtmp begins Mon Nov  2 07:00:00 2026
`

func TestLoginsLinuxParsesLastAndClassifiesSources(t *testing.T) {
	r := &fakeRunner{out: map[string]string{"last": lastLinux}}
	env := Env{GOOS: "linux", Runner: r, Location: time.UTC, Now: func() time.Time { return now },
		Since: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	got, err := Logins(context.Background(), env)
	if err != nil {
		t.Fatalf("Logins: %v", err)
	}
	if len(r.calls) != 1 || r.calls[0] != "last -F -w" {
		t.Fatalf("linux must run `last -F -w`, ran %q", r.calls)
	}
	type want struct {
		user, class string
		sev         Severity
		at          time.Time
	}
	wants := []want{
		{"ashesh", ClassTailscale, SeverityInfo, time.Date(2026, 12, 5, 10, 11, 12, 0, time.UTC)},
		{"deploy", ClassPublic, SeverityHigh, time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)},
		{"ashesh", ClassPrivate, SeverityInfo, time.Date(2026, 12, 6, 8, 0, 0, 0, time.UTC)},
		{"ashesh", ClassUnknown, SeverityWarn, time.Date(2026, 12, 6, 7, 20, 0, 0, time.UTC)},
		{"ashesh", ClassLoopback, SeverityInfo, time.Date(2026, 12, 6, 7, 30, 0, 0, time.UTC)},
	}
	if len(got) != len(wants) {
		t.Fatalf("want %d remote logins after since (no reboot, tty1, :0 or pre-since rows), got %d: %v", len(wants), len(got), keysOf(got))
	}
	for i, w := range wants {
		s := got[i]
		if s.Kind != KindLogin || s.Meta.User != w.user || s.Meta.SourceClass != w.class || s.Severity != w.sev || s.Meta.At != w.at.Unix() {
			t.Errorf("login %d: got %+v, want user=%s class=%s sev=%s at=%v", i, s, w.user, w.class, w.sev, w.at)
		}
		if s.Key == "" {
			t.Errorf("login %d: empty key", i)
		}
	}
	// The raw source address never lands in a signal: class only.
	blob, _ := json.Marshal(got)
	for _, ip := range []string{"100.88.1.2", "203.0.113.7", "192.168.1.10", "build.example.com"} {
		if strings.Contains(string(blob), ip) {
			t.Errorf("login signals carry raw source %q: %s", ip, blob)
		}
	}
}

const lastDarwin = `ashesh    ttys001  100.88.1.2       Sat Dec  5 10:11 - 11:00  (00:48)
ashesh    ttys002  203.0.113.7      Sun Dec  6 09:00   still logged in
ashesh    console                   Sun Dec  6 07:00   still logged in
reboot    ~                         Sat Dec  5 08:00

wtmp begins Mon Nov  2 07:00
`

func TestLoginsDarwinUsesPlainLast(t *testing.T) {
	r := &fakeRunner{out: map[string]string{"last": lastDarwin}}
	env := Env{GOOS: "darwin", Runner: r, Location: time.UTC, Now: func() time.Time { return now }}
	got, err := Logins(context.Background(), env)
	if err != nil {
		t.Fatalf("Logins: %v", err)
	}
	if len(r.calls) != 1 || r.calls[0] != "last" {
		t.Fatalf("darwin must run plain `last`, ran %q", r.calls)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 remote logins, got %v", keysOf(got))
	}
	if got[0].Meta.SourceClass != ClassTailscale || got[0].Meta.At != time.Date(2026, 12, 5, 10, 11, 0, 0, time.UTC).Unix() {
		t.Errorf("first login: %+v", got[0])
	}
	if got[1].Meta.SourceClass != ClassPublic || got[1].Severity != SeverityHigh {
		t.Errorf("public login must be high: %+v", got[1])
	}
}

const journalSSHD = `2026-12-06T10:01:02+0000 box sshd[11]: Failed password for root from 203.0.113.7 port 1 ssh2
2026-12-06T10:05:02+0000 box sshd[12]: Invalid user admin from 203.0.113.7 port 2
2026-12-06T11:00:00+0000 box sshd[13]: Failed publickey for ashesh from 203.0.113.7 port 3 ssh2
2026-12-06T11:01:00+0000 box sshd[14]: Accepted publickey for ashesh from 100.88.1.2 port 4 ssh2
`

func TestFailedLoginsCountsPerHourFromJournal(t *testing.T) {
	r := &fakeRunner{out: map[string]string{"journalctl": journalSSHD}}
	env := Env{GOOS: "linux", Runner: r, JournalDirs: journalFixture(t), Now: func() time.Time { return now }}
	sigs, count, err := FailedLogins(context.Background(), env)
	if err != nil {
		t.Fatalf("FailedLogins: %v", err)
	}
	if !count.Known || count.N != 3 {
		t.Fatalf("want 3 known failed logins, got %+v", count)
	}
	m := byKey(sigs)
	if s, ok := m["login_failures|2026-12-06T10"]; !ok || s.Meta.Count != 2 {
		t.Errorf("hour 10: want count 2, got %+v (all %v)", s, keysOf(sigs))
	}
	if s, ok := m["login_failures|2026-12-06T11"]; !ok || s.Meta.Count != 1 {
		t.Errorf("hour 11: want count 1, got %+v", s)
	}
	if blob, _ := json.Marshal(sigs); strings.Contains(string(blob), "203.0.113.7") || strings.Contains(string(blob), "admin") {
		t.Errorf("failure signals carry log content: %s", blob)
	}
}

func TestFailedLoginsUnknownWhenJournalUnreadable(t *testing.T) {
	for _, env := range []Env{
		{GOOS: "linux", Runner: &fakeRunner{err: map[string]error{"journalctl": errors.New("permission denied")}}},
		{GOOS: "darwin", Runner: &fakeRunner{}},
	} {
		_, count, _ := FailedLogins(context.Background(), env)
		if count.Known {
			t.Errorf("%s: unreadable journal must give unknown, got %+v", env.GOOS, count)
		}
		blob, _ := json.Marshal(count)
		if string(blob) != `"unknown"` {
			t.Errorf("%s: unknown count must marshal as \"unknown\", got %s", env.GOOS, blob)
		}
	}
}

// --- authorized_keys --------------------------------------------------------

func sshString(b []byte) []byte {
	out := make([]byte, 4, 4+len(b))
	binary.BigEndian.PutUint32(out, uint32(len(b)))
	return append(out, b...)
}

func keyBlob(keyType string, parts ...[]byte) []byte {
	blob := sshString([]byte(keyType))
	for _, p := range parts {
		blob = append(blob, sshString(p)...)
	}
	return blob
}

func fingerprint(blob []byte) string {
	sum := sha256.Sum256(blob)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

type authKeysFixture struct {
	content            string
	ed, rsa, ecdsa     []byte
	b64ed, b64rsa, b64 string
}

func newAuthKeys(comment string) authKeysFixture {
	f := authKeysFixture{
		ed:    keyBlob("ssh-ed25519", []byte(strings.Repeat("\x11", 32))),
		rsa:   keyBlob("ssh-rsa", []byte{1, 0, 1}, []byte(strings.Repeat("\x7f", 256))),
		ecdsa: keyBlob("ecdsa-sha2-nistp256", []byte("nistp256"), []byte(strings.Repeat("\x04", 65))),
	}
	f.b64ed = base64.StdEncoding.EncodeToString(f.ed)
	f.b64rsa = base64.StdEncoding.EncodeToString(f.rsa)
	f.b64 = base64.StdEncoding.EncodeToString(f.ecdsa)
	f.content = strings.Join([]string{
		`# managed by deckbox`,
		``,
		`command="/usr/local/bin/telemetry \"cat snapshot.json\"",no-pty,no-port-forwarding ssh-ed25519 ` + f.b64ed + ` deckbox-telemetry`,
		`ssh-rsa ` + f.b64rsa + ` ` + comment,
		`from="10.0.0.0/8,100.64.0.0/10" ecdsa-sha2-nistp256 ` + f.b64 + ` laptop key two`,
		`ssh-ed25519 !!!not-base64!!! broken`,
	}, "\n") + "\n"
	return f
}

func TestAuthorizedKeysFingerprintsWithoutKeyMaterial(t *testing.T) {
	home := t.TempDir()
	f := newAuthKeys("ashesh@laptop")
	writeFile(t, filepath.Join(home, ".ssh", "authorized_keys"), f.content, 0o600)

	got, err := AuthorizedKeys(Env{Home: home, DigestKey: fixtureDigestKey})
	if err != nil {
		t.Fatalf("AuthorizedKeys: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("want 3 parsed keys (comment, blank and broken lines skipped), got %v", keysOf(got))
	}
	m := byKey(got)
	cases := []struct {
		blob    []byte
		typ     string
		comment string
		forced  bool
	}{
		{f.ed, "ssh-ed25519", commentRedacted, true},
		{f.rsa, "ssh-rsa", commentRedacted, false},
		{f.ecdsa, "ecdsa-sha2-nistp256", commentRedacted, false},
	}
	for _, c := range cases {
		fp := fingerprint(c.blob)
		s, ok := m["authorized_key|"+fp]
		if !ok {
			t.Errorf("missing key %s (%s); have %v", fp, c.typ, keysOf(got))
			continue
		}
		if s.Severity != SeverityHigh {
			t.Errorf("%s: a new authorized key must be high, got %s", c.typ, s.Severity)
		}
		if s.Meta.Fingerprint != fp || s.Meta.KeyType != c.typ || s.Meta.Comment != c.comment {
			t.Errorf("%s: meta %+v", c.typ, s.Meta)
		}
		if s.Meta.ForcedCommand == nil || *s.Meta.ForcedCommand != c.forced {
			t.Errorf("%s: forced_command want %v, got %v", c.typ, c.forced, s.Meta.ForcedCommand)
		}
		if s.Meta.Path != "~/.ssh/authorized_keys" {
			t.Errorf("%s: path class %q", c.typ, s.Meta.Path)
		}
	}
	blob, _ := json.Marshal(got)
	for _, secret := range []string{f.b64ed, f.b64rsa, f.b64, "/usr/local/bin/telemetry", home} {
		if strings.Contains(string(blob), secret) {
			t.Errorf("authorized_key signals leak %q", secret)
		}
	}
}

func TestAuthorizedKeysMissingFileIsNoSignals(t *testing.T) {
	got, err := AuthorizedKeys(Env{Home: t.TempDir()})
	if err != nil || len(got) != 0 {
		t.Fatalf("no authorized_keys: want no signals and no error, got %v, %v", got, err)
	}
}

// --- listening ports --------------------------------------------------------

const procNetTCP = `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 11111 1 0000000000000000 100 0 0 10 0
   1: 00000000:0016 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 22222 1 0000000000000000 100 0 0 10 0
   2: 67666564:2328 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 33333 1 0000000000000000 100 0 0 10 0
   3: 0501A8C0:1538 00000000:0000 0A 00000000:00000000 00:00000000 00000000   114        0 44444 1 0000000000000000 100 0 0 10 0
   4: 097100CB:20FB 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 55555 1 0000000000000000 100 0 0 10 0
   5: 0100007F:1F90 0100007F:D000 01 00000000:00000000 00:00000000 00000000  1000        0 99999 1 0000000000000000 20 4 30 10 -1
`

const procNetTCP6 = `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000000000000000000000000000:01BB 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 66666 1 0000000000000000 100 0 0 10 0
   1: 00000000000000000000000001000000:0277 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 77777 1 0000000000000000 100 0 0 10 0
   2: 0000000000000000FFFF00000100007F:1F91 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 88888 1 0000000000000000 100 0 0 10 0
`

func fakeProc(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "net", "tcp"), procNetTCP, 0o444)
	writeFile(t, filepath.Join(root, "net", "tcp6"), procNetTCP6, 0o444)
	proc := func(pid, comm string, fds map[string]string) {
		writeFile(t, filepath.Join(root, pid, "comm"), comm+"\n", 0o444)
		if err := os.MkdirAll(filepath.Join(root, pid, "fd"), 0o700); err != nil {
			t.Fatal(err)
		}
		for fd, target := range fds {
			if err := os.Symlink(target, filepath.Join(root, pid, "fd", fd)); err != nil {
				t.Fatal(err)
			}
		}
	}
	proc("100", "sshd", map[string]string{"3": "socket:[22222]", "4": "socket:[66666]"})
	proc("200", "agent-deck", map[string]string{"5": "socket:[11111]", "6": "/dev/null", "7": "socket:[88888]"})
	proc("300", "node", map[string]string{"9": "socket:[55555]"})
	// Non-pid entries in /proc are ignored.
	writeFile(t, filepath.Join(root, "self", "comm"), "nope\n", 0o444)
	return root
}

func TestListeningPortsLinuxFromProc(t *testing.T) {
	env := Env{GOOS: "linux", ProcRoot: fakeProc(t), Runner: &fakeRunner{}}
	got, err := ListeningPorts(context.Background(), env)
	if err != nil {
		t.Fatalf("ListeningPorts: %v", err)
	}
	type want struct {
		family, class, proc string
		port                int
		sev                 Severity
	}
	wants := []want{
		{"tcp4", ClassLoopback, "agent-deck", 8080, SeverityInfo},
		{"tcp4", ClassAny, "sshd", 22, SeverityHigh},
		{"tcp4", ClassTailscale, "", 9000, SeverityInfo},
		{"tcp4", ClassPrivate, "", 5432, SeverityWarn},
		{"tcp4", ClassPublic, "node", 8443, SeverityHigh},
		{"tcp6", ClassAny, "sshd", 443, SeverityHigh},
		{"tcp6", ClassLoopback, "", 631, SeverityInfo},
		{"tcp6", ClassLoopback, "agent-deck", 8081, SeverityInfo},
	}
	if len(got) != len(wants) {
		t.Fatalf("want %d LISTEN rows (established row ignored), got %v", len(wants), keysOf(got))
	}
	for _, w := range wants {
		found := false
		for _, s := range got {
			if s.Kind == KindListenPort && s.Meta.Family == w.family && s.Meta.Port == w.port {
				found = true
				if s.Meta.BindClass != w.class || s.Meta.Process != w.proc || s.Severity != w.sev {
					t.Errorf("%s/%d: got %+v, want class=%s proc=%q sev=%s", w.family, w.port, s, w.class, w.proc, w.sev)
				}
			}
		}
		if !found {
			t.Errorf("missing %s/%d in %v", w.family, w.port, keysOf(got))
		}
	}
	if blob, _ := json.Marshal(got); strings.Contains(string(blob), "203.0.113.9") {
		t.Errorf("listen signals carry the raw public bind address: %s", blob)
	}
}

func TestListeningPortsUnavailableWithoutProcNet(t *testing.T) {
	_, err := ListeningPorts(context.Background(), Env{GOOS: "linux", ProcRoot: t.TempDir(), Runner: &fakeRunner{}})
	if err == nil {
		t.Fatal("missing /proc/net/tcp must be an error (probe unavailable), not an empty result")
	}
}

const lsofOut = `p512
cControlCenter
f9
tIPv4
n*:7000
f10
tIPv6
n*:7000
p900
cpostgres
f5
tIPv4
n127.0.0.1:5432
f6
tIPv6
n[::1]:5432
p901
cnode
f7
tIPv4
n203.0.113.9:8443
`

func TestListeningPortsDarwinFromLsof(t *testing.T) {
	r := &fakeRunner{out: map[string]string{"lsof": lsofOut}}
	got, err := ListeningPorts(context.Background(), Env{GOOS: "darwin", Runner: r})
	if err != nil {
		t.Fatalf("ListeningPorts: %v", err)
	}
	if len(r.calls) != 1 || !strings.HasPrefix(r.calls[0], "lsof -nP -iTCP -sTCP:LISTEN") {
		t.Fatalf("darwin must run lsof -nP -iTCP -sTCP:LISTEN, ran %q", r.calls)
	}
	m := byKey(got)
	checks := map[string]struct {
		proc string
		sev  Severity
	}{
		"listen_port|tcp4/any/7000":      {"ControlCenter", SeverityHigh},
		"listen_port|tcp6/any/7000":      {"ControlCenter", SeverityHigh},
		"listen_port|tcp4/loopback/5432": {"postgres", SeverityInfo},
		"listen_port|tcp6/loopback/5432": {"postgres", SeverityInfo},
		"listen_port|tcp4/public/8443":   {"node", SeverityHigh},
	}
	if len(got) != len(checks) {
		t.Fatalf("want %d ports, got %v", len(checks), keysOf(got))
	}
	for k, c := range checks {
		s, ok := m[k]
		if !ok || s.Meta.Process != c.proc || s.Severity != c.sev {
			t.Errorf("%s: got %+v (ok=%v), want proc=%s sev=%s", k, s, ok, c.proc, c.sev)
		}
	}
}

// --- secret files -----------------------------------------------------------

func TestSecretFilesFlagsGroupOrWorldAccess(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	adHome := filepath.Join(home, ".agent-deck")
	adXDG := filepath.Join(root, "xdg", "agent-deck")
	files := []struct {
		rel  string
		mode os.FileMode
	}{
		{".ssh/id_ed25519", 0o644},
		{".ssh/id_rsa", 0o600},
		{".ssh/id_rsa.pub", 0o644},
		{".ssh/deploy.pem", 0o640},
		{".ssh/known_hosts", 0o644},
		{".claude/.credentials.json", 0o640},
		{".claude-work/.credentials.json", 0o600},
		{".codex/auth.json", 0o604},
		{".agent-deck/config.toml", 0o620},
		{".agent-deck/profiles/default/state.db", 0o644},
		{".agent-deck/profiles/default/trace.db", 0o600},
	}
	for _, f := range files {
		writeFile(t, filepath.Join(home, f.rel), "x", f.mode)
	}
	writeFile(t, filepath.Join(adXDG, "config.toml"), "x", 0o644)

	got, err := SecretFiles(Env{Home: home, ConfigDirs: []string{adHome, adXDG}})
	if err != nil {
		t.Fatalf("SecretFiles: %v", err)
	}
	want := map[string]struct {
		class string
		sev   Severity
	}{
		"secret_file_mode|~/.ssh/id_ed25519@0644":                       {"~/.ssh/id_*", SeverityHigh},
		"secret_file_mode|~/.ssh/deploy.pem@0640":                       {"~/.ssh/*.pem", SeverityHigh},
		"secret_file_mode|~/.claude/.credentials.json@0640":             {"~/.claude*/.credentials.json", SeverityHigh},
		"secret_file_mode|~/.codex/auth.json@0604":                      {"~/.codex/auth.json", SeverityHigh},
		"secret_file_mode|~/.agent-deck/config.toml@0620":               {"<agent-deck>/*", SeverityWarn},
		"secret_file_mode|~/.agent-deck/profiles/default/state.db@0644": {"<agent-deck>/profiles/*/state.db", SeverityHigh},
		"secret_file_mode|<agent-deck>/config.toml@0644":                {"<agent-deck>/*", SeverityHigh},
	}
	m := byKey(got)
	if len(got) != len(want) {
		t.Errorf("want %d flagged files, got %v", len(want), keysOf(got))
	}
	for k, w := range want {
		s, ok := m[k]
		if !ok {
			t.Errorf("missing %s; have %v", k, keysOf(got))
			continue
		}
		if s.Meta.PathClass != w.class || s.Severity != w.sev || s.Meta.Mode == "" {
			t.Errorf("%s: got %+v, want class=%s sev=%s", k, s, w.class, w.sev)
		}
	}
	if blob, _ := json.Marshal(got); strings.Contains(string(blob), root) {
		t.Errorf("secret file signals carry an absolute path: %s", blob)
	}
}

// --- store ------------------------------------------------------------------

func openDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "trace.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	if err := EnsureSchema(db); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	if err := EnsureSchema(db); err != nil {
		t.Fatalf("EnsureSchema must be idempotent: %v", err)
	}
	return db
}

func sig(kind Kind, key string, sev Severity) Signal {
	return Signal{Kind: kind, Key: key, Severity: sev, Meta: Meta{Port: 1}}
}

func TestStoreUpsertReturnsOnlyNewSignals(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	t1 := now.Add(-48 * time.Hour)

	a := sig(KindAuthorizedKey, "SHA256:aaa", SeverityHigh)
	b := sig(KindListenPort, "tcp4/any/22", SeverityHigh)
	c := sig(KindListenPort, "tcp4/loopback/8080", SeverityInfo)

	fresh, err := Upsert(ctx, db, t1, []Signal{a, b})
	if err != nil {
		t.Fatalf("Upsert 1: %v", err)
	}
	if got := keysOf(fresh); len(got) != 2 {
		t.Fatalf("first run: both signals are new, got %v", got)
	}

	a2 := a
	a2.Meta.Comment = "updated"
	fresh, err = Upsert(ctx, db, now, []Signal{a2, c, c})
	if err != nil {
		t.Fatalf("Upsert 2: %v", err)
	}
	if got := keysOf(fresh); len(got) != 1 || got[0] != "listen_port|tcp4/loopback/8080" {
		t.Fatalf("second run: only c is new (a seen before, duplicate c once), got %v", got)
	}

	all, err := List(ctx, db)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	m := byKey(all)
	if len(all) != 3 {
		t.Fatalf("want 3 rows, got %v", keysOf(all))
	}
	ra := m["authorized_key|SHA256:aaa"]
	if !ra.FirstSeen.Equal(t1) || !ra.LastSeen.Equal(now) || ra.Meta.Comment != "updated" {
		t.Errorf("a: first_seen kept, last_seen and meta refreshed; got %+v", ra)
	}
	if rb := m["listen_port|tcp4/any/22"]; !rb.LastSeen.Equal(t1) {
		t.Errorf("b not seen again: last_seen stays %v, got %v", t1, rb.LastSeen)
	}

	n, err := Prune(ctx, db, now.Add(-24*time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("Prune: want 1 row (b) removed, got %d, %v", n, err)
	}
	all, _ = List(ctx, db)
	if _, ok := byKey(all)["listen_port|tcp4/any/22"]; ok || len(all) != 2 {
		t.Errorf("after prune: %v", keysOf(all))
	}
}

func TestStoreRejectsUnknownSeverity(t *testing.T) {
	db := openDB(t)
	if _, err := Upsert(context.Background(), db, now, []Signal{sig(KindLogin, "x", Severity("critical"))}); err == nil {
		t.Fatal("severity outside info/warn/high must be rejected by the CHECK constraint")
	}
	if _, err := db.Exec(`INSERT INTO obs_security_signal(kind, key, meta_json, severity, first_seen, last_seen) VALUES ('login','y','{}','critical',1,1)`); err == nil {
		t.Fatal("table must CHECK severity IN ('info','warn','high')")
	}
}

// --- collect + privacy -------------------------------------------------------

func TestCollectReportsUnavailableProbes(t *testing.T) {
	env := Env{GOOS: "linux", ProcRoot: t.TempDir(), Home: t.TempDir(), Runner: &fakeRunner{
		err: map[string]error{"last": errors.New("boom secret-ish stderr"), "journalctl": errors.New("permission denied")},
	}, Now: func() time.Time { return now }}
	rep := Collect(context.Background(), env)
	status := map[string]ProbeStatus{}
	for _, p := range rep.Probes {
		status[p.Name] = p
	}
	for _, name := range []string{"logins", "failed_logins", "listen_ports"} {
		if status[name].Status != ProbeUnavailable {
			t.Errorf("probe %s: want unavailable, got %+v", name, status[name])
		}
	}
	for _, name := range []string{"authorized_keys", "secret_files"} {
		if status[name].Status != ProbeOK {
			t.Errorf("probe %s: want ok, got %+v", name, status[name])
		}
	}
	blob, _ := json.Marshal(rep)
	if !strings.Contains(string(blob), `"failed_logins":"unknown"`) {
		t.Errorf("report must say failed_logins unknown: %s", blob)
	}
	if strings.Contains(string(blob), "secret-ish") {
		t.Errorf("probe reasons must not echo command errors: %s", blob)
	}
}

func TestCollectSkipsHomeProbesWithoutHome(t *testing.T) {
	rep := Collect(context.Background(), Env{GOOS: "linux", ProcRoot: fakeProc(t), Runner: &fakeRunner{}})
	for _, p := range rep.Probes {
		if (p.Name == "authorized_keys" || p.Name == "secret_files") && p.Status != ProbeSkipped {
			t.Errorf("%s without Home: want skipped, got %+v", p.Name, p)
		}
	}
}

// TestNoSecretMaterialAnywhere plants a private key, key-like tokens, a
// free-text key comment and a key-named symlink out of home in the fixture
// files and command output, and asserts none of it reaches a returned
// struct, its JSON or a DB row. The package writes no log lines and drops
// probe stderr (ExecRunner), so these are its only outputs.
func TestNoSecretMaterialAnywhere(t *testing.T) {
	const (
		pemHead   = "-----BEGIN OPENSSH PRIVATE KEY-----"
		keyBody   = "b3BlbnNzaC1rZXktdjEPLANTEDPRIVATEKEYBODY7f3a"
		token     = "sk-ant-api03-PLANTEDTOKENabcdefghijklmnopqrstuv"
		ghToken   = "ghp_PLANTEDGITHUBTOKEN1234567890abcdef"
		publicIP  = "203.0.113.7"
		publicIP2 = "203.0.113.9"
		// privateWords is free text with no secret shape, and labelToken a
		// single label-shaped token the scrubber does not match: only the
		// comment redaction keeps them out of the table.
		privateWords = "my bank pin is 4921"
		labelToken   = "Xk3pQ9vL2mN8wR7tZq4H"
	)
	root := t.TempDir()
	home := filepath.Join(root, "home")
	adDir := filepath.Join(home, ".agent-deck")
	privKey := pemHead + "\n" + keyBody + "\n-----END OPENSSH PRIVATE KEY-----\n"
	writeFile(t, filepath.Join(home, ".ssh", "id_ed25519"), privKey, 0o644)
	writeFile(t, filepath.Join(home, ".ssh", "id_rsa"), privKey, 0o600)
	ak := newAuthKeys("ci " + ghToken)
	writeFile(t, filepath.Join(home, ".ssh", "authorized_keys"), ak.content+"ssh-ed25519 "+edBlob+" "+privateWords+"\nssh-rsa "+tinyRSABlob+" "+labelToken+"\n"+`command="/opt/FORCEDCMD --token `+token+`",from="198.51.100.77",environment="SECRETENV=1" ssh-ed25519 `+edBlob+"\n", 0o600)
	// A key-named symlink to a file outside home: never followed, reported
	// under its own in-home name only (secret_file_link), never the target.
	writeFile(t, filepath.Join(root, "offhome", "vault.key"), privKey, 0o644)
	if err := os.Symlink(filepath.Join(root, "offhome", "vault.key"), filepath.Join(home, ".ssh", "id_linked")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(home, ".claude", ".credentials.json"), `{"claudeAiOauth":{"accessToken":"`+token+`"}}`, 0o644)
	writeFile(t, filepath.Join(home, ".codex", "auth.json"), `{"OPENAI_API_KEY":"`+token+`"}`, 0o640)
	writeFile(t, filepath.Join(adDir, "config.toml"), "[telegram]\ntoken = \""+token+"\"\n", 0o644)
	writeFile(t, filepath.Join(adDir, "profiles", "default", "state.db"), token, 0o644)

	r := &fakeRunner{out: map[string]string{
		"last":       lastLinux,
		"journalctl": journalSSHD,
	}}
	env := Env{GOOS: "linux", ProcRoot: fakeProc(t), Home: home, ConfigDirs: []string{adDir}, Runner: r, DigestKey: fixtureDigestKey,
		JournalDirs: journalFixture(t), Location: time.UTC, Now: func() time.Time { return now }}
	rep := Collect(context.Background(), env)
	if len(rep.Signals) == 0 {
		t.Fatal("collector returned no signals; the privacy check would be vacuous")
	}
	kinds := map[Kind]bool{}
	for _, s := range rep.Signals {
		kinds[s.Kind] = true
	}
	for _, k := range []Kind{KindLogin, KindLoginFailures, KindAuthorizedKey, KindListenPort, KindSecretFileMode, KindSecretFileLink} {
		if !kinds[k] {
			t.Errorf("fixture must exercise kind %s", k)
		}
	}

	db := openDB(t)
	if _, err := Upsert(context.Background(), db, now, rep.Signals); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	var rows strings.Builder
	q, err := db.Query(`SELECT kind, key, meta_json, severity FROM obs_security_signal`)
	if err != nil {
		t.Fatal(err)
	}
	for q.Next() {
		var k, key, meta, sev string
		if err := q.Scan(&k, &key, &meta, &sev); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&rows, "%s|%s|%s|%s\n", k, key, meta, sev)
	}
	q.Close()

	blob, _ := json.Marshal(rep)
	surfaces := map[string]string{
		"struct": fmt.Sprintf("%+v", rep),
		"json":   string(blob),
		"db":     rows.String(),
	}
	forbidden := []string{pemHead, keyBody, token, ghToken, ak.b64ed, ak.b64rsa, ak.b64, edBlob, publicIP, publicIP2, root, privateWords, "4921", labelToken, tinyRSABlob, "vault", "offhome", "FORCEDCMD", "198.51.100.77", "SECRETENV"}
	for name, text := range surfaces {
		for _, f := range forbidden {
			if strings.Contains(text, f) {
				t.Errorf("%s output contains forbidden %q", name, f)
			}
		}
	}
}
