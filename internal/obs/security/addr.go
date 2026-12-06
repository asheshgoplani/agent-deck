package security

import (
	"net/netip"
	"strings"
)

var (
	// Tailscale's CGNAT range and its IPv6 ULA prefix.
	tailscale4 = netip.MustParsePrefix("100.64.0.0/10")
	tailscale6 = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
)

// classifyAddr returns the address class of ip: loopback, tailscale,
// private (RFC 1918, ULA, link-local), any (unspecified) or public.
func classifyAddr(ip netip.Addr) string {
	ip = ip.Unmap()
	switch {
	case ip.IsUnspecified():
		return ClassAny
	case ip.IsLoopback():
		return ClassLoopback
	case tailscale4.Contains(ip) || tailscale6.Contains(ip):
		return ClassTailscale
	case ip.IsPrivate() || ip.IsLinkLocalUnicast():
		return ClassPrivate
	default:
		return ClassPublic
	}
}

// classifyHost classifies a login source column: an IP literal by its
// class, anything else (a hostname `last` resolved) as unknown.
func classifyHost(host string) string {
	host = strings.Trim(host, "[]")
	if i := strings.LastIndex(host, "%"); i > 0 { // fe80::1%eth0
		host = host[:i]
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return ClassUnknown
	}
	if ip.IsUnspecified() {
		return ClassUnknown
	}
	return classifyAddr(ip)
}

// bindSeverity is the severity of a new listening port by bind class.
func bindSeverity(class string) Severity {
	switch class {
	case ClassAny, ClassPublic:
		return SeverityHigh
	case ClassPrivate, ClassUnknown:
		return SeverityWarn
	default:
		return SeverityInfo
	}
}

// loginSeverity is the severity of a new login by source class.
func loginSeverity(class string) Severity {
	switch class {
	case ClassPublic:
		return SeverityHigh
	case ClassUnknown:
		return SeverityWarn
	default:
		return SeverityInfo
	}
}
