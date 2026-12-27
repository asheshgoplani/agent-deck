package assistant

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"mime"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/time/rate"
)

// GrokServer serves a single OAuth resource behind a private HTTPS proxy.
// No owner handler, fallback API, proxy-supplied identity or dynamic issuer.
type GrokServer struct {
	State    GrokState
	svc      *Service
	policy   GrokPolicy
	mcp      *MCPHandler
	throttle *rate.Limiter
}

func NewGrokServer(svc *Service, p GrokPolicy) (*GrokServer, error) {
	if err := p.validate(); err != nil {
		return nil, err
	}
	if svc.ReadOnly && (HasScope(p.Scopes, ScopeSend) || HasScope(p.Scopes, ScopeLaunch)) {
		return nil, errors.New("writes disabled by web policy")
	}
	state := NewGrokState(svc.Store, p.Profile)
	if err := state.update(func(d *grokDisk) error {
		if !reflect.DeepEqual(d.Policy, p) {
			*d = grokDisk{Policy: p}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	svc.grok = &p
	return &GrokServer{state, svc, p, NewMCPHandler(svc, "grok-bot"), rate.NewLimiter(1, 30)}, nil
}

func (g *GrokServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	base := g.policy.Issuer
	w.Header().Set("Cache-Control", "no-store")
	// Preserve Origin on the same-origin approval POST. Never send a
	// referrer containing OAuth parameters across the callback redirect.
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'")
	if !strings.EqualFold(r.Host, strings.TrimPrefix(base, "https://")) ||
		len(r.Header.Values("Origin")) > 1 || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != base) {
		http.Error(w, "unexpected host or origin", 403)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	scopes := strings.Fields(strings.ReplaceAll(ScopeList(g.policy.Scopes), ",", " "))
	switch r.URL.Path {
	case MCPPath:
		token, ok := RequestBearerToken(r.Header)
		d, err := g.State.read()
		if err != nil {
			http.Error(w, "credential store unavailable", 503)
			return
		}
		a := d.Grant
		if !ok || !strings.HasPrefix(strings.ToLower(r.Header.Get("Authorization")), "bearer ") ||
			!reflect.DeepEqual(d.Policy, g.policy) || !g.State.now().Before(a.AccessUntil) || !matchesSecret(a.Access, token) {
			challenge := `Bearer resource_metadata="` + base + `/.well-known/oauth-protected-resource/mcp"`
			if token != "" {
				challenge += `, error="invalid_token"`
			}
			w.Header().Set("WWW-Authenticate", challenge)
			http.Error(w, "OAuth required", 401)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			http.Error(w, "POST required", 405)
			return
		}
		g.mcp.serveJSON(w, r, func() (Record, error) {
			// A slow POST may have been revoked while we read the body.
			current, err := g.State.read()
			if err != nil || current.Grant.Access != a.Access || !g.State.now().Before(a.AccessUntil) {
				return Record{}, ErrUnknownToken
			}
			return Record{Name: "grok-bot." + g.policy.Profile, Profile: g.policy.Profile, Assistant: "grok-bot", Scopes: a.Scopes, CreatedAt: a.Started}, nil
		})
	case "/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-protected-resource":
		writeJSON(w, 200, map[string]any{"resource": base + MCPPath, "authorization_servers": []string{base}, "scopes_supported": scopes, "bearer_methods_supported": []string{"header"}})
	case "/.well-known/oauth-authorization-server":
		writeJSON(w, 200, map[string]any{
			"issuer": base, "registration_endpoint": base + "/register", "authorization_endpoint": base + "/authorize", "token_endpoint": base + "/token",
			"revocation_endpoint": base + "/revoke", "revocation_endpoint_auth_methods_supported": []string{"none"},
			"authorization_response_iss_parameter_supported": true,
			"response_types_supported":                       []string{"code"}, "grant_types_supported": []string{"authorization_code", "refresh_token"},
			"code_challenge_methods_supported": []string{"S256"}, "token_endpoint_auth_methods_supported": []string{"none"}, "scopes_supported": scopes,
		})
	case "/register", "/authorize", "/token", "/revoke":
		if !g.throttle.Allow() {
			http.Error(w, "try again later", 429)
			return
		}
		if r.Method == "GET" && r.URL.Path == "/authorize" {
			g.authorize(w, r)
			return
		}
		if r.Method != "POST" {
			http.Error(w, "POST required", 405)
			return
		}
		media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if r.URL.Path == "/register" && media == "application/json" {
			g.register(w, r)
			return
		}
		if media != "application/x-www-form-urlencoded" || r.ParseForm() != nil || !uniqueValues(r.PostForm) {
			oauthError(w, "invalid_request")
			return
		}
		switch r.URL.Path {
		case "/authorize":
			g.authorize(w, r)
		case "/token":
			g.token(w, r.PostForm)
		case "/revoke":
			g.revoke(w, r.PostForm)
		default:
			oauthError(w, "invalid_request")
		}
	default:
		http.NotFound(w, r)
	}
}

// RFC 7009: an unknown or previously revoked token also returns 200. A
// connector may discard only its own grant; local revoke also clears pairing.
func (g *GrokServer) revoke(w http.ResponseWriter, v url.Values) {
	id, token := v.Get("client_id"), v.Get("token")
	if id == "" || token == "" {
		oauthError(w, "invalid_request")
		return
	}
	err := g.State.update(func(d *grokDisk) error {
		if d.Grant.Client != id || (!matchesSecret(d.Grant.Access, token) && !matchesSecret(d.Grant.Refresh, token)) {
			return errInvalidGrant
		}
		d.Grant = grokGrant{}
		return nil
	})
	if err != nil && !errors.Is(err, errInvalidGrant) {
		http.Error(w, "revocation unavailable", 503)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func uniqueValues(v url.Values) bool {
	for _, items := range v {
		if len(items) != 1 {
			return false
		}
	}
	return true
}

func oauthError(w http.ResponseWriter, code string) {
	writeJSON(w, 400, map[string]string{"error": code})
}

var errInvalidGrant = errors.New("invalid OAuth grant")

func (g *GrokServer) register(w http.ResponseWriter, r *http.Request) {
	var client struct {
		Redirects []string `json:"redirect_uris"`
	}
	// Like T3, always return the public PKCE client metadata we support.
	if json.NewDecoder(r.Body).Decode(&client) != nil || len(client.Redirects) < 1 || len(client.Redirects) > 8 {
		oauthError(w, "invalid_client_metadata")
		return
	}
	// Grok registers its desktop and cloud callbacks together. Grant only
	// the HTTPS callback: localhost in the owner's browser is not the Bot.
	const cloud = "https://www.cursor.com/agents/mcp/oauth/callback"
	if len(client.Redirects) == 2 && slices.Contains(client.Redirects, cloud) &&
		slices.Contains(client.Redirects, "http://localhost:8787/callback") {
		client.Redirects = []string{cloud}
	}
	for _, s := range client.Redirects {
		u, err := url.Parse(s)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(s, "#\\ \r\n\t") || len(s) > 1024 {
			oauthError(w, "invalid_redirect_uri")
			return
		}
	}
	id := secret()
	err := g.State.update(func(d *grokDisk) error {
		if !reflect.DeepEqual(d.Policy, g.policy) || d.Approval == "" || !g.State.now().Before(d.ApprovalUntil) || len(d.Clients) >= 64 {
			return errInvalidGrant
		}
		if d.Clients == nil {
			d.Clients = make(map[string][]string)
		}
		d.Clients[id] = client.Redirects
		return nil
	})
	if errors.Is(err, errInvalidGrant) {
		oauthError(w, "invalid_client_metadata")
		return
	}
	if err != nil {
		http.Error(w, "registration unavailable", 503)
		return
	}
	writeJSON(w, 201, map[string]any{"client_id": id, "redirect_uris": client.Redirects, "token_endpoint_auth_method": "none", "grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"}})
}

var approvalPage = template.Must(template.New("approve").Parse(`<!doctype html>
<meta charset="utf-8"><title>Agent Deck | Approve connection</title>
<h1>Connect Agent Deck?</h1>
<p>{{.Issuer}} · Profile: <strong>{{.Profile}}</strong></p>
<p>Grant: <strong>{{.Scopes}}</strong> for 30 days. This replaces the previous grant.
Connected apps may be used by every Bot on the account.</p>
{{if .Agents}}<p>Write access: {{.Agents}} in {{.Projects}}</p>{{end}}
{{if .Routine}}<p>Agent Deck will send IDs and status changes to the Grok Routine only for sessions this connection launches or messages, and sessions in the grok-bot-managed group.</p>{{end}}
<p>Check the callback belongs to your connector: <code>{{.Redirect}}</code>.
Only proceed if you started this connection. Close this page to cancel.</p>
<form method="post"><label>One-time code from your terminal
<input type="password" name="approval" autocomplete="off" required></label>
<button>Approve</button></form>`))

var verifierPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)

func (g *GrokServer) requestedScopes(raw string) ([]Scope, bool) {
	if raw == "" {
		return g.policy.Scopes, true
	}
	scopes, err := NormalizeScopes(strings.Fields(raw))
	if err != nil || !HasScope(scopes, ScopeRead) {
		return nil, false
	}
	for _, s := range scopes {
		if !HasScope(g.policy.Scopes, s) {
			return nil, false
		}
	}
	return scopes, true
}

func (g *GrokServer) authorize(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	challenge := q.Get("code_challenge")
	bytes, decodeErr := base64.RawURLEncoding.Strict().DecodeString(challenge)
	scopes, ok := g.requestedScopes(q.Get("scope"))
	if err != nil || !uniqueValues(q) || q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" ||
		decodeErr != nil || len(bytes) != 32 || len(challenge) != 43 || !ok || len(q.Get("state")) > 2048 ||
		(q.Has("resource") && q.Get("resource") != g.policy.Issuer+MCPPath) {
		oauthError(w, "invalid_request")
		return
	}
	id, redirect := q.Get("client_id"), q.Get("redirect_uri")
	validClient := func(d grokDisk) bool {
		return reflect.DeepEqual(d.Policy, g.policy) && slices.Contains(d.Clients[id], redirect)
	}
	if r.Method == "GET" {
		d, err := g.State.read()
		if err != nil || !validClient(d) {
			oauthError(w, "invalid_request")
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		view := map[string]any{"Issuer": g.policy.Issuer, "Profile": g.policy.Profile, "Scopes": ScopeList(scopes), "Redirect": redirect, "Routine": g.policy.Routine}
		if HasScope(scopes, ScopeSend) || HasScope(scopes, ScopeLaunch) {
			view["Agents"], view["Projects"] = g.policy.Agents, g.policy.Projects
			if g.policy.AllProjects {
				view["Projects"] = "all current and future local projects, including your home directory"
			}
		}
		_ = approvalPage.Execute(w, view)
		return
	}
	if r.Header.Get("Origin") != g.policy.Issuer {
		http.Error(w, "origin required", 403)
		return
	}
	code := secret()
	err = g.State.update(func(d *grokDisk) error {
		if !validClient(*d) || !g.State.now().Before(d.ApprovalUntil) || !matchesSecret(d.Approval, r.PostForm.Get("approval")) {
			return errInvalidGrant
		}
		d.Approval = ""
		d.Code = grokCode{HashToken(code), id, redirect, challenge, scopes, g.State.now().Add(time.Minute)}
		return nil
	})
	if errors.Is(err, errInvalidGrant) {
		http.Error(w, "invalid or expired approval", 403)
		return
	}
	if err != nil {
		http.Error(w, "approval unavailable", 503)
		return
	}
	dest, _ := url.Parse(redirect)
	params := dest.Query()
	params.Set("code", code)
	params.Set("iss", g.policy.Issuer)
	if q.Has("state") {
		params.Set("state", q.Get("state"))
	}
	dest.RawQuery = params.Encode()
	http.Redirect(w, r, dest.String(), http.StatusSeeOther)
}

func (g *GrokServer) token(w http.ResponseWriter, v url.Values) {
	if v.Get("client_id") == "" || (v.Has("resource") && v.Get("resource") != g.policy.Issuer+MCPPath) {
		oauthError(w, "invalid_request")
		return
	}
	access, refresh := TokenPrefix+secret(), secret()
	var reply map[string]any
	err := g.State.update(func(d *grokDisk) error {
		if !reflect.DeepEqual(d.Policy, g.policy) {
			return errInvalidGrant
		}
		now := g.State.now()
		a := &d.Grant
		switch v.Get("grant_type") {
		case "authorization_code":
			c := d.Code
			verifier := v.Get("code_verifier")
			sum := sha256.Sum256([]byte(verifier))
			if !now.Before(c.Until) || !matchesSecret(c.Hash, v.Get("code")) || v.Get("client_id") != c.Client || v.Get("redirect_uri") != c.Redirect ||
				!verifierPattern.MatchString(verifier) || base64.RawURLEncoding.EncodeToString(sum[:]) != c.Challenge {
				return errInvalidGrant
			}
			d.Code = grokCode{}
			*a = grokGrant{Client: c.Client, Scopes: c.Scopes, Started: now, Until: now.Add(30 * 24 * time.Hour)}
		case "refresh_token":
			if v.Get("client_id") != a.Client || !now.Before(a.Until) {
				return errInvalidGrant
			}
			raw := v.Get("refresh_token")
			if slices.Contains(a.Used, HashToken(raw)) || len(a.Used) >= 4096 {
				// Commit revocation before reporting a replay to the caller.
				*a = grokGrant{}
				return nil
			}
			if !matchesSecret(a.Refresh, raw) {
				return errInvalidGrant
			}
			if v.Get("scope") != "" {
				scopes, ok := g.requestedScopes(v.Get("scope"))
				if !ok || !slices.Equal(scopes, a.Scopes) {
					return errInvalidGrant
				}
			}
			a.Used = append(a.Used, a.Refresh)
		default:
			return errInvalidGrant
		}
		a.Access, a.Refresh = HashToken(access), HashToken(refresh)
		a.AccessUntil = now.Add(15 * time.Minute)
		if a.AccessUntil.After(a.Until) {
			a.AccessUntil = a.Until
		}
		reply = map[string]any{"access_token": access, "refresh_token": refresh, "token_type": "Bearer", "expires_in": int(a.AccessUntil.Sub(now).Seconds()), "scope": strings.ReplaceAll(ScopeList(a.Scopes), ",", " ")}
		return nil
	})
	if err != nil && !errors.Is(err, errInvalidGrant) {
		http.Error(w, "token store unavailable", 503)
		return
	}
	if reply == nil || err != nil {
		oauthError(w, "invalid_grant")
		return
	}
	writeJSON(w, 200, reply)
}
