package web

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// Push endpoint guard (W-4). The subscription endpoint comes from an
// authenticated web caller, and the server POSTs to it. Without a guard that
// is a blind SSRF into loopback and the LAN. Two checks apply:
//   - at subscribe time, the endpoint must be an https URL without userinfo
//     whose host is a name (not "localhost") or a public IP;
//   - at dial time, the resolved address must be public (pushDialAllowed),
//     so a name that resolves or rebinds to a private address is refused.
//
// There is no allowlist of push services: self-hosted push (UnifiedPush,
// ntfy) is legitimate. The push client also ignores HTTP(S)_PROXY, since a
// proxy would make the dial check meaningless.

// maxPushBodyBytes bounds the push subscribe, unsubscribe and presence
// bodies. A subscription is well under 1 KiB.
const maxPushBodyBytes = 16 << 10

var nonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // CGNAT, also the tailnet range
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.31.196.0/24"), // AS112-v4 (RFC 7535)
	netip.MustParsePrefix("192.52.193.0/24"), // AMT (RFC 7450)
	netip.MustParsePrefix("192.88.99.0/24"),  // deprecated 6to4 relay anycast (RFC 7526)
	netip.MustParsePrefix("192.175.48.0/24"), // direct delegation AS112 (RFC 7534)
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),   // NAT64 can reach private IPv4
	netip.MustParsePrefix("64:ff9b:1::/48"), // local-use NAT64
	netip.MustParsePrefix("2002::/16"),      // 6to4 can wrap any IPv4 address
	netip.MustParsePrefix("fec0::/10"),      // site-local (deprecated)
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2001::/23"),         // IETF special purpose, Teredo (2001::/32) included
	netip.MustParsePrefix("::/96"),             // IPv4-compatible (deprecated) wraps any IPv4 address
	netip.MustParsePrefix("::ffff:0:0:0/96"),   // IPv4-translated (SIIT)
	netip.MustParsePrefix("100::/64"),          // discard-only
	netip.MustParsePrefix("100:0:0:1::/64"),    // dummy IPv6 prefix (RFC 9780)
	netip.MustParsePrefix("2620:4f:8000::/48"), // AS112-v6 (RFC 7534)
	netip.MustParsePrefix("5f00::/16"),         // SRv6 SIDs (RFC 9602)
	netip.MustParsePrefix("3fff::/20"),         // documentation
	// fc00::/7 (IsPrivate), fe80::/10 (IsLinkLocalUnicast) and ::ffff:0:0/96
	// (Unmap, then the IPv4 checks) are refused by publicPushAddr itself.
}

// pushExtraDenyPrefixes holds the operator's opt-in [web] push_deny_prefixes,
// such as a network-specific NAT64 prefix (RFC 6052) that maps
// <prefix>::<IPv4> into the LAN. No static list can know that prefix, so it
// is configuration; empty by default.
var pushExtraDenyPrefixes atomic.Pointer[[]netip.Prefix]

func setPushExtraDenyPrefixes(prefixes []netip.Prefix) {
	cp := append([]netip.Prefix(nil), prefixes...)
	pushExtraDenyPrefixes.Store(&cp)
}

// ParsePushDenyPrefixes parses [web] push_deny_prefixes entries: CIDR
// prefixes, or single addresses taken as /32 or /128. Entries that do not
// parse, or carry a zone, are returned in refused with the reason.
func ParsePushDenyPrefixes(entries []string) (prefixes []netip.Prefix, refused []string) {
	for _, raw := range entries {
		e := strings.TrimSpace(raw)
		if e == "" {
			continue
		}
		var p netip.Prefix
		var err error
		if strings.Contains(e, "/") {
			p, err = netip.ParsePrefix(e)
		} else {
			var a netip.Addr
			if a, err = netip.ParseAddr(e); err == nil {
				if a.Zone() != "" {
					err = errors.New("zoned address")
				} else {
					p = netip.PrefixFrom(a, a.BitLen())
				}
			}
		}
		if err != nil {
			refused = append(refused, fmt.Sprintf("%q: not a CIDR prefix or IP address", raw))
			continue
		}
		if p.Addr().Is4In6() {
			// ::ffff:a.b.c.d/n matches nothing after Unmap; use the IPv4 form.
			if p.Bits() < 96 {
				refused = append(refused, fmt.Sprintf("%q: IPv4-mapped prefix shorter than /96", raw))
				continue
			}
			p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
		}
		prefixes = append(prefixes, p.Masked())
	}
	return prefixes, refused
}

