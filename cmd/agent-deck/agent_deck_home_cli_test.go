package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
)

// helpOutput runs printHelp in a throwaway HOME with the XDG overrides cleared
// and AGENT_DECK_HOME set to value, and returns stdout with that HOME and the
// version normalized as in testdata/help_unset_base.txt.
func agentDeckHomeHelpOutput(t *testing.T, value string) (out, home string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	for _, k := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME"} {
		t.Setenv(k, "")
	}
	t.Setenv(agentpaths.HomeEnv, value)
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	out = captureStdout(t, printHelp)
	out = strings.Replace(out, "Agent Deck v"+Version+"\n", "Agent Deck v<VERSION>\n", 1)
	return strings.ReplaceAll(out, home, "<HOME>"), home
}

// Without an active override (unset, empty or relative), --help must be the
// base release's text byte for byte: no AGENT_DECK_HOME row, no Home line.
// testdata/help_unset_base.txt is `agent-deck --help` of 5d5bce3d run with
// HOME=<HOME> and no XDG overrides.
func TestAgentDeckHome_HelpUnsetMatchesBase(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("testdata", "help_unset_base.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"", "   ", "relative/deck"} {
		got, _ := agentDeckHomeHelpOutput(t, value)
		if got != string(want) {
			t.Errorf("AGENT_DECK_HOME=%q: --help differs from the base text:\n%s", value, firstDiff(string(want), got))
		}
	}
}

// With an active override --help documents the variable and names the home.
func TestAgentDeckHome_HelpActiveShowsHome(t *testing.T) {
	deck := filepath.Join(t.TempDir(), "deck")
	got, _ := agentDeckHomeHelpOutput(t, deck)
	for _, want := range []string{
		"\n  AGENT_DECK_HOME      ",
		"\n  Home: " + agentpaths.DisplayPath(deck) + " (",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("--help with AGENT_DECK_HOME=%s lacks %q:\n%s", deck, want, got)
		}
	}
}

// doctor prints its Home line and agent_deck_home JSON member only for an
// active absolute override; unset, empty and ignored relative values add
// nothing to the base output.
func TestAgentDeckHome_DoctorOnlyWithActiveOverride(t *testing.T) {
	for _, value := range []string{"", "  ", "rel", "relative/deck"} {
		t.Setenv(agentpaths.HomeEnv, value)
		if line, ok := doctorHomeLine(); ok || line != "" {
			t.Errorf("AGENT_DECK_HOME=%q: doctor prints %q, want no Home line", value, line)
		}
		if r := doctorHomeJSON(); r != nil {
			t.Errorf("AGENT_DECK_HOME=%q: doctor --json has agent_deck_home %+v, want it omitted", value, *r)
		}
	}
	t.Setenv(agentpaths.HomeEnv, "/decks/a/")
	line, ok := doctorHomeLine()
	if !ok || line != "Home: /decks/a (AGENT_DECK_HOME; config, data and cache all live here)" {
		t.Errorf("active override: doctor line %q (ok=%v)", line, ok)
	}
	r := doctorHomeJSON()
	if r == nil {
		t.Fatal("active override: doctor --json omits agent_deck_home")
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(b), `{"set":true,"path":"/decks/a"}`; got != want {
		t.Errorf("agent_deck_home = %s, want %s", got, want)
	}
}

// A home path with a control character is printed quoted, never raw.
func TestAgentDeckHome_DoctorLineQuotesControlChars(t *testing.T) {
	t.Setenv(agentpaths.HomeEnv, "/decks/a\nFAKE: ok")
	line, ok := doctorHomeLine()
	if !ok || strings.Contains(line, "\n") || !strings.Contains(line, `"/decks/a\nFAKE: ok"`) {
		t.Errorf("doctor line %q (ok=%v): want the home Go-quoted", line, ok)
	}
}

func firstDiff(want, got string) string {
	wl, gl := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := 0; i < len(wl) || i < len(gl); i++ {
		var w, g string
		if i < len(wl) {
			w = wl[i]
		}
		if i < len(gl) {
			g = gl[i]
		}
		if w != g {
			return "line " + strconv.Itoa(i+1) + ":\n  want " + strconv.Quote(w) + "\n  got  " + strconv.Quote(g)
		}
	}
	return "(lengths differ)"
}
