package cards

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

// Rework 1 regression tests: shared-uid refusal, session file, readable
// names, template label, built-in restrictions, caps and throttling.

func sharedProbe(reason string) func() (bool, string) {
	return func() (bool, string) { return true, reason }
}

func answerSecret(t *testing.T, d *Desk, k answerSigner, c Card, secret string) error {
	t.Helper()
	b, _ := json.Marshal(answer{ID: c.ID, Nonce: c.Nonce, State: "approved", Secret: []byte(secret)})
	return d.Answer(t.Context(), b, k(b))
}

type answerSigner func([]byte) string

func TestSharedUIDRefusesSecretCards(t *testing.T) {
	d, _ := testDeskConfig(t, "", `
[[templates]]
id="enter"
kind="secret"
title="Enter a secret for {item}"
fields=["item"]
sink="bitwarden"
allowed_sessions=["alice"]
`)
	d.probe = sharedProbe("tmux server socket /tmp/tmux-1000/default is live")
	for _, r := range []Request{
		{Type: "secret", Sink: "keychain", Title: "New login"},
		{Type: "secret", Sink: "bitwarden", Title: "New login"},
		{Type: "enter", Fields: map[string]string{"item": "x"}},
	} {
		r.Action, r.Timeout = "open", time.Minute
		_, err := d.Do("alice-token", r)
		var shared *SharedUIDError
		if !errors.As(err, &shared) {
			t.Fatalf("secret card opened on a shared-uid desk: %v", err)
		}
		msg := err.Error()
		for _, want := range []string{"secret cards refused", fmt.Sprintf("uid %d", os.Getuid()), "tmux server socket", "own account", "docs/cards.md#separate-account"} {
			if !strings.Contains(msg, want) {
				t.Errorf("refusal %q does not name %q", msg, want)
			}
		}
	}
	openTest(t, d, Request{Type: "approve", Title: "Still fine?"})
	openTest(t, d, Request{Type: "pick-one", Title: "Which?", Options: []string{"A", "B"}})
	if len(d.Inbox()) != 2 {
		t.Fatal("approve and pick-one must keep working")
	}
	notes := strings.Join(d.StartupNotes(), "\n")
	if !strings.Contains(notes, "cards: shared-uid desk: secret cards are refused; approve and pick-one only") {
		t.Fatalf("startup notes miss the shared-uid line: %s", notes)
	}
}

func TestSharedUIDKeychainRefusedAtSinkTime(t *testing.T) {
	record := filepath.Join(t.TempDir(), "called")
	fakeSink(t, "secret-tool", "/bin/cat >/dev/null\n: > "+record+"\n")
	d, k := testDeskConfig(t, "", "")
	d.helpers = resolveHelpers()
	c := openTest(t, d, Request{Type: "secret", Sink: "keychain", Title: "New login"})
	// The desk became shared after the card was opened.
	d.probe = sharedProbe("process 42 has AGENTDECK_INSTANCE_ID")
	if err := answerSecret(t, d, func(b []byte) string { return sign(t, k, b) }, c, "value"); !errors.Is(err, ErrSink) {
		t.Fatalf("sink ran on a shared-uid desk: %v", err)
	}
	if _, err := os.Stat(record); err == nil {
		t.Fatal("keychain helper was called on a shared-uid desk")
	}
	out, _ := d.Do("alice-token", Request{Action: "status", ID: c.ID})
	if r := out.(Result); r.State != "cancelled" || r.Error == "" {
		t.Fatal(r)
	}
}

func TestSharedUIDOptOut(t *testing.T) {
	d, _ := testDeskConfig(t, "i_understand_agents_can_read_secrets_on_this_desk = true\n", "")
	d.probe = sharedProbe("TMUX is set")
	openTest(t, d, Request{Type: "secret", Sink: "bitwarden", Title: "Allowed by opt-out"})
	notes := strings.Join(d.StartupNotes(), "\n")
	if !strings.Contains(notes, "WARNING") || !strings.Contains(notes, "i_understand_agents_can_read_secrets_on_this_desk") {
		t.Fatalf("opt-out must print a loud warning: %s", notes)
	}
	// The warning is printed even when the desk is not shared.
	d.probe = func() (bool, string) { return false, "" }
	if !strings.Contains(strings.Join(d.StartupNotes(), "\n"), "WARNING") {
		t.Fatal("opt-out warning must be printed on every start")
	}
}

func TestSeparateAccountAllowsSecrets(t *testing.T) {
	d, _ := testDesk(t)
	openTest(t, d, Request{Type: "secret", Sink: "keychain", Title: "New login"})
	notes := strings.Join(d.StartupNotes(), "\n")
	if strings.Contains(notes, "refused") || !strings.Contains(notes, "cards:") {
		t.Fatalf("unexpected notes on a separate-account desk: %s", notes)
	}
}

