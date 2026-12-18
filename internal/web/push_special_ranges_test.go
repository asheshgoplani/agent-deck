package web

import (
	"net/netip"
	"testing"
)

// Codex round 3 (W-4): the deny list missed the IETF special-purpose block
// 2001::/23 (Teredo 2001::/32 wraps an IPv4 address) and IPv4-compatible
// ::/96. This pins every non-public IPv6 range the push guard must refuse,
// including the ones already covered, so none of them regresses.
func TestPublicPushAddr_RefusesSpecialPurposeIPv6(t *testing.T) {
	for _, tc := range []struct{ addr, why string }{
		{"2001::1", "2001::/23 IETF special purpose"},
		{"2001:0:4136:e378:8000:63bf:3fff:fdd2", "Teredo 2001::/32"},
		{"2001:2::1", "2001::/23 benchmarking"},
		{"2001:10::1", "2001::/23 ORCHID"},
		{"2001:1ff:ffff::1", "top of 2001::/23"},
		{"::7f00:1", "IPv4-compatible ::/96 (127.0.0.1)"},
		{"::c0a8:101", "IPv4-compatible ::/96 (192.168.1.1)"},
		{"::ffff:0:a00:1", "IPv4-translated ::ffff:0:0:0/96 (10.0.0.1)"},
		{"100::1", "discard-only 100::/64"},
		{"64:ff9b::a00:1", "NAT64 64:ff9b::/96 (10.0.0.1)"},
		{"64:ff9b::7f00:1", "NAT64 64:ff9b::/96 (127.0.0.1)"},
		{"fc00::1", "unique local fc00::/7"},
		{"fd12:3456::1", "unique local fc00::/7"},
		{"fe80::1", "link local fe80::/10"},
		{"febf::1", "top of fe80::/10"},
		{"::ffff:127.0.0.1", "IPv4-mapped loopback"},
		{"::ffff:169.254.169.254", "IPv4-mapped link local"},
	} {
		if publicPushAddr(netip.MustParseAddr(tc.addr)) {
			t.Errorf("%s (%s) accepted as a public push address", tc.addr, tc.why)
		}
	}
	for _, a := range []string{
		"2607:f8b0:4004:800::200e", // a real push service range
		"2001:4860:4860::8888",     // 2001:4860::/32, outside 2001::/23
		"2a00:1450:4001:82a::200a",
	} {
		if !publicPushAddr(netip.MustParseAddr(a)) {
			t.Errorf("global unicast %s refused", a)
		}
	}
}

func TestPublicPushAddr_RefusesZonedIPv6(t *testing.T) {
	for _, addr := range []string{
		"64:ff9b::7f00:1%eth0",
		"2002:7f00:1::1%eth0",
		"2001::1%eth0",
		"::7f00:1%eth0",
		"::ffff:0:a00:1%eth0",
		"fec0::1%eth0",
		"2607:f8b0:4004:800::200e%eth0",
	} {
		if publicPushAddr(netip.MustParseAddr(addr)) {
			t.Errorf("%s accepted as a public push address", addr)
		}
	}
	if err := validatePushEndpoint("https://[64:ff9b::7f00:1%25eth0]/x"); err == nil {
		t.Error("zoned NAT64 push endpoint accepted")
	}
	if err := pushDialControl("tcp6", "[64:ff9b::7f00:1%eth0]:443", nil); err == nil {
		t.Error("zoned NAT64 dial address accepted")
	}
}
