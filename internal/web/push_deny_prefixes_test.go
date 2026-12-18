package web

import (
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// startPushServiceWithWebConfig writes config.toml with the given [web] section under
// a temp HOME and starts a push service, which reads push_deny_prefixes.
func startPushServiceWithWebConfig(t *testing.T, webSection string) {
	t.Helper()
	path, err := session.GetUserConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("[web]\n"+webSection+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	session.ClearUserConfigCache()
	svc, err := newPushService(Config{Profile: "_test", PushVAPIDPublicKey: "pub", PushVAPIDPrivateKey: "priv"}, nil)
	if err != nil || svc == nil {
		t.Fatalf("newPushService: %v, %v", svc, err)
	}
}

// [web] push_deny_prefixes: opt-in, default-off extra deny prefixes, for a
// network-specific NAT64 prefix (RFC 6052) the static list cannot know.
func TestPushDenyPrefixesConfig_NetworkSpecificNAT64(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Cleanup(session.ClearUserConfigCache)

	const nsp = "64:ff9b:2::a00:1" // 10.0.0.1 under an operator prefix
	startPushServiceWithWebConfig(t, "")
	if !publicPushAddr(netip.MustParseAddr(nsp)) {
		t.Fatalf("%s refused with no push_deny_prefixes: the default must add nothing", nsp)
	}

	startPushServiceWithWebConfig(t, `push_deny_prefixes = ["64:ff9b:2::/96", "nope", "fe80::1%eth0", "10.9.1.7/16", "8.8.4.4", "::ffff:203.1.0.0/112", "::ffff:0:0/80"]`)
	// Reset to the default for the tests that follow.
	t.Cleanup(func() { startPushServiceWithWebConfig(t, "") })

	for _, a := range []string{nsp, "64:ff9b:2::c0a8:101", "8.8.4.4", "203.1.2.3", "::ffff:203.1.2.3"} {
		if publicPushAddr(netip.MustParseAddr(a)) {
			t.Errorf("%s accepted under a configured deny prefix", a)
		}
	}
	if err := validatePushEndpoint("https://[64:ff9b:2::a00:1]/x"); err == nil {
		t.Error("endpoint under a configured deny prefix accepted at subscribe time")
	}
	if err := pushDialControl("tcp6", "[64:ff9b:2::c0a8:101]:443", nil); err == nil {
		t.Error("dial under a configured deny prefix accepted")
	}
	// Bad entries are skipped, not fatal; neighbours stay public.
	for _, a := range []string{"8.8.4.5", "203.2.0.1", "64:ff9b:3::a00:1", "2607:f8b0:4004:800::200e"} {
		if !publicPushAddr(netip.MustParseAddr(a)) {
			t.Errorf("%s refused, outside every configured prefix", a)
		}
	}
}