// isatapEmbedsNonPublicIPv4 reports whether ip is an ISATAP address (RFC
// 5214) under any prefix whose interface ID, 0:5efe:a.b.c.d or
// 200:5efe:a.b.c.d (and the group-bit variants 100: and 300:), wraps a
// non-public IPv4 address. Through an ISATAP tunnel such an address reaches
// that IPv4 host.
func isatapEmbedsNonPublicIPv4(ip netip.Addr) bool {
	if !ip.Is6() || ip.Is4In6() {
		return false
	}
	b := ip.As16()
	if b[8]&^0x03 != 0 || b[9] != 0 || b[10] != 0x5e || b[11] != 0xfe {
		return false
	}
	return !publicPushAddr(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}))
}

// publicPushAddr reports whether a push request may go to ip.
func publicPushAddr(ip netip.Addr) bool {
	if !ip.IsValid() || ip.Zone() != "" {
		return false
	}
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() {
		return false
	}
	for _, p := range nonPublicPrefixes {
		if p.Contains(ip) {
			return false
		}
	}
	if extra := pushExtraDenyPrefixes.Load(); extra != nil {
		for _, p := range *extra {
			if p.Contains(ip) {
				return false
			}
		}
	}
	return !isatapEmbedsNonPublicIPv4(ip)
}

// pushDialAllowed is the dial-time check; a test swaps it to reach an
// httptest server on loopback.
var pushDialAllowed = publicPushAddr

var errPushAddrRefused = errors.New("push endpoint address is not public")

func pushDialControl(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !pushDialAllowed(ip) {
		return fmt.Errorf("%w: %s", errPushAddrRefused, host)
	}
	return nil
}

// maxPushRedirects bounds the redirects the push client follows. Push
// services answer the POST directly; a redirect is unusual.
const maxPushRedirects = 3

// pushCheckRedirect holds every redirect hop to the subscribe-time rules,
// so an https endpoint cannot bounce the request to plain http or to a
// private host name (the dial check covers resolved addresses).
func pushCheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxPushRedirects {
		return errors.New("push endpoint redirected too many times")
	}
	if err := validatePushEndpoint(req.URL.String()); err != nil {
		return fmt.Errorf("push endpoint redirect refused: %w", err)
	}
	return nil
}

func newPushHTTPClient() *http.Client {
	dialer := &net.Dialer{Timeout: pushSendTimeout, KeepAlive: 30 * time.Second, Control: pushDialControl}
	return &http.Client{
		Timeout:       pushSendTimeout,
		CheckRedirect: pushCheckRedirect,
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return dialer.DialContext(ctx, network, addr)
			},
			ForceAttemptHTTP2:   true,
			MaxIdleConns:        16,
			IdleConnTimeout:     90 * time.Second,
			TLSHandshakeTimeout: pushSendTimeout,
		},
	}
}

// validatePushEndpoint is the subscribe-time check.
func validatePushEndpoint(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Hostname() == "" {
		return fmt.Errorf("endpoint must be an https URL")
	}
	if u.User != nil {
		return fmt.Errorf("endpoint must not carry credentials")
	}
	// Every trailing dot goes: "localhost.." and "127.0.0.1.." must meet
	// the same checks as their plain forms.
	host := strings.TrimRight(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return fmt.Errorf("endpoint must be an https URL")
	}
	if isLocalhostName(host) {
		return fmt.Errorf("endpoint host must be a public push service")
	}
	if ip, err := netip.ParseAddr(host); err == nil && !publicPushAddr(ip) {
		return fmt.Errorf("endpoint host must be a public push service")
	}
	return nil
}

// localhostNames are the loopback names /etc/hosts commonly carries besides
// "localhost". The dial check refuses their loopback answer anyway; this
// refuses them at subscribe time too.
var localhostNames = map[string]bool{
	"localhost":               true,
	"localhost.localdomain":   true,
	"localhost4":              true,
	"localhost4.localdomain4": true,
	"localhost6":              true,
	"localhost6.localdomain6": true,
	"ip6-localhost":           true,
	"ip6-loopback":            true,
}

// isLocalhostName reports whether host (lower case, trailing dots removed)
// is a loopback name or under .localhost (RFC 6761). Empty labels, as in
// "a..localhost", do not hide the suffix.
func isLocalhostName(host string) bool {
	if localhostNames[host] {
		return true
	}
	labels := strings.Split(host, ".")
	return labels[len(labels)-1] == "localhost"
}
