package ui

import (
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
	tea "github.com/charmbracelet/bubbletea"
)

func TestRemoteHostReorderExplainsNameSort(t *testing.T) {
	withTempAgentDeckHome(t, "[remotes.zeta]\nhost = \"zeta.example\"\n[remotes.alpha]\nhost = \"alpha.example\"\n")
	home := NewHome()
	home.width, home.height = 160, 40
	home.initialLoading = false
	home.remoteSessions = map[string][]session.RemoteSessionInfo{
		"zeta":  {{ID: "z", Title: "zeta-session", Group: "work"}},
		"alpha": {{ID: "a", Title: "alpha-session", Group: "work"}},
	}
	home.rebuildFlatItems()
	var hosts []string
	zetaIndex := -1
	for index, item := range home.flatItems {
		if item.Type != session.ItemTypeRemoteGroup || remoteGroupPathFromItem(item) != "" {
			continue
		}
		hosts = append(hosts, item.RemoteName)
		if item.RemoteName == "zeta" {
			zetaIndex = index
		}
	}
	if strings.Join(hosts, ",") != "alpha,zeta" || zetaIndex < 0 {
		t.Fatalf("host order = %v, want alpha,zeta", hosts)
	}
	for _, key := range []rune{'K', 'J'} {
		t.Run(string(key), func(t *testing.T) {
			home.cursor = zetaIndex
			home.clearError()
			_, cmd := home.handleMainKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{key}})
			if cmd != nil {
				t.Fatal("host reorder must not contact the remote")
			}
			if home.err == nil || !strings.Contains(home.err.Error(), "remote hosts are sorted by name") {
				t.Fatalf("refusal = %v, want name-sorted explanation", home.err)
			}
			if strings.Contains(home.err.Error(), "config.toml") {
				t.Fatalf("refusal suggests ineffective config ordering: %v", home.err)
			}
			if home.flatItems[zetaIndex].RemoteName != "zeta" {
				t.Fatal("refused reorder moved the host")
			}
		})
	}
}