func TestSharedUIDProbe(t *testing.T) {
	uid := os.Getuid()
	base := func(t *testing.T) uidProbe {
		dir, err := os.MkdirTemp("", "uidp")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		for _, d := range []string{"proc", "tmux"} {
			if err := os.Mkdir(filepath.Join(dir, d), 0700); err != nil {
				t.Fatal(err)
			}
		}
		return uidProbe{uid: uid, self: 1, procRoot: filepath.Join(dir, "proc"), tmuxDir: filepath.Join(dir, "tmux"), getenv: func(string) string { return "" }, goos: "linux"}
	}
	proc := func(t *testing.T, p uidProbe, pid, environ string) {
		dir := filepath.Join(p.procRoot, pid)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "environ"), []byte(environ), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("separate", func(t *testing.T) {
		p := base(t)
		proc(t, p, "1", "AGENTDECK_INSTANCE_ID=self\x00")
		proc(t, p, "7", "HOME=/x\x00PATH=/bin\x00")
		if shared, why := p.detect(); shared {
			t.Fatal(why)
		}
	})
	t.Run("inside tmux", func(t *testing.T) {
		p := base(t)
		p.getenv = func(k string) string {
			if k == "TMUX" {
				return "/tmp/tmux-1/default,1,0"
			}
			return ""
		}
		if shared, why := p.detect(); !shared || !strings.Contains(why, "TMUX") {
			t.Fatal(why)
		}
	})
	t.Run("agent process", func(t *testing.T) {
		for _, key := range []string{"AGENTDECK_CARD_TOKEN", "AGENTDECK_INSTANCE_ID", "TMUX_PANE"} {
			p := base(t)
			proc(t, p, "9", "A=b\x00"+key+"=x\x00")
			if shared, why := p.detect(); !shared || !strings.Contains(why, key) || !strings.Contains(why, "9") {
				t.Fatal(key, why)
			}
		}
	})
	t.Run("live tmux socket", func(t *testing.T) {
		p := base(t)
		dir := filepath.Join(p.tmuxDir, fmt.Sprintf("tmux-%d", uid))
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		l, err := net.Listen("unix", filepath.Join(dir, "default"))
		if err != nil {
			t.Fatal(err)
		}
		if shared, why := p.detect(); !shared || !strings.Contains(why, "tmux") {
			t.Fatal(why)
		}
		l.(*net.UnixListener).SetUnlinkOnClose(false)
		_ = l.Close()
		proc(t, p, "7", "HOME=/x\x00") // a visible, clean process
		if shared, why := p.detect(); shared {
			t.Fatal("stale socket counted as live:", why)
		}
	})
	t.Run("fail closed off linux", func(t *testing.T) {
		p := base(t)
		p.goos = "darwin"
		if shared, why := p.detect(); !shared || why == "" {
			t.Fatal("undeterminable desk must count as shared")
		}
	})
}

