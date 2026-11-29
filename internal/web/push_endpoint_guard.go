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
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),   // NAT64 can reach private IPv4
	netip.MustParsePrefix("64:ff9b:1::/48"), // local-use NAT64
	netip.MustParsePrefix("2002::/16"),      // 6to4 can wrap any IPv4 address
	netip.MustParsePrefix("fec0::/10"),      // site-local (deprecated)
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2001::/23"),       // IETF special purpose, Teredo (2001::/32) included
	netip.MustParsePrefix("::/96"),           // IPv4-compatible (deprecated) wraps any IPv4 address
	netip.MustParsePrefix("::ffff:0:0:0/96"), // IPv4-translated (SIIT)
	netip.MustParsePrefix("100::/64"),        // discard-only
	netip.MustParsePrefix("3fff::/20"),       // documentation
	// fc00::/7 (IsPrivate), fe80::/10 (IsLinkLocalUnicast) and ::ffff:0:0/96
	// (Unmap, then the IPv4 checks) are refused by publicPushAddr itself.
}

// publicPushAddr reports whether a push request may go to ip.
func publicPushAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() {
		return false
	}
	for _, p := range nonPublicPrefixes {
		if p.Contains(ip) {
			return false
		}
	}
	return true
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
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return fmt.Errorf("endpoint host must be a public push service")
	}
	if ip, err := netip.ParseAddr(host); err == nil && !publicPushAddr(ip) {
		return fmt.Errorf("endpoint host must be a public push service")
	}
	return nil
}

// pushErrorForLog drops the request URL (a device capability) that
// net/http puts into transport errors.
func pushErrorForLog(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Op + ": " + ue.Err.Error()
	}
	msg := err.Error()
	for _, scheme := range []string{"https://", "http://"} {
		if i := strings.Index(msg, scheme); i >= 0 {
			return msg[:i] + "[endpoint]"
		}
	}
	return msg
}
