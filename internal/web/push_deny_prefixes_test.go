package web

import (
	"net/netip"
	"reflect"
	"testing"
)

// [web] push_deny_prefixes: opt-in, default-off extra deny prefixes, for a
// network-specific NAT64 prefix (RFC 6052) the static list cannot know.
func TestPushExtraDenyPrefixes_NetworkSpecificNAT64(t *testing.T) {
	t.Cleanup(func() { setPushExtraDenyPrefixes(nil) })
	const nsp = "64:ff9b:2::a00:1" // 10.0.0.1 under an operator prefix
	setPushExtraDenyPrefixes(nil)
	if !publicPushAddr(netip.MustParseAddr(nsp)) {
		t.Fatalf("%s refused with no extra prefixes: the default must add nothing", nsp)
	}
	setPushExtraDenyPrefixes([]netip.Prefix{netip.MustParsePrefix("64:ff9b:2::/96"), netip.MustParsePrefix("203.1.0.0/16")})
	if publicPushAddr(netip.MustParseAddr(nsp)) {
		t.Errorf("%s accepted under a configured deny prefix", nsp)
	}
	for _, a := range []string{"203.1.2.3", "::ffff:203.1.2.3"} {
		if publicPushAddr(netip.MustParseAddr(a)) {
			t.Errorf("%s accepted under configured 203.1.0.0/16", a)
		}
	}
	if err := validatePushEndpoint("https://[64:ff9b:2::a00:1]/x"); err == nil {
		t.Error("endpoint under a configured deny prefix accepted at subscribe time")
	}
	if err := pushDialControl("tcp6", "[64:ff9b:2::c0a8:101]:443", nil); err == nil {
		t.Error("dial under a configured deny prefix accepted")
	}
	if !publicPushAddr(netip.MustParseAddr("2607:f8b0:4004:800::200e")) {
		t.Error("unrelated public address refused")
	}
}

func TestParsePushDenyPrefixes(t *testing.T) {
	got, refused := ParsePushDenyPrefixes([]string{
		" 64:ff9b:2::/96 ",
		"10.9.1.7/16",
		"2001:db9::1",
		"198.51.100.7",
		"::ffff:10.0.0.0/104",
		"",
		"nope",
		"fe80::1%eth0",
		"::ffff:0:0/80",
		"10.0.0.0/33",
	})
	want := []netip.Prefix{
		netip.MustParsePrefix("64:ff9b:2::/96"),
		netip.MustParsePrefix("10.9.0.0/16"),
		netip.MustParsePrefix("2001:db9::1/128"),
		netip.MustParsePrefix("198.51.100.7/32"),
		netip.MustParsePrefix("10.0.0.0/8"),
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("prefixes = %v, want %v", got, want)
	}
	if len(refused) != 4 {
		t.Errorf("refused = %q, want 4 entries", refused)
	}
}
