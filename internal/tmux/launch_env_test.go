package tmux

import (
	"strings"
	"testing"
)

// #2817: new-session -e (Session.LaunchEnv) exists from tmux 3.2 on. An
// older or unknown tmux must report no support so the session layer keeps
// its fallback instead of handing tmux a flag it rejects.
func TestTmuxSupportsLaunchEnv_Issue2817(t *testing.T) {
	for ver, want := range map[string]bool{
		"":       false,
		"2.9a":   false,
		"3.0a":   false,
		"3.1c":   false,
		"3.2":    true,
		"3.2a":   true,
		"3.4":    true,
		"4.0":    true,
		"master": true,
	} {
		if got := tmuxSupportsLaunchEnv(ver); got != want {
			t.Errorf("tmuxSupportsLaunchEnv(%q) = %v, want %v", ver, got, want)
		}
	}
}

// #2817 review: tmux reads an argv token that ends in ';' as a command
// separator, so a title like "build; deploy;" in `-e AGENTDECK_TITLE=...`
// broke new-session. A trailing ';' must be escaped so tmux gives back the
// exact value; nothing else is touched.
func TestLaunchEnvToken_TrailingSemicolon_Issue2817(t *testing.T) {
	for in, want := range map[string]string{
		"T=plain":          "T=plain",
		"T=a;b":            "T=a;b",
		"T=build; deploy;": `T=build; deploy\;`,
		`T=x\;`:            "T=x\\\\;",
		`T=a\b`:            `T=a\b`,
		"T=;":              `T=\;`,
	} {
		if got := launchEnvToken(in); got != want {
			t.Errorf("launchEnvToken(%q) = %q, want %q", in, got, want)
		}
	}
}

// Every pane of a deck with AGENT_DECK_HOME gets the variable at new-session,
// so the hook handler run in it resolves the same home (see withDeckHomeEnv).
func TestWithDeckHomeEnv(t *testing.T) {
	home := t.TempDir()
	for _, tc := range []struct {
		name, value string
		in, want    []string
	}{
		{"unset", "", []string{"A=1"}, []string{"A=1"}},
		{"relative is ignored", "rel/deck", nil, nil},
		{"absolute is added", home, []string{"A=1"}, []string{"A=1", "AGENT_DECK_HOME=" + home}},
		{"absolute with no other env", home, nil, []string{"AGENT_DECK_HOME=" + home}},
		{"an explicit value is kept", home, []string{"AGENT_DECK_HOME=/x"}, []string{"AGENT_DECK_HOME=/x"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AGENT_DECK_HOME", tc.value)
			got := withDeckHomeEnv(tc.in)
			if strings.Join(got, "\n") != strings.Join(tc.want, "\n") {
				t.Fatalf("withDeckHomeEnv(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