func TestSessionFilePermissions(t *testing.T) {
	dir := t.TempDir()
	write := func(name, value string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(value), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	ok := write("ok", "session-value\n", 0600)
	got, err := readSessionFile(ok)
	if err != nil || string(got) != "session-value" {
		t.Fatalf("0600 session file refused: %q %v", got, err)
	}
	if got, err = readSessionFile(write("ro", "session-value", 0400)); err != nil || string(got) != "session-value" {
		t.Fatal("0400 session file refused", err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(ok, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{
		"0644":     write("world", "session-value", 0644),
		"0640":     write("group", "session-value", 0640),
		"symlink":  link,
		"missing":  filepath.Join(dir, "absent"),
		"dir":      filepath.Join(dir, "sub"),
		"empty":    write("empty", "\n", 0600),
		"too big":  write("big", strings.Repeat("x", 4097), 0600),
		"relative": "bw-session",
		"nul":      write("nul", "a\x00b", 0600),
	} {
		if v, err := readSessionFile(path); err == nil {
			t.Errorf("%s session file accepted: %q", name, v)
		}
	}
}

// review-environ-probe: os.Unsetenv cannot remove BW_SESSION from
// /proc/<pid>/environ, so the service must never use the environment value.
func TestBitwardenSessionNeverFromEnvironment(t *testing.T) {
	out := filepath.Join(t.TempDir(), "digest")
	fakeSink(t, "bw", `/bin/cat >/dev/null
printf %s "$BW_SESSION" | /usr/bin/sha256sum > `+out+"\n")
	t.Setenv("BW_SESSION", "env-session-must-not-be-used")
	if !DropEnvSession() {
		t.Fatal("BW_SESSION in env must be reported")
	}
	if _, ok := os.LookupEnv("BW_SESSION"); ok {
		t.Fatal("BW_SESSION left in the Go environment for children")
	}
	if DropEnvSession() {
		t.Fatal("second call must find nothing")
	}
	t.Setenv("BW_SESSION", "env-session-must-not-be-used")
	d, k := testDeskConfig(t, "bitwarden_session_file = "+strconvQuote(sessionFile(t, "file-session"))+"\n", "")
	d.helpers = resolveHelpers()
	c := openTest(t, d, Request{Type: "secret", Sink: "bitwarden", Title: "New login"})
	if err := answerSecret(t, d, func(b []byte) string { return sign(t, k, b) }, c, "value"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256([]byte("file-session"))
	if got := strings.Fields(string(raw)); len(got) == 0 || got[0] != hex.EncodeToString(want[:]) {
		t.Fatalf("bw did not get the session file value: %s", raw)
	}
	// No file configured: fail closed, never fall back to the environment.
	if err := os.Remove(out); err != nil {
		t.Fatal(err)
	}
	d2, k2 := testDeskConfig(t, "", "")
	d2.helpers = resolveHelpers()
	c2 := openTest(t, d2, Request{Type: "secret", Sink: "bitwarden", Title: "New login"})
	if err := answerSecret(t, d2, func(b []byte) string { return sign(t, k2, b) }, c2, "value"); !errors.Is(err, ErrSink) {
		t.Fatalf("bitwarden without a session file must fail closed: %v", err)
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("bw ran without a session file")
	}
}

func TestReadableItemNames(t *testing.T) {
	d, k := testDesk(t)
	title := strings.Repeat("é", 150)
	c := openTest(t, d, Request{Type: "secret", Sink: "keychain", Title: title})
	want := "agent-deck card-" + c.ID + ": " + strings.Repeat("é", 100)
	if c.Name != want {
		t.Fatalf("name %q, want %q", c.Name, want)
	}
	var gotAccount, gotLabel string
	d.store = func(_ context.Context, sink, account, label string, _ []byte) (string, error) {
		gotAccount, gotLabel = account, label
		return sink + ":" + account, nil
	}
	if err := answerSecret(t, d, func(b []byte) string { return sign(t, k, b) }, c, "v"); err != nil {
		t.Fatal(err)
	}
	out, _ := d.Do("alice-token", Request{Action: "status", ID: c.ID})
	if gotAccount != "card-"+c.ID || gotLabel != want || out.(Result).SecretRef != "keychain:card-"+c.ID {
		t.Fatal(gotAccount, gotLabel, out)
	}
}

func TestTemplateLabel(t *testing.T) {
	d, _ := testDesk(t)
	tpl := openTest(t, d, Request{Type: "publish", Fields: map[string]string{"project": "docs"}})
	plain := openTest(t, d, Request{Type: "approve", Title: "Publish docs?"})
	if tpl.Template != "publish" || plain.Template != "" {
		t.Fatal(tpl.Template, plain.Template)
	}
	raw, _ := json.Marshal(d.Inbox())
	if strings.Count(string(raw), `"template":`) != 1 || !strings.Contains(string(raw), `"template":"publish"`) {
		t.Fatalf("inbox JSON: %s", raw)
	}
}

func TestBuiltinKindsPerSession(t *testing.T) {
	d, _ := testDeskConfig(t, "", `
[builtin_kinds]
alice = []
bob = ["approve"]
`)
	try := func(token string, r Request) error {
		r.Action, r.Timeout = "open", time.Minute
		_, err := d.Do(token, r)
		return err
	}
	if err := try("alice-token", Request{Type: "approve", Title: "x"}); !errors.Is(err, ErrDenied) {
		t.Fatal("alice is limited to templates", err)
	}
	if err := try("alice-token", Request{Type: "publish", Fields: map[string]string{"project": "p"}}); err != nil {
		t.Fatal(err)
	}
	if err := try("bob-token", Request{Type: "approve", Title: "x"}); err != nil {
		t.Fatal(err)
	}
	for _, r := range []Request{{Type: "pick-one", Title: "x", Options: []string{"a", "b"}}, {Type: "secret", Sink: "keychain", Title: "x"}} {
		if err := try("bob-token", r); !errors.Is(err, ErrDenied) {
			t.Fatal("bob may only ask approve", r.Type, err)
		}
	}
	for _, bad := range []string{"[builtin_kinds]\nmallory = []\n", "[builtin_kinds]\nbob = [\"exec\"]\n", "[builtin_kinds]\nbob = [\"approve\", \"approve\"]\n"} {
		if _, err := loadForTest(t, bad); err == nil {
			t.Errorf("bad builtin_kinds accepted: %s", bad)
		}
	}
}

// loadForTest returns Load's error for a config with alice/bob sessions plus tables.
func loadForTest(t *testing.T, tables string) (*Desk, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cards.toml")
	cfg := fmt.Sprintf("[sessions]\nalice=\"%x\"\nbob=\"%x\"\n", sha256.Sum256([]byte("alice-token")), sha256.Sum256([]byte("bob-token"))) + tables
	if err := os.WriteFile(path, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	return Load(path, testKey(t))
}

func testKey(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(pub)
}

func TestLoadRejectsRelativeSessionFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cards.toml")
	cfg := fmt.Sprintf("bitwarden_session_file = \"relative/file\"\n[sessions]\nalice=\"%x\"\n", sha256.Sum256([]byte("alice-token")))
	if err := os.WriteFile(path, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path, testKey(t)); err == nil {
		t.Fatal("relative bitwarden_session_file accepted")
	}
}

func TestPerSessionCaps(t *testing.T) {
	d, k := testDesk(t)
	d.limits["alice"] = rate.NewLimiter(rate.Inf, 0)
	var first Card
	for i := range 64 {
		c := openTest(t, d, Request{Type: "approve", Title: "x"})
		if i == 0 {
			first = c
		}
	}
	if _, err := d.Do("alice-token", Request{Action: "open", Type: "approve", Title: "x", Timeout: time.Minute}); !errors.Is(err, errRate) {
		t.Fatal("65th entry for one session accepted", err)
	}
	if _, err := d.Do("bob-token", Request{Action: "open", Type: "approve", Title: "x", Timeout: time.Minute}); err != nil {
		t.Fatal("other session blocked", err)
	}
	// A finished entry makes room: the oldest finished result is dropped.
	b, _ := json.Marshal(answer{ID: first.ID, Nonce: first.Nonce, State: "approved"})
	if err := d.Answer(t.Context(), b, sign(t, k, b)); err != nil {
		t.Fatal(err)
	}
	openTest(t, d, Request{Type: "approve", Title: "x"})

	// Pending wire size: 256 KiB per session.
	d, _ = testDesk(t)
	d.limits["alice"] = rate.NewLimiter(rate.Inf, 0)
	big := strings.Repeat("😀", 4096)
	opened := 0
	for range 64 {
		if _, err := d.Do("alice-token", Request{Action: "open", Type: "approve", Title: "x", Detail: big, Timeout: time.Minute}); err != nil {
			if !errors.Is(err, errRate) {
				t.Fatal(err)
			}
			break
		}
		opened++
	}
	if opened == 0 || opened*len(big) > 256<<10 {
		t.Fatalf("per-session pending size cap not enforced: %d cards", opened)
	}
	if _, err := d.Do("bob-token", Request{Action: "open", Type: "approve", Title: "x", Detail: big, Timeout: time.Minute}); err != nil {
		t.Fatal("other session blocked by size cap", err)
	}
}

func TestWrongCapabilityThrottle(t *testing.T) {
	d, _ := testDesk(t)
	for i := range 10 {
		if _, err := d.Do(fmt.Sprintf("wrong-%d", i), Request{Action: "list"}); !errors.Is(err, ErrDenied) {
			t.Fatal(i, err)
		}
	}
	if _, err := d.Do("wrong-x", Request{Action: "list"}); !errors.Is(err, ErrThrottled) {
		t.Fatal("wrong capabilities are not throttled", err)
	}
	if _, err := d.Do("alice-token", Request{Action: "list"}); err != nil {
		t.Fatal("valid capability throttled", err)
	}
}

func TestSinkSurvivesClientDisconnect(t *testing.T) {
	d, k := testDesk(t)
	c := openTest(t, d, Request{Type: "secret", Sink: "bitwarden", Title: "Slow"})
	started, finished := make(chan struct{}), make(chan error, 1)
	d.store = func(ctx context.Context, sink, account, _ string, _ []byte) (string, error) {
		close(started)
		select {
		case <-ctx.Done():
			finished <- ctx.Err()
			return "", ErrSink
		case <-time.After(300 * time.Millisecond):
		}
		if _, ok := ctx.Deadline(); !ok {
			finished <- errors.New("sink write has no own deadline")
			return "", ErrSink
		}
		finished <- nil
		return sink + ":" + account, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	b, _ := json.Marshal(answer{ID: c.ID, Nonce: c.Nonce, State: "approved", Secret: []byte("v")})
	done := make(chan error, 1)
	go func() { done <- d.Answer(ctx, b, sign(t, k, b)) }()
	<-started
	cancel() // the phone gave up
	if err := <-finished; err != nil {
		t.Fatal("sink write killed by the client disconnect:", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	out, _ := d.Do("alice-token", Request{Action: "status", ID: c.ID})
	if out.(Result).State != "approved" {
		t.Fatal(out)
	}
}
