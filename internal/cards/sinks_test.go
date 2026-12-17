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
func fakeSink(t *testing.T, binary, script string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("HOME", dir)
	if err := os.WriteFile(filepath.Join(dir, binary), []byte("#!/bin/sh\nset -eu\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
}

func fakeSession(t *testing.T, key string) {
	t.Helper()
	previous := vault
	vault = new(vaultSession)
	t.Cleanup(func() { vault = previous })
	t.Setenv("BW_SESSION", key)
	CaptureSession()
	CaptureSession()
	if _, ok := os.LookupEnv("BW_SESSION"); ok {
		t.Fatal("session left in environment")
	}
}

func TestSinkBitwarden(t *testing.T) {
	fakeSession(t, "fixture-session")
	t.Setenv("BITWARDENCLI_DEBUG", "true")
	t.Setenv("BW_PASSWORD", "unused")
	const password = "test\n\"地球\\"
	item := []byte(`{"type":1,"name":"fixture","login":{"password":"test\n\"地球\\"}}`)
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
	v := []byte(password)
	ref, err := StoreSecret(t.Context(), "bitwarden", "fixture", v)
	if err != nil || ref != "bitwarden:fixture" || !bytes.Equal(v, make([]byte, len(v))) {
		t.Fatal("expected only a public item name and a wiped input")
	}
}

func TestSinkKeychain(t *testing.T) {
	const input = "sample \n\"x\\"
	t.Setenv("BW_SESSION", "unrelated")
	for _, tc := range []struct {
		os, bin, args, stdin string
	}{
		{"linux", "secret-tool", "store --label=Agent Deck: demo service agent-deck.cards account demo", input},
		{"darwin", "security", "-i", `add-generic-password -s agent-deck.cards -a "demo" -T "" -X ` + hex.EncodeToString([]byte(input))},
	} {
		t.Run(tc.os, func(t *testing.T) {
			fakeSink(t, tc.bin, `
[ "$*" = "`+tc.args+`" ]
[ -z "${BW_SESSION-}" ]
[ "$(/bin/cat)" = '`+tc.stdin+`' ]
`)
			if err := storeKeychain(t.Context(), tc.os, "demo", []byte(input)); err != nil {
				t.Fatal(err)
			}
			if runtime.GOOS == tc.os {
				ref, err := StoreSecret(t.Context(), "keychain", "demo", []byte(input))
				if err != nil || ref != "keychain:demo" {
					t.Fatal("unexpected keychain ref")
				}
			}
		})
	}
}

func TestSinkFailure(t *testing.T) {
	if !ValidSink("bitwarden") || !ValidSink("keychain") || ValidSink("shell") {
		t.Fatal("only built-in sinks should be available")
	}
	fakeSession(t, "fixture-session")
	fakeSink(t, "bw", "/bin/cat >&2\necho fixture-value\nexit 1\n")
	check := func(ctx context.Context, sink, name, input string) {
		t.Helper()
		v := []byte(input)
		ref, err := StoreSecret(ctx, sink, name, v)
		if err == nil || ref != "" || strings.Contains(err.Error(), "fixture-value") || !bytes.Equal(v, make([]byte, len(v))) {
			t.Fatal("expected a safe failure and a wiped input")
		}
	}
	check(t.Context(), "bitwarden", "demo", "fixture-value")
	fakeSink(t, "bw", "exit 0")
	check(t.Context(), "bitwarden", "a\nb", "fixture-value")
	check(t.Context(), "bitwarden", "demo", "")
	check(t.Context(), "bitwarden", "demo", "\xff")
	check(t.Context(), "shell", "demo", "fixture-value")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	check(ctx, "bitwarden", "demo", "fixture-value")
	fakeSession(t, "")
	check(t.Context(), "bitwarden", "demo", "fixture-value")
	fakeSink(t, "security", "echo 'refused' >&2\nexit 0\n")
	if storeKeychain(t.Context(), "darwin", "demo", []byte("fixture-value")) == nil {
		t.Fatal("interactive command errors must fail closed")
	}
	fakeSink(t, "security", "exit 0")
	if storeKeychain(t.Context(), "darwin", "demo", bytes.Repeat([]byte("X"), 2048)) == nil {
		t.Fatal("overlong command must not be sent")
	}
}
