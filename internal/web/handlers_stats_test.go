package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
)

// fakeStats records the filter it was asked for and returns a small v1
// record.
type fakeStats struct {
	calls  int
	filter stats.Filter
}

func (f *fakeStats) source(_ context.Context, filter stats.Filter, _ map[string]stats.LiveStatus) (*stats.Report, error) {
	f.calls++
	f.filter = filter
	return &stats.Report{
		Schema:      stats.SchemaV1,
		Profile:     "default",
		GeneratedAt: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC),
		Sessions:    []stats.Session{{ID: "s-1", Tool: "claude", Status: "idle", Billing: stats.BillingUnknown}},
	}, nil
}

func statsServer(t *testing.T, token string) (*Server, *fakeStats) {
	t.Helper()
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0", Token: token})
	f := &fakeStats{}
	srv.SetStatsSource(f.source)
	return srv, f
}

// GET /api/stats sits behind the same auth as /api/costs/*: no token, a
// wrong token, or a token in the query string is refused before anything
// is built.
func TestAPIStatsRequiresAuth(t *testing.T) {
	srv, f := statsServer(t, "secret")
	for name, req := range map[string]*http.Request{
		"no token":    newLocalRequest(http.MethodGet, "/api/stats", nil),
		"query token": newLocalRequest(http.MethodGet, "/api/stats?token=secret", nil),
		"wrong token": func() *http.Request {
			r := newLocalRequest(http.MethodGet, "/api/stats", nil)
			r.Header.Set("Authorization", "Bearer wrong")
			return r
		}(),
	} {
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized && rr.Code != http.StatusForbidden {
			t.Fatalf("%s: GET /api/stats = %d, want 401 or 403", name, rr.Code)
		}
		if strings.Contains(rr.Body.String(), "agent-deck.stats") {
			t.Fatalf("%s: unauthenticated response carries the record: %s", name, rr.Body.String())
		}
	}
	if f.calls != 0 {
		t.Fatalf("stats were built %d times for unauthenticated requests", f.calls)
	}
}

// An authenticated GET returns the v1 record, with the query filters
// passed through.
func TestAPIStatsAuthenticated(t *testing.T) {
	srv, f := statsServer(t, "secret")
	req := newLocalRequest(http.MethodGet, "/api/stats?tool=claude,codex&group=work&account=acme&status=idle&all=1&since=7d", nil)
	req.Header.Set("Authorization", "Bearer secret")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/stats = %d: %s", rr.Code, rr.Body.String())
	}
	if ct := rr.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("content type = %q", ct)
	}
	var got stats.Report
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("body is not a stats record: %v\n%s", err, rr.Body.String())
	}
	if got.Schema != "agent-deck.stats/v1" || len(got.Sessions) != 1 || got.Sessions[0].ID != "s-1" {
		t.Fatalf("record = %+v", got)
	}
	want := stats.Filter{Tools: []string{"claude", "codex"}, Groups: []string{"work"}, Accounts: []string{"acme"},
		Statuses: []string{"idle"}, IncludeArchived: true, Since: 7 * 24 * time.Hour}
	if f.filter.Since != want.Since || !f.filter.IncludeArchived || strings.Join(f.filter.Tools, ",") != "claude,codex" ||
		strings.Join(f.filter.Groups, ",") != "work" || strings.Join(f.filter.Accounts, ",") != "acme" || strings.Join(f.filter.Statuses, ",") != "idle" {
		t.Fatalf("filter = %+v, want %+v", f.filter, want)
	}
}

// The route is read-only: any other method is refused (403 from the
// server's CSRF guard when a tokened request carries no Origin, 405 from
// the handler for a same-origin one), and a bad filter is a 400, not a
// build.
func TestAPIStatsReadOnlyAndValidation(t *testing.T) {
	srv, f := statsServer(t, "secret")
	for _, tc := range []struct {
		name   string
		origin string
		want   int
	}{{"no origin", "", http.StatusForbidden}, {"same origin", "http://localhost", http.StatusMethodNotAllowed}} {
		for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
			req := newLocalRequest(m, "/api/stats", nil)
			req.Header.Set("Authorization", "Bearer secret")
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			rr := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rr, req)
			if rr.Code != tc.want {
				t.Fatalf("%s: %s /api/stats = %d, want %d", tc.name, m, rr.Code, tc.want)
			}
		}
	}
	// Zero, negative and too-long day counts are refused like the CLI does.
	for _, since := range []string{"soon", "0d", "-1d", "-213504d", "106752d"} {
		req := newLocalRequest(http.MethodGet, "/api/stats?since="+since, nil)
		req.Header.Set("Authorization", "Bearer secret")
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, req)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("GET /api/stats?since=%s = %d, want 400", since, rr.Code)
		}
	}
	if f.calls != 0 {
		t.Fatalf("stats built %d times for refused requests", f.calls)
	}
}

// Without a stats source the route answers 503, like /api/costs/* without
// a cost store.
func TestAPIStatsUnavailable(t *testing.T) {
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0", Token: "secret"})
	req := newLocalRequest(http.MethodGet, "/api/stats", nil)
	req.Header.Set("Authorization", "Bearer secret")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /api/stats without a source = %d, want 503", rr.Code)
	}
}

// ?since= is read by the CLI's parser: white space around the value is
// trimmed (here URL-encoded), and the duration matches --since.
func TestAPIStatsSinceMatchesCLI(t *testing.T) {
	srv, f := statsServer(t, "secret")
	for _, raw := range []string{"%207d", "7d%20", "%0930m%0A", "+24h+"} {
		req := newLocalRequest(http.MethodGet, "/api/stats?since="+raw, nil)
		req.Header.Set("Authorization", "Bearer secret")
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET /api/stats?since=%s = %d: %s", raw, rr.Code, rr.Body.String())
		}
		decoded, err := url.QueryUnescape(raw)
		if err != nil {
			t.Fatal(err)
		}
		want, err := stats.ParseSince(decoded)
		if err != nil || want <= 0 {
			t.Fatalf("stats.ParseSince(%q) = (%v, %v)", decoded, want, err)
		}
		if f.filter.Since != want {
			t.Fatalf("since=%s: filter.Since = %v, want %v", raw, f.filter.Since, want)
		}
	}
}
