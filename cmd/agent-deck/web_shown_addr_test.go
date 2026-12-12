package main

import (
	"net"
	"testing"
)

// WT4-1: the startup line and the TUI notice name the address the server
// really bound, bracketed for IPv6; a wildcard bind keeps the configured
// address.
func TestWebShownAddr_UsesBoundAddress(t *testing.T) {
	for _, tc := range []struct {
		name, configured string
		bound            net.Addr
		want             string
	}{
		{"localhost bound to IPv4", "localhost:8420", &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8420}, "127.0.0.1:8420"},
		{"localhost bound to IPv6", "localhost:8420", &net.TCPAddr{IP: net.ParseIP("::1"), Port: 8420}, "[::1]:8420"},
		{"port 0 shows the real port", "127.0.0.1:0", &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 41234}, "127.0.0.1:41234"},
		{"hostname shows the bound IP", "myhost.lan:8420", &net.TCPAddr{IP: net.ParseIP("192.168.1.5"), Port: 8420}, "192.168.1.5:8420"},
		{"IPv4 wildcard keeps the configured address", "0.0.0.0:8420", &net.TCPAddr{IP: net.IPv4zero, Port: 8420}, "0.0.0.0:8420"},
		{"IPv6 wildcard keeps the configured address", ":8420", &net.TCPAddr{IP: net.IPv6unspecified, Port: 8420}, ":8420"},
		{"zone is URL-escaped", "[fe80::1%eth0]:8420", &net.TCPAddr{IP: net.ParseIP("fe80::1"), Port: 8420, Zone: "eth0"}, "[fe80::1%25eth0]:8420"},
		{"not bound keeps the configured address", "localhost:8420", nil, "localhost:8420"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := webShownAddr(tc.configured, tc.bound); got != tc.want {
				t.Errorf("webShownAddr(%q, %v) = %q, want %q", tc.configured, tc.bound, got, tc.want)
			}
		})
	}
}
