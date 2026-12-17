package cards

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The private PATH contains only this fake. No vault or OS keychain is used.
// It returns the absolute path of the fake helper.
func fakeSink(t *testing.T, binary, script string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("HOME", dir)
	path := filepath.Join(dir, binary)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nset -eu\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

// sessionFile writes an owner-only Bitwarden session file and returns its path.
func sessionFile(t *testing.T, value string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bw-session")
	if err := os.WriteFile(path, []byte(value+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

// sinkDesk is a separate-account desk whose helpers are resolved from the
// current (fake) PATH.
func sinkDesk(t *testing.T, session string) *Desk {
	t.Helper()
	top := ""
	if session != "" {
		top = "bitwarden_session_file = " + strconvQuote(session) + "\n"
	}
	d, _ := testDeskConfig(t, top, "")
	d.helpers = resolveHelpers()
	return d
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestSinkBitwarden(t *testing.T) {
	t.Setenv("BITWARDENCLI_DEBUG", "true")
	t.Setenv("BW_PASSWORD", "unused")
	const password = "test\n\"地球\\"
	item := []byte(`{"type":1,"name":"agent-deck card-X: Fixture","login":{"password":"test\n\"地球\\"}}`)
	if !json.Valid(item) {
		t.Fatal("invalid fixture")
	}
	fakeSink(t, "bw", `
[ "$*" = "create item --quiet --nointeraction" ]
[ "$BW_SESSION" = "fixture-session" ]
[ -z "${BITWARDENCLI_DEBUG-}${BW_PASSWORD-}" ]
[ "$(/bin/cat)" = "`+base64.StdEncoding.EncodeToString(item)+`" ]
echo '{"id":"untrusted-output"}'
`)
	d := sinkDesk(t, sessionFile(t, "fixture-session"))
	if !filepath.IsAbs(d.helpers.bw) {
		t.Fatalf("helper not resolved to an absolute path: %q", d.helpers.bw)
	}
	v := []byte(password)
	ref, err := d.storeSecret(t.Context(), "bitwarden", "card-X", "agent-deck card-X: Fixture", v)
	if err != nil || ref != "bitwarden:card-X" || !bytes.Equal(v, make([]byte, len(v))) {
		t.Fatal("expected only a public item reference and a wiped input", ref, err)
	}
}

func TestSinkKeychain(t *testing.T) {
	const input = "sample \n\"x\\"
	t.Setenv("BW_SESSION", "unrelated")
	for _, tc := range []struct {
		os, bin, args, stdin string
	}{
		{"linux", "secret-tool", "store --label=agent-deck card-demo: Title service agent-deck.cards account card-demo", input},
		{"darwin", "security", "-i", `add-generic-password -s agent-deck.cards -a "card-demo" -l "agent-deck card-demo: Title" -T "" -X ` + hex.EncodeToString([]byte(input))},
	} {
		t.Run(tc.os, func(t *testing.T) {
			bin := fakeSink(t, tc.bin, `
[ "$*" = "`+tc.args+`" ]
[ -z "${BW_SESSION-}" ]
[ "$(/bin/cat)" = '`+tc.stdin+`' ]
`)
			if err := storeKeychain(t.Context(), tc.os, bin, "card-demo", "agent-deck card-demo: Title", []byte(input)); err != nil {
				t.Fatal(err)
			}
			if runtime.GOOS == tc.os {
				d := sinkDesk(t, "")
				ref, err := d.storeSecret(t.Context(), "keychain", "card-demo", "agent-deck card-demo: Title", []byte(input))
				if err != nil || ref != "keychain:card-demo" {
					t.Fatal("unexpected keychain ref", ref, err)
				}
			}
		})
	}
}

func TestSinkFailure(t *testing.T) {
	if !ValidSink("bitwarden") || !ValidSink("keychain") || ValidSink("shell") {
		t.Fatal("only built-in sinks should be available")
	}
	fakeSink(t, "bw", "/bin/cat >&2\necho fixture-value\nexit 1\n")
	d := sinkDesk(t, sessionFile(t, "fixture-session"))
	check := func(ctx context.Context, sink, account, input string) {
		t.Helper()
		v := []byte(input)
		ref, err := d.storeSecret(ctx, sink, account, "agent-deck "+account+": x", v)
		if err == nil || ref != "" || strings.Contains(err.Error(), "fixture-value") || !bytes.Equal(v, make([]byte, len(v))) {
			t.Fatal("expected a safe failure and a wiped input")
		}
	}
	check(t.Context(), "bitwarden", "card-demo", "fixture-value")
	fakeSink(t, "bw", "exit 0")
	d.helpers = resolveHelpers()
	check(t.Context(), "bitwarden", "a\nb", "fixture-value")
	check(t.Context(), "bitwarden", "card-demo", "")
	check(t.Context(), "bitwarden", "card-demo", "\xff")
	check(t.Context(), "shell", "card-demo", "fixture-value")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	check(ctx, "bitwarden", "card-demo", "fixture-value")
	// No session file configured: fail closed even with a session in env.
	t.Setenv("BW_SESSION", "env-session")
	d.sessionFile = ""
	check(t.Context(), "bitwarden", "card-demo", "fixture-value")
	// A helper that is not on the startup PATH is never searched for later.
	d.helpers.bw = ""
	check(t.Context(), "bitwarden", "card-demo", "fixture-value")
	bin := fakeSink(t, "security", "echo 'refused' >&2\nexit 0\n")
	if storeKeychain(t.Context(), "darwin", bin, "card-demo", "x", []byte("fixture-value")) == nil {
		t.Fatal("interactive command errors must fail closed")
	}
	bin = fakeSink(t, "security", "exit 0")
	if storeKeychain(t.Context(), "darwin", bin, "card-demo", "x", bytes.Repeat([]byte("X"), 2048)) == nil {
		t.Fatal("overlong command must not be sent")
	}
	if storeKeychain(t.Context(), "linux", "", "card-demo", "x", []byte("v")) == nil {
		t.Fatal("unresolved helper must fail closed")
	}
}
