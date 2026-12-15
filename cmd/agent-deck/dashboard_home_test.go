package main

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
)

// unsetHome clears AGENT_DECK_HOME for the test (t.Setenv restores it).
func unsetHome(t *testing.T) {
	t.Helper()
	t.Setenv(agentpaths.HomeEnv, "")
	_ = os.Unsetenv(agentpaths.HomeEnv)
}

// Without an active AGENT_DECK_HOME (unset, empty or relative) the hosted
// dashboard's socket, session name and tmux argv are exactly what they were
// before AGENT_DECK_HOME existed.
func TestDashboardHost_UnsetHomeUnchanged(t *testing.T) {
	want := []string{
		"-L", "agent-deck-ui", "-f", "/dev/null", "start-server",
		";", "set-option", "-g", "default-terminal", "screen-256color",
		";", "set-option", "-g", "prefix", "None",
		";", "set-option", "-g", "prefix2", "None",
		";", "set-option", "-g", "status", "off",
		";", "set-option", "-g", "escape-time", "10",
		";", "set-option", "-g", "set-clipboard", "on",
		";", "set-option", "-g", "mouse", "on",
		";", "set-option", "-ga", "terminal-overrides", ",*:Tc",
		";", "new-session", "-d", "-s", "deck-work", "-x", "120", "-y", "40",
		"/usr/bin/env",
		"-u", "AGENTDECK_PROFILE", "-u", "AGENTDECK_ACCOUNT",
		"-u", "CLAUDE_CONFIG_DIR", "-u", "CLAUDE_SECURESTORAGE_CONFIG_DIR",
		"-u", "XDG_CONFIG_HOME", "-u", "XDG_DATA_HOME", "-u", "XDG_STATE_HOME", "-u", "XDG_CACHE_HOME",
		"PATH=/usr/bin",
		dashboardHostedEnv + "=1", "/bin/agent-deck", "-p", "work",
	}
	for name, value := range map[string]string{"unset": "", "empty": " ", "relative": "rel/deck"} {
		t.Run(name, func(t *testing.T) {
			if value == "" {
				unsetHome(t)
			} else {
				t.Setenv(agentpaths.HomeEnv, value)
			}
			if got := dashboardHostSocketName(); got != "agent-deck-ui" {
				t.Errorf("socket = %q, want agent-deck-ui", got)
			}
			if got := dashboardHostName("work"); got != "deck-work" {
				t.Errorf("name = %q, want deck-work", got)
			}
			got := dashboardHostCreateArgs("deck-work", "/usr/bin/env", "/bin/agent-deck", []string{"-p", "work"}, []string{"PATH=/usr/bin"}, 120, 40)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("create argv changed:\n got %q\nwant %q", got, want)
			}
			if got := dashboardHostIdentityArgs("deck-work", "work"); len(got) != 0 {
				t.Errorf("identity args without an override = %q, want none", got)
			}
			if attach := strings.Join(dashboardHostAttachArgs("deck-work"), " "); attach != "-L agent-deck-ui attach-session -d -t =deck-work" {
				t.Errorf("attach args = %q", attach)
			}
		})
	}
}

// A custom deck's hosted dashboard lives on its own host server, under a
// name no profile of an ordinary deck can produce (ordinary names start with
// "deck-"), carrying the full 64-bit home digest. Two homes never share one.
func TestDashboardHost_CustomHomeDisjoint(t *testing.T) {
	homeA, homeB := "/tmp/decks/a", "/tmp/decks/b"
	t.Setenv(agentpaths.HomeEnv, homeA)
	nameA, sockA := dashboardHostName("default"), dashboardHostSocketName()
	digestA := agentpaths.HomeDigest(homeA)
	if len(digestA) != 16 {
		t.Fatalf("digest %q is not 64 bits", digestA)
	}
	if !strings.Contains(nameA, digestA) {
		t.Errorf("name %q lacks the 64-bit home digest %q", nameA, digestA)
	}
	if strings.HasPrefix(nameA, "deck-") {
		t.Errorf("name %q is in the ordinary profile namespace", nameA)
	}
	for _, p := range []string{"default", "work", "home-" + digestA, "x" + nameA, nameA} {
		if dashboardHostSessionName(p) == nameA {
			t.Errorf("ordinary profile %q produces the custom-home name %q", p, nameA)
		}
	}
	if sockA == dashboardHostSocket || !strings.Contains(sockA, digestA) {
		t.Errorf("socket %q is not the custom home's own host socket", sockA)
	}
	t.Setenv(agentpaths.HomeEnv, homeB)
	if dashboardHostName("default") == nameA {
		t.Error("two homes share one host session name")
	}
	if dashboardHostSocketName() == sockA {
		t.Error("two homes share one host socket")
	}
	// Equivalent spellings of one home are one deck.
	t.Setenv(agentpaths.HomeEnv, homeA+"/")
	if dashboardHostName("default") != nameA || dashboardHostSocketName() != sockA {
		t.Error("a trailing slash changed the deck's host identity")
	}
}

// The custom deck's create command runs on its own socket, re-states its
// home for the dashboard and records home and profile on the host session.
func TestDashboardHost_CustomHomeCreateRecordsIdentity(t *testing.T) {
	home := t.TempDir()
	t.Setenv(agentpaths.HomeEnv, home)
	name := dashboardHostName("work")
	create := dashboardHostCreateArgs(name, "/usr/bin/env", "/bin/agent-deck", nil, []string{agentpaths.HomeEnv + "=" + home}, 0, 0)
	if create[0] != "-L" || create[1] != dashboardHostSocketName() {
		t.Errorf("create runs on %q, want %q", create[:2], dashboardHostSocketName())
	}
	joined := strings.Join(create, " ")
	if !strings.Contains(joined, agentpaths.HomeEnv+"="+home) {
		t.Errorf("create does not pass the home:\n%s", joined)
	}
	ident := strings.Join(dashboardHostIdentityArgs(name, "work"), " ")
	for _, want := range []string{
		"; set-option -t =" + name + ": " + dashboardHostHomeOption + " " + home,
		"; set-option -t =" + name + ": " + dashboardHostProfileOption + " work",
	} {
		if !strings.Contains(ident, want) {
			t.Errorf("identity args missing %q:\n%s", want, ident)
		}
	}
	attach := dashboardHostAttachArgs(name)
	if attach[1] != dashboardHostSocketName() {
		t.Errorf("attach goes to %q, want %q", attach[1], dashboardHostSocketName())
	}
}

// The hosted dashboard of a custom deck knows it is hosted from its own
// socket name.
func TestIsDashboardHostChild_CustomHomeSocket(t *testing.T) {
	t.Setenv(agentpaths.HomeEnv, t.TempDir())
	env := map[string]string{"TMUX": "/tmp/tmux-1000/" + dashboardHostSocketName() + ",123,0"}
	get := func(k string) string { return env[k] }
	if !isDashboardHostChild(get, func() bool { return true }) {
		t.Fatal("child inside the custom home's host server not recognised")
	}
	env["TMUX"] = "/tmp/tmux-1000/" + agentpaths.HomeSocketPrefix + "x,123,0"
	if isDashboardHostChild(get, func() bool { return true }) {
		t.Fatal("the deck's session server must not count as the host")
	}
}
