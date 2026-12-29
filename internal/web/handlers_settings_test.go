package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestSettingsGET(t *testing.T) {
	srv := NewServer(Config{
		ListenAddr:   "127.0.0.1:0",
		Profile:      "work",
		ReadOnly:     true,
		WebMutations: false,
	})
	srv.menuData = &fakeMenuDataLoader{snapshot: &MenuSnapshot{}}

	req := newLocalRequest(http.MethodGet, "/api/settings", nil)
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d: %s", http.StatusOK, rr.Code, rr.Body.String())
	}
	body := rr.Body.String()
	if !strings.Contains(body, `"profile"`) {
		t.Errorf("expected 'profile' key, got: %s", body)
	}
	if !strings.Contains(body, `"readOnly"`) {
		t.Errorf("expected 'readOnly' key, got: %s", body)
	}
	if !strings.Contains(body, `"webMutations"`) {
		t.Errorf("expected 'webMutations' key, got: %s", body)
	}
	if !strings.Contains(body, `"version"`) {
		t.Errorf("expected 'version' key, got: %s", body)
	}
	if !strings.Contains(body, `"work"`) {
		t.Errorf("expected profile value 'work', got: %s", body)
	}
	var settings SettingsResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &settings); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"gemini", "antigravity"} {
		if !slices.Contains(settings.PickerTools, tool) {
			t.Errorf("web picker is missing %q: %v", tool, settings.PickerTools)
		}
	}
}

func TestSettingsMethodNotAllowed(t *testing.T) {
	srv := NewServer(Config{
		ListenAddr: "127.0.0.1:0",
	})
	srv.menuData = &fakeMenuDataLoader{snapshot: &MenuSnapshot{}}

	req := newLocalRequest(http.MethodPost, "/api/settings", nil)
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)

	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected status %d, got %d: %s", http.StatusMethodNotAllowed, rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), ErrCodeMethodNotAllowed) {
		t.Errorf("expected METHOD_NOT_ALLOWED error, got: %s", rr.Body.String())
	}
}

func TestSettingsUnauthorized(t *testing.T) {
	srv := NewServer(Config{
		ListenAddr: "127.0.0.1:0",
		Token:      "secret-token",
	})
	srv.menuData = &fakeMenuDataLoader{snapshot: &MenuSnapshot{}}

	req := newLocalRequest(http.MethodGet, "/api/settings", nil)
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)

	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected status %d, got %d: %s", http.StatusUnauthorized, rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), ErrCodeUnauthorized) {
		t.Errorf("expected UNAUTHORIZED error, got: %s", rr.Body.String())
	}
}

func TestSettingsWebMutationsTrue(t *testing.T) {
	srv := NewServer(Config{
		ListenAddr:   "127.0.0.1:0",
		WebMutations: true,
	})
	srv.menuData = &fakeMenuDataLoader{snapshot: &MenuSnapshot{}}

	req := newLocalRequest(http.MethodGet, "/api/settings", nil)
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, rr.Code)
	}
	if !strings.Contains(rr.Body.String(), `"webMutations":true`) {
		t.Errorf("expected webMutations:true, got: %s", rr.Body.String())
	}
}

func TestProfilesGET(t *testing.T) {
	srv := NewServer(Config{
		ListenAddr: "127.0.0.1:0",
		Profile:    "work",
	})
	srv.menuData = &fakeMenuDataLoader{snapshot: &MenuSnapshot{}}

	req := newLocalRequest(http.MethodGet, "/api/profiles", nil)
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d: %s", http.StatusOK, rr.Code, rr.Body.String())
	}
	body := rr.Body.String()
	if !strings.Contains(body, `"current"`) {
		t.Errorf("expected 'current' key, got: %s", body)
	}
	if !strings.Contains(body, `"profiles"`) {
		t.Errorf("expected 'profiles' key, got: %s", body)
	}
	if !strings.Contains(body, `"work"`) {
		t.Errorf("expected profile value 'work', got: %s", body)
	}
}

