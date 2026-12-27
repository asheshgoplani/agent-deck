package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// withTempHomeAndConfig sets HOME to a temp dir, writes the given config.toml
// contents (or no file when contents is empty), clears the user-config cache,
// and registers cleanup that restores HOME and clears the cache again. It
// returns the temp dir for tests that need to inspect the path.
func withTempHomeAndConfig(t *testing.T, contents string) string {
	t.Helper()
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	// Keep XDG_CONFIG_HOME inside this temp HOME too. TestMain clears XDG so
	// HOME-only isolation usually works, but this helper writes legacy config
	// files and should stay isolated even if a caller adds an XDG override.
	// An empty XDG config dir makes reads fall back to the legacy file below.
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tempDir, ".config"))
	t.Cleanup(func() {
		os.Setenv("HOME", originalHome)
		ClearUserConfigCache()
	})
	ClearUserConfigCache()

	if contents != "" {
		agentDeckDir := filepath.Join(tempDir, ".agent-deck")
		if err := os.MkdirAll(agentDeckDir, 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(agentDeckDir, "config.toml"), []byte(contents), 0o600); err != nil {
			t.Fatalf("write config: %v", err)
		}
	}
	return tempDir
}

func TestWebSettings_DefaultsTrueWhenAbsent(t *testing.T) {
	withTempHomeAndConfig(t, `
[claude]
config_dir = "~/.claude"
`)
	if !GetWebMutationsEnabled() {
		t.Errorf("GetWebMutationsEnabled() = false, want true when [web] is absent")
	}
}

func TestWebSettings_DefaultsTrueWhenNoConfigFile(t *testing.T) {
	withTempHomeAndConfig(t, "")
	if !GetWebMutationsEnabled() {
		t.Errorf("GetWebMutationsEnabled() = false, want true when config.toml is missing")
	}
}

func TestWebSettings_ExplicitTrue(t *testing.T) {
	withTempHomeAndConfig(t, `
[web]
mutations_enabled = true
`)
	if !GetWebMutationsEnabled() {
		t.Errorf("GetWebMutationsEnabled() = false, want true when explicitly enabled")
	}
}

func TestWebSettings_ExplicitFalse(t *testing.T) {
	withTempHomeAndConfig(t, `
[web]
mutations_enabled = false
`)
	if GetWebMutationsEnabled() {
		t.Errorf("GetWebMutationsEnabled() = true, want false when explicitly disabled")
	}
}

// --- [web] trusted_domains / confirm_link_open (issue #1682) ---------------

func TestWebTrustedDomains_EmptyWhenAbsent(t *testing.T) {
	withTempHomeAndConfig(t, `
[web]
mutations_enabled = true
`)
	if got := GetWebTrustedDomains(); len(got) != 0 {
		t.Errorf("GetWebTrustedDomains() = %v, want empty when the key is absent", got)
	}
}

func TestWebAllowedHosts_ReadsConfig(t *testing.T) {
	withTempHomeAndConfig(t, "[web]\nallowed_hosts = [\"machine.tailnet.ts.net\", \"proxy.example:443\"]\n")
	got := GetWebAllowedHosts()
	if len(got) != 2 || got[0] != "machine.tailnet.ts.net" || got[1] != "proxy.example:443" {
		t.Fatalf("GetWebAllowedHosts() = %v", got)
	}
}

