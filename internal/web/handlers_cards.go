package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/assistant"
	"github.com/asheshgoplani/agent-deck/internal/cards"
)

func init() {
	registerFeatureRoutes(func(s *Server, m *http.ServeMux) {
		if s.cfg.Cards == nil || s.cfg.Token == "" || s.cfg.ReadOnly || !s.cfg.WebMutations {
			return
		}
		m.HandleFunc("/api/cards", s.handleCards)
		m.HandleFunc("POST /api/card-requests", s.handleCardRequest)
	})
}

func cardBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(10 * time.Second))
	defer func() { _ = http.NewResponseController(w).SetReadDeadline(time.Time{}) }()
	return io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<10))
}

func (s *Server) handleCards(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	token, ok := assistant.RequestBearerToken(r.Header)
	if !ok || token == "" || !secureEqual(token, s.cfg.Token) || !s.authorizeRequest(r) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch r.Method {
	case http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s.cfg.Cards.Inbox())
	case http.MethodPost:
		body, err := cardBody(w, r)
		defer clear(body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		// No body, signature, helper output or parse diagnostics in errors.
		if err = s.cfg.Cards.Answer(r.Context(), body, r.Header.Get("X-Card-Signature")); err != nil {
			if errors.Is(err, cards.ErrSink) {
				w.WriteHeader(http.StatusBadGateway)
			} else if errors.Is(err, cards.ErrDenied) {
				w.WriteHeader(http.StatusForbidden)
			} else {
				w.WriteHeader(http.StatusConflict)
			}
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// cameThroughProxy reports a request relayed by a same-host reverse proxy
// (Tailscale Serve, Caddy, nginx). The agent route is for local sessions only.
func cameThroughProxy(r *http.Request) bool {
	return requestCameThroughLocalProxy(r) || r.Header.Get("Forwarded") != "" ||
		r.Header.Get("X-Real-Ip") != "" || r.Header.Get("X-Forwarded-Host") != "" || r.Header.Get("X-Forwarded-Proto") != ""
}

// The agent has only a session capability. Never give it the web owner token.
func (s *Server) handleCardRequest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !net.ParseIP(host).IsLoopback() || cameThroughProxy(r) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	body, err := cardBody(w, r)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var req cards.Request
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || dec.Decode(new(struct{})) != io.EOF {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	// The connection's two ends let the desk find which unix user asked.
	caller := cards.Caller{Remote: r.RemoteAddr}
	if local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		caller.Local = local.String()
	}
	result, err := s.cfg.Cards.DoFrom(caller, r.Header.Get("X-Card-Session"), req)
	if errors.Is(err, cards.ErrThrottled) {
		http.Error(w, err.Error(), http.StatusTooManyRequests)
		return
	}
	if err != nil {
		// Fixed server texts only; the shared-uid refusal names the fix.
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}