func TestProfilesMethodNotAllowed(t *testing.T) {
	srv := NewServer(Config{
		ListenAddr: "127.0.0.1:0",
	})
	srv.menuData = &fakeMenuDataLoader{snapshot: &MenuSnapshot{}}

	req := newLocalRequest(http.MethodPost, "/api/profiles", nil)
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)

	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected status %d, got %d: %s", http.StatusMethodNotAllowed, rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), ErrCodeMethodNotAllowed) {
		t.Errorf("expected METHOD_NOT_ALLOWED error, got: %s", rr.Body.String())
	}
}

func TestProfilesUnauthorized(t *testing.T) {
	srv := NewServer(Config{
		ListenAddr: "127.0.0.1:0",
		Token:      "secret-token",
	})
	srv.menuData = &fakeMenuDataLoader{snapshot: &MenuSnapshot{}}

	req := newLocalRequest(http.MethodGet, "/api/profiles", nil)
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)

	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected status %d, got %d: %s", http.StatusUnauthorized, rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), ErrCodeUnauthorized) {
		t.Errorf("expected UNAUTHORIZED error, got: %s", rr.Body.String())
	}
}

// Issue #1682: GET /api/settings carries the terminal link-open policy so the
// web UI can skip the confirm for trusted hosts. A Config that never set
// ConfirmLinkOpen must still report the confirm ON — a false there would
// silently disable the prompt for every host.
func TestSettingsLinkPolicy_DefaultsToConfirmOn(t *testing.T) {
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0", Profile: "default"})
	srv.menuData = &fakeMenuDataLoader{snapshot: &MenuSnapshot{}}

	req := newLocalRequest(http.MethodGet, "/api/settings", nil)
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d: %s", http.StatusOK, rr.Code, rr.Body.String())
	}
	var got SettingsResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	if !got.ConfirmLinkOpen {
		t.Error("confirmLinkOpen = false with ConfirmLinkOpen unset, want true (confirm stays on)")
	}
	if len(got.TrustedDomains) != 0 {
		t.Errorf("trustedDomains = %v, want empty when unconfigured", got.TrustedDomains)
	}
}

func TestSettingsLinkPolicy_ServesConfiguredAllowlistAndToggle(t *testing.T) {
	off := false
	srv := NewServer(Config{
		ListenAddr:      "127.0.0.1:0",
		Profile:         "default",
		TrustedDomains:  []string{"gitlab.corp.example", "*.ci.corp.example"},
		ConfirmLinkOpen: &off,
	})
	srv.menuData = &fakeMenuDataLoader{snapshot: &MenuSnapshot{}}

	req := newLocalRequest(http.MethodGet, "/api/settings", nil)
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d: %s", http.StatusOK, rr.Code, rr.Body.String())
	}
	var got SettingsResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	if got.ConfirmLinkOpen {
		t.Error("confirmLinkOpen = true, want false when ConfirmLinkOpen is explicitly false")
	}
	want := []string{"gitlab.corp.example", "*.ci.corp.example"}
	if len(got.TrustedDomains) != len(want) {
		t.Fatalf("trustedDomains = %v, want %v", got.TrustedDomains, want)
	}
	for i := range want {
		if got.TrustedDomains[i] != want[i] {
			t.Errorf("trustedDomains[%d] = %q, want %q", i, got.TrustedDomains[i], want[i])
		}
	}
}

// WUI-1: the browser gates OSC 52 clipboard writes on `[web]
// osc52_clipboard`. A Config that never set it must report "gesture" (the
// default), never "on", and an unknown value must not widen the gate.
func TestSettingsOSC52Clipboard(t *testing.T) {
	for _, tc := range []struct{ cfg, want string }{
		{"", "gesture"},
		{"gesture", "gesture"},
		{"off", "off"},
		{"on", "on"},
		{"always", "gesture"},
	} {
		srv := NewServer(Config{ListenAddr: "127.0.0.1:0", Profile: "default", OSC52Clipboard: tc.cfg})
		srv.menuData = &fakeMenuDataLoader{snapshot: &MenuSnapshot{}}

		req := newLocalRequest(http.MethodGet, "/api/settings", nil)
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("expected status %d, got %d: %s", http.StatusOK, rr.Code, rr.Body.String())
		}
		var raw map[string]any
		if err := json.Unmarshal(rr.Body.Bytes(), &raw); err != nil {
			t.Fatalf("decode settings: %v", err)
		}
		if got := raw["osc52Clipboard"]; got != tc.want {
			t.Errorf("Config.OSC52Clipboard=%q: osc52Clipboard = %v, want %q", tc.cfg, got, tc.want)
		}
	}
}