func TestWebTrustedDomains_ReadsAndNormalizes(t *testing.T) {
	withTempHomeAndConfig(t, `
[web]
trusted_domains = ["GitLab.Corp.Example", "https://gerrit.corp.example:8443/c/1", "  ", "*.ci.corp.example", "gitlab.corp.example"]
`)
	got := GetWebTrustedDomains()
	want := []string{"gitlab.corp.example", "gerrit.corp.example", "*.ci.corp.example"}
	if len(got) != len(want) {
		t.Fatalf("GetWebTrustedDomains() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("GetWebTrustedDomains()[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestWebConfirmLinkOpen_DefaultsTrue(t *testing.T) {
	withTempHomeAndConfig(t, `
[web]
trusted_domains = ["gitlab.corp.example"]
`)
	if !GetWebConfirmLinkOpen() {
		t.Error("GetWebConfirmLinkOpen() = false, want true when the key is omitted")
	}
}

func TestWebConfirmLinkOpen_ExplicitFalse(t *testing.T) {
	withTempHomeAndConfig(t, `
[web]
confirm_link_open = false
`)
	if GetWebConfirmLinkOpen() {
		t.Error("GetWebConfirmLinkOpen() = true, want false when explicitly disabled")
	}
}

func TestNormalizeTrustedDomains(t *testing.T) {
	tests := []struct {
		name string
		in   []string
		want []string
	}{
		{"nil stays nil", nil, nil},
		{"plain host", []string{"gitlab.corp.example"}, []string{"gitlab.corp.example"}},
		{"case folded", []string{"GitLab.CORP.example"}, []string{"gitlab.corp.example"}},
		{"trims space", []string{"  gitlab.corp.example  "}, []string{"gitlab.corp.example"}},
		{"strips scheme and path", []string{"https://gitlab.corp.example/group/repo/-/merge_requests/7"}, []string{"gitlab.corp.example"}},
		{"strips port", []string{"gerrit.corp.example:8443"}, []string{"gerrit.corp.example"}},
		{"strips userinfo", []string{"https://user:pw@gitlab.corp.example"}, []string{"gitlab.corp.example"}},
		{"strips trailing dot", []string{"gitlab.corp.example."}, []string{"gitlab.corp.example"}},
		{"keeps subdomain wildcard", []string{"*.corp.example"}, []string{"*.corp.example"}},
		{"wildcard with port", []string{"*.corp.example:8443"}, []string{"*.corp.example"}},
		{"ipv6 literal keeps brackets", []string{"[::1]:8443"}, []string{"[::1]"}},
		{"drops blanks", []string{"", "   ", "\t"}, nil},
		{"drops bare wildcard", []string{"*", "*.", "*.example"}, nil},
		{"drops embedded wildcard", []string{"git.*.corp.example"}, nil},
		{"drops scheme-only", []string{"https://"}, nil},
		{"dedupes after normalizing", []string{"gitlab.corp.example", "GITLAB.corp.example:443"}, []string{"gitlab.corp.example"}},
		{"preserves order", []string{"b.example", "a.example"}, []string{"b.example", "a.example"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := NormalizeTrustedDomains(tc.in)
			if len(got) != len(tc.want) {
				t.Fatalf("NormalizeTrustedDomains(%v) = %v, want %v", tc.in, got, tc.want)
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Errorf("NormalizeTrustedDomains(%v)[%d] = %q, want %q", tc.in, i, got[i], tc.want[i])
				}
			}
		})
	}
}

// --- [web] file_link_roots (issue #2676) -----------------------------------

func TestWebFileLinkRoots_OffWhenAbsent(t *testing.T) {
	withTempHomeAndConfig(t, "[web]\nmutations_enabled = true\n")
	if got := GetWebFileLinkRoots(); got != nil {
		t.Errorf("GetWebFileLinkRoots() = %v, want nil (file links off) when the key is absent", got)
	}
}

func TestWebFileLinkRoots_ExpandsHomeAndDropsRelative(t *testing.T) {
	withTempHomeAndConfig(t, "[web]\nfile_link_roots = [\"~/projects\", \"relative\", \"/srv/reports/\", \"~/projects\"]\n")
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	got := GetWebFileLinkRoots()
	want := []string{filepath.Join(home, "projects"), "/srv/reports"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("GetWebFileLinkRoots() = %v, want %v", got, want)
	}
}

func TestWebFileLinkRoots_RefusesWideningEntries(t *testing.T) {
	withTempHomeAndConfig(t, "[web]\nfile_link_roots = [\"/\", \"~\", \"$AGENTDECK_TEST_UNSET_ROOT/\", \"/srv/reports\"]\n")
	roots, refused := GetWebFileLinkRootsChecked()
	if len(roots) != 1 || roots[0] != "/srv/reports" {
		t.Fatalf("roots = %v, want only /srv/reports", roots)
	}
	if len(refused) != 3 {
		t.Fatalf("refused = %+v, want /, ~ and the unset $VAR", refused)
	}
}

func TestWebPhoneView(t *testing.T) {
	for _, tc := range []struct {
		doc  string
		want bool
	}{
		{"[web]\nallowed_hosts = []\n", false},
		{"[web]\nphone_view = false\n", false},
		{"[web]\nphone_view = true\n", true},
	} {
		withTempHomeAndConfig(t, tc.doc)
		if got := GetWebPhoneView(); got != tc.want {
			t.Errorf("GetWebPhoneView() with %q = %v, want %v", tc.doc, got, tc.want)
		}
	}
}

func TestWebChatSend(t *testing.T) {
	for _, tc := range []struct {
		doc  string
		want bool
	}{
		{"[web]\nallowed_hosts = []\n", false},
		{"[web]\nchat_send = false\n", false},
		{"[web]\nchat_send = true\n", true},
		{"[web]\nmutations_enabled = true\n", false},
	} {
		withTempHomeAndConfig(t, tc.doc)
		if got := GetWebChatSend(); got != tc.want {
			t.Errorf("GetWebChatSend() with %q = %v, want %v", tc.doc, got, tc.want)
		}
	}
}

func TestWebRemoteControl(t *testing.T) {
	for _, tc := range []struct {
		doc  string
		want bool
	}{
		{"[web]\nallowed_hosts = []\n", false},
		{"[web]\nremote_control = false\n", false},
		{"[web]\nremote_control = true\n", true},
		{"[web]\nmutations_enabled = true\n", false},
	} {
		withTempHomeAndConfig(t, tc.doc)
		if got := GetWebRemoteControl(); got != tc.want {
			t.Errorf("GetWebRemoteControl() with %q = %v, want %v", tc.doc, got, tc.want)
		}
	}
}

// --- [web] osc52_clipboard (WUI-1) ------------------------------------------

func TestWebOSC52Clipboard_DefaultsToGesture(t *testing.T) {
	for _, contents := range []string{"", "[web]\nconfirm_link_open = true\n", "[web]\nosc52_clipboard = \"\"\n"} {
		withTempHomeAndConfig(t, contents)
		mode, warning := GetWebOSC52ClipboardChecked()
		if mode != "gesture" || warning != "" {
			t.Errorf("config %q: GetWebOSC52ClipboardChecked() = %q, %q; want \"gesture\" and no warning", contents, mode, warning)
		}
		if got := GetWebOSC52Clipboard(); got != "gesture" {
			t.Errorf("config %q: GetWebOSC52Clipboard() = %q, want gesture", contents, got)
		}
	}
}

func TestWebOSC52Clipboard_ReadsKnownValues(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"off", "off"},
		{"gesture", "gesture"},
		{"on", "on"},
		{" ON ", "on"},
		{"Off", "off"},
	} {
		withTempHomeAndConfig(t, "[web]\nosc52_clipboard = \""+tc.raw+"\"\n")
		mode, warning := GetWebOSC52ClipboardChecked()
		if mode != tc.want || warning != "" {
			t.Errorf("osc52_clipboard = %q: got %q, %q; want %q and no warning", tc.raw, mode, warning, tc.want)
		}
	}
}

func TestWebOSC52Clipboard_UnknownWarnsAndUsesGesture(t *testing.T) {
	withTempHomeAndConfig(t, "[web]\nosc52_clipboard = \"always\"\n")
	mode, warning := GetWebOSC52ClipboardChecked()
	if mode != "gesture" {
		t.Errorf("mode = %q, want gesture for an unknown value", mode)
	}
	for _, want := range []string{"osc52_clipboard", `"always"`, "gesture"} {
		if !strings.Contains(warning, want) {
			t.Errorf("warning %q does not mention %s", warning, want)
		}
	}
}

func TestParseWebOSC52Clipboard(t *testing.T) {
	for _, tc := range []struct {
		raw   string
		want  string
		known bool
	}{
		{"", "gesture", true},
		{"  ", "gesture", true},
		{"off", "off", true},
		{"gesture", "gesture", true},
		{"on", "on", true},
		{"GESTURE", "gesture", true},
		{"true", "gesture", false},
		{"allow", "gesture", false},
	} {
		got, known := ParseWebOSC52Clipboard(tc.raw)
		if got != tc.want || known != tc.known {
			t.Errorf("ParseWebOSC52Clipboard(%q) = %q, %v; want %q, %v", tc.raw, got, known, tc.want, tc.known)
		}
	}
}
