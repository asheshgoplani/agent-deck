package web

import (
	"strings"
	"testing"
)

// Codex round 4 (W-3): --insecure-bind is documented as allowing a
// non-loopback bind with NO token. It must not also wave through a weak
// token: `--listen 0.0.0.0:8420 --token secret --insecure-bind` would serve
// an owner token anyone on the network can guess.
func TestCheckBindSecurity_InsecureBindStillRefusesWeakToken(t *testing.T) {
	for _, listen := range []string{"0.0.0.0:8420", "[::]:8420", "192.0.2.5:8420"} {
		err := CheckBindSecurity(listen, "secret", true)
		if err == nil {
			t.Fatalf("%s with --insecure-bind and weak token \"secret\": expected refusal", listen)
		}
		if !strings.Contains(err.Error(), "--token-file") {
			t.Errorf("refusal should point at --token-file, got %v", err)
		}
	}
	// What the flag is for still works: no token at all, or a strong one.
	if err := CheckBindSecurity("0.0.0.0:8420", "", true); err != nil {
		t.Errorf("--insecure-bind without a token: %v", err)
	}
	if err := CheckBindSecurity("0.0.0.0:8420", strongTestToken, true); err != nil {
		t.Errorf("--insecure-bind with a strong token: %v", err)
	}
	// Loopback keeps accepting any token, with or without the flag.
	if err := CheckBindSecurity("127.0.0.1:8420", "secret", true); err != nil {
		t.Errorf("loopback with a short token and --insecure-bind: %v", err)
	}
}
