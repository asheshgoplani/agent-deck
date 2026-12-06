package session

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestOpenCodeDialURL(t *testing.T) {
	tests := []struct {
		in   string
		want string
		ok   bool
	}{
		{"http://127.0.0.1:4096", "http://127.0.0.1:4096", true},
		{"http://0.0.0.0:4096", "http://127.0.0.1:4096", true},
		{"http://localhost:4096/", "http://localhost:4096", true},
		{"http://192.0.2.1:4096", "", false},
		{"not a url", "", false},
	}
	for _, tt := range tests {
		got, ok := openCodeDialURL(tt.in)
		if ok != tt.ok || got != tt.want {
			t.Errorf("openCodeDialURL(%q) = %q, %v; want %q, %v", tt.in, got, ok, tt.want, tt.ok)
		}
	}
}

func TestOpenCodeAPISessionRunning(t *testing.T) {
	const (
		bound = "ses_bound"
		other = "ses_other"
	)
	tests := []struct {
		name   string
		active string
		jobs   string
		jobsOK bool
		want   bool
		ok     bool
	}{
		{
			name:   "turn running",
			active: `{"data":{"` + bound + `":{"type":"running"}}}`,
			jobs:   `{"data":[]}`,
			jobsOK: true,
			want:   true,
			ok:     true,
		},
		{
			name:   "shell job after the turn",
			active: `{"data":{}}`,
			jobs:   `{"data":[{"kind":"shell","sessionID":"` + bound + `","status":"running"}]}`,
			jobsOK: true,
			want:   true,
			ok:     true,
		},
		{
			name:   "another session's job",
			active: `{"data":{}}`,
			jobs:   `{"data":[{"kind":"shell","sessionID":"` + other + `","status":"running"}]}`,
			jobsOK: true,
			want:   false,
			ok:     true,
		},
		{
			name:   "finished job",
			active: `{"data":{}}`,
			jobs:   `{"data":[{"kind":"shell","sessionID":"` + bound + `","status":"completed"}]}`,
			jobsOK: true,
			want:   false,
			ok:     true,
		},
		{
			name:   "jobs route missing still uses active",
			active: `{"data":{"` + bound + `":{"type":"running"}}}`,
			jobsOK: false,
			want:   true,
			ok:     true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("/api/session/active", func(w http.ResponseWriter, r *http.Request) {
				user, pass, ok := r.BasicAuth()
				if !ok || user != "opencode" || pass != "secret" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tt.active))
			})
			mux.HandleFunc("/api/experimental/job", func(w http.ResponseWriter, r *http.Request) {
				if !tt.jobsOK {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tt.jobs))
			})
			srv := httptest.NewServer(mux)
			t.Cleanup(srv.Close)
			prev := openCodeLocalService
			openCodeLocalService = func() (openCodeService, bool) {
				return openCodeService{URL: srv.URL, Password: "secret"}, true
			}
			t.Cleanup(func() { openCodeLocalService = prev })

			running, ok := openCodeAPISessionRunning(bound)
			if running != tt.want || ok != tt.ok {
				t.Fatalf("openCodeAPISessionRunning() = %v, %v; want %v, %v", running, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestOpenCodeAPISessionRunning_NoService(t *testing.T) {
	prev := openCodeLocalService
	openCodeLocalService = func() (openCodeService, bool) { return openCodeService{}, false }
	t.Cleanup(func() { openCodeLocalService = prev })
	if running, ok := openCodeAPISessionRunning("ses_bound"); running || ok {
		t.Fatalf("missing service = %v, %v; want false, false", running, ok)
	}
}
