package web

import (
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
)

// Follow-up to #3665: gaps found in review of the push SSRF guard.

// ISATAP (RFC 5214) interface IDs wrap an IPv4 address under any /64:
// 0:5efe:a.b.c.d, 200:5efe:a.b.c.d (u bit) and the g-bit forms 100: and
// 300:. Through an ISATAP tunnel they reach that IPv4 host.
func TestPublicPushAddr_RefusesISATAPWithNonPublicIPv4(t *testing.T) {
	prefixes := []string{"2a02:1234:5678:9abc", "2607:f8b0:4004:800", "2001:470:1:2"}
	iids := []string{"0:5efe", "200:5efe", "100:5efe", "300:5efe"}
	v4s := []string{"a00:1", "c0a8:101", "7f00:1", "a9fe:a9fe", "6440:1", "ac10:1"}
	for _, p := range prefixes {
		for _, iid := range iids {
			for _, v4 := range v4s {
				a := p + ":" + iid + ":" + v4
				if publicPushAddr(netip.MustParseAddr(a)) {
					t.Errorf("ISATAP %s accepted as a public push address", a)
				}
			}
		}
	}
	// An ISATAP ID wrapping a public IPv4 address, and a lookalike whose
	// IID is not ISATAP, stay public.
	for _, a := range []string{
		"2a02:1234:5678:9abc:0:5efe:808:808",
		"2a02:1234:5678:9abc:400:5efe:a00:1",
		"2a02:1234:5678:9abc:0:5eff:a00:1",
	} {
		if !publicPushAddr(netip.MustParseAddr(a)) {
			t.Errorf("%s refused", a)
		}
	}
	if err := validatePushEndpoint("https://[2a02:1234:5678:9abc:0:5efe:a00:1]/x"); err == nil {
		t.Error("ISATAP push endpoint accepted at subscribe time")
	}
	if err := pushDialControl("tcp6", "[2a02:1234:5678:9abc:200:5efe:c0a8:101]:443", nil); err == nil {
		t.Error("ISATAP dial address accepted")
	}
}

// IANA special-purpose ranges that were missing from the deny list.
func TestPublicPushAddr_RefusesMoreSpecialPurposeRanges(t *testing.T) {
	for _, tc := range []struct{ addr, why string }{
		{"192.88.99.1", "deprecated 6to4 relay anycast 192.88.99.0/24"},
		{"192.88.99.2", "6a44 relay anycast 192.88.99.2/32"},
		{"192.31.196.1", "AS112-v4 192.31.196.0/24"},
		{"192.52.193.1", "AMT 192.52.193.0/24"},
		{"192.175.48.1", "direct delegation AS112 192.175.48.0/24"},
		{"::ffff:192.88.99.1", "IPv4-mapped 6to4 relay anycast"},
		{"2620:4f:8000::1", "AS112-v6 2620:4f:8000::/48"},
		{"5f00::1", "SRv6 SIDs 5f00::/16"},
		{"5f00:ffff::1", "top of 5f00::/16"},
		{"100:0:0:1::1", "dummy IPv6 prefix 100:0:0:1::/64"},
	} {
		if publicPushAddr(netip.MustParseAddr(tc.addr)) {
			t.Errorf("%s (%s) accepted as a public push address", tc.addr, tc.why)
		}
	}
	for _, a := range []string{"192.88.98.1", "192.175.49.1", "2620:4f:8001::1", "5e00::1", "100:0:0:2::1"} {
		if !publicPushAddr(netip.MustParseAddr(a)) {
			t.Errorf("neighbour address %s refused", a)
		}
	}
}

func TestValidatePushEndpoint_RefusesLocalhostNameForms(t *testing.T) {
	for _, ep := range []string{
		"https://localhost../x",
		"https://localhost.../x",
		"https://LOCALHOST../x",
		"https://LocalHost.../x",
		"https://foo.localhost../x",
		"https://a..localhost/x",
		"https://a..localhost../x",
		"https://localhost.localdomain/x",
		"https://localhost.localdomain./x",
		"https://localhost6/x",
		"https://localhost4.localdomain4/x",
		"https://ip6-localhost/x",
		"https://IP6-LOOPBACK./x",
		"https://127.0.0.1../x",
		"https://./x",
		"https://../x",
	} {
		if err := validatePushEndpoint(ep); err == nil {
			t.Errorf("%s accepted", ep)
		}
	}
	for _, ep := range []string{
		"https://localhost.example.com/x",
		"https://notlocalhost/x",
		"https://mylocalhost.example/x",
	} {
		if err := validatePushEndpoint(ep); err != nil {
			t.Errorf("%s refused: %v", ep, err)
		}
	}
}