// Issue #2676: the client needs the roots to decide whether a file:// link
// opens through /api/files or only copies its path.
func TestSettingsFileLinkRoots(t *testing.T) {
	for _, tc := range []struct {
		roots []string
		want  string
	}{
		{nil, `[]`},
		{[]string{"/home/me/projects", "/srv/reports"}, `["/home/me/projects","/srv/reports"]`},
	} {
		srv := NewServer(Config{ListenAddr: "127.0.0.1:0", Profile: "default", FileLinkRoots: tc.roots})
		srv.menuData = &fakeMenuDataLoader{snapshot: &MenuSnapshot{}}
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, newLocalRequest(http.MethodGet, "/api/settings", nil))
		var got map[string]json.RawMessage
		if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode settings: %v", err)
		}
		if string(got["fileLinkRoots"]) != tc.want {
			t.Errorf("fileLinkRoots = %s, want %s", got["fileLinkRoots"], tc.want)
		}
		var host string
		if err := json.Unmarshal(got["fileLinkHost"], &host); err != nil {
			t.Errorf("fileLinkHost = %s, want a string", got["fileLinkHost"])
		}
	}
}

func TestSettingsReportsChatSendOnlyWhenTheServerAcceptsWrites(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  Config
		want bool
	}{
		{name: "off by default", cfg: Config{WebMutations: true}},
		{name: "on", cfg: Config{WebMutations: true, ChatSend: true}, want: true},
		{name: "mutations off", cfg: Config{ChatSend: true}},
		{name: "read-only", cfg: Config{ReadOnly: true, WebMutations: true, ChatSend: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.cfg.ListenAddr, tc.cfg.Profile = "127.0.0.1:0", "default"
			srv := NewServer(tc.cfg)
			srv.menuData = &fakeMenuDataLoader{snapshot: &MenuSnapshot{}}
			rr := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rr, newLocalRequest(http.MethodGet, "/api/settings", nil))
			var got SettingsResponse
			if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil || rr.Code != http.StatusOK {
				t.Fatalf("settings: %d %v", rr.Code, err)
			}
			if got.ChatSend != tc.want {
				t.Errorf("chatSend = %v, want %v", got.ChatSend, tc.want)
			}
		})
	}
}

func TestSettingsReportsPhoneView(t *testing.T) {
	for _, on := range []bool{false, true} {
		srv := NewServer(Config{ListenAddr: "127.0.0.1:0", Profile: "default", PhoneView: on})
		srv.menuData = &fakeMenuDataLoader{snapshot: &MenuSnapshot{}}
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, newLocalRequest(http.MethodGet, "/api/settings", nil))
		var got SettingsResponse
		if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil || rr.Code != http.StatusOK {
			t.Fatalf("settings: %d %v", rr.Code, err)
		}
		if got.PhoneView != on {
			t.Errorf("phoneView = %v, want %v", got.PhoneView, on)
		}
	}
}

func TestSettingsReportsRemoteControl(t *testing.T) {
	for _, on := range []bool{false, true} {
		srv := NewServer(Config{ListenAddr: "127.0.0.1:0", Profile: "default", RemoteControl: on})
		srv.menuData = &fakeMenuDataLoader{snapshot: &MenuSnapshot{}}
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, newLocalRequest(http.MethodGet, "/api/settings", nil))
		var got SettingsResponse
		if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil || rr.Code != http.StatusOK {
			t.Fatalf("settings: %d %v", rr.Code, err)
		}
		if got.RemoteControl != on {
			t.Errorf("remoteControl = %v, want %v", got.RemoteControl, on)
		}
	}
}
