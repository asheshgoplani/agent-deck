package web

import (
	"log/slog"
	"net"
	"net/http"
	"net/netip"

	"github.com/asheshgoplani/agent-deck/internal/logging"
)

// A weak owner token is allowed on a loopback bind, but Tailscale Serve or
// Funnel and other local proxies expose a loopback bind to other machines,
// where the token can be guessed. Such a token is not refused (that would
// cut off a working setup on update); the first request that comes through
// a proxy logs a warning once, and the /connect page shows it.

// WeakOwnerToken reports whether the configured owner token would be
// refused on a non-loopback bind (ExposedTokenStrong).
func (s *Server) WeakOwnerToken() bool {
	return s.cfg.Token != "" && !ExposedTokenStrong(s.cfg.Token)
}

// WeakOwnerTokenProxied reports whether a request came through a local
// proxy while the owner token is weak, since the server started.
func (s *Server) WeakOwnerTokenProxied() bool {
	return s.weakTokenProxied.Load()
}

// noteProxiedRequests records that the server is reached through a local
// proxy (a loopback peer that sends X-Forwarded-For). It only observes:
// it never changes a request or its response.
func (s *Server) noteProxiedRequests(next http.Handler) http.Handler {
	if !s.WeakOwnerToken() {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requestCameThroughLocalProxy(r) {
			s.noteProxiedOwnerToken()
		}
		next.ServeHTTP(w, r)
	})
}

// requestCameThroughLocalProxy reports a loopback peer that sent
// X-Forwarded-For: Tailscale Serve/Funnel, Caddy or nginx on this machine.
func requestCameThroughLocalProxy(r *http.Request) bool {
	if r.Header.Get("X-Forwarded-For") == "" {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Unmap().IsLoopback()
}

// noteProxiedOwnerToken warns once that a weak owner token is used while
// the server is reached through a proxy.
func (s *Server) noteProxiedOwnerToken() {
	if !s.WeakOwnerToken() || s.weakTokenProxied.Swap(true) {
		return
	}
	logging.ForComponent(logging.CompWeb).Warn("owner_token_weak_through_proxy",
		slog.String("note", "the owner token is short or repetitive and requests reach this server through a proxy; use a long random token (openssl rand -hex 32) with --token-file"))
}