// Real push services must stay accepted, by name and by their addresses.
func TestValidatePushEndpoint_AcceptsLegitPushServices(t *testing.T) {
	for _, ep := range []string{
		"https://fcm.googleapis.com/fcm/send/abc:APA91b",
		"https://fcm.googleapis.com./fcm/send/abc",
		"https://updates.push.services.mozilla.com/wpush/v2/gAAAAAB",
		"https://web.push.apple.com/QGuR2x",
		"https://ntfy.example.org:8443/up123", // self-hosted, any port
	} {
		if err := validatePushEndpoint(ep); err != nil {
			t.Errorf("%s refused: %v", ep, err)
		}
	}
	for _, a := range []string{
		"142.250.80.10", "2607:f8b0:4004:c1b::5f", // Google
		"34.117.237.239", "2600:1901:0:9f8d::", // Mozilla (GCP)
		"17.188.143.1", "2620:149:a44::1", // Apple
	} {
		if !publicPushAddr(netip.MustParseAddr(a)) {
			t.Errorf("push service address %s refused", a)
		}
	}
}

func writePushStoreFile(t *testing.T, subs []any) *pushSubscriptionFileStore {
	t.Helper()
	path := filepath.Join(t.TempDir(), pushSubscriptionsFileName)
	raw, err := json.Marshal(map[string]any{"updatedAt": "2026-12-18T00:00:00Z", "subscriptions": subs})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return &pushSubscriptionFileStore{path: path}
}

func storedSub(ep string) map[string]any {
	return map[string]any{"endpoint": ep, "keys": map[string]any{"p256dh": "k1", "auth": "k2"}}
}

// Stored subscriptions are re-validated when the file is loaded: an entry
// the subscribe-time rules refuse is left out (and dropped on the next
// write), the rest still load.
func TestPushSubscriptionFileStore_RevalidatesOnLoad(t *testing.T) {
	const good = "https://fcm.googleapis.com/fcm/send/ok"
	store := writePushStoreFile(t, []any{
		storedSub("http://fcm.googleapis.com/fcm/send/plain"),
		storedSub("https://127.0.0.1:18433/hook"),
		storedSub("https://localhost../hook"),
		storedSub("https://[2a02:1234:5678:9abc:0:5efe:a00:1]/hook"),
		storedSub(good),
	})
	ctx := context.Background()
	subs, err := store.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(subs) != 1 || subs[0].Endpoint != good {
		t.Fatalf("List kept unsafe stored subscriptions: %+v", subs)
	}
	if n, err := store.Count(ctx); err != nil || n != 1 {
		t.Fatalf("Count = %d, %v; want 1", n, err)
	}
	const good2 = "https://web.push.apple.com/abc"
	if err := store.Upsert(ctx, pushSubscription{Endpoint: good2, Keys: pushSubscriptionKeys{P256DH: "a", Auth: "b"}}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	raw, _ := os.ReadFile(store.path)
	var onDisk pushSubscriptionFile
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatal(err)
	}
	if len(onDisk.Subscriptions) != 2 {
		t.Fatalf("file after write holds %d subscriptions, want 2: %s", len(onDisk.Subscriptions), raw)
	}
}

// A malformed entry must not take the whole store down (refuse and log,
// never fail every send).
func TestPushSubscriptionFileStore_MalformedEntrySkippedOnLoad(t *testing.T) {
	const good = "https://updates.push.services.mozilla.com/wpush/v2/ok"
	store := writePushStoreFile(t, []any{
		map[string]any{"endpoint": 123, "keys": "nope"},
		"not an object",
		nil,
		storedSub(good),
	})
	subs, err := store.List(context.Background())
	if err != nil {
		t.Fatalf("one malformed entry failed the whole load: %v", err)
	}
	if len(subs) != 1 || subs[0].Endpoint != good {
		t.Fatalf("List = %+v, want only %s", subs, good)
	}
}
