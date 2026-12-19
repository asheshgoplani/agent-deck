package menudata

import (
	"encoding/json"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3639: the web snapshot carries a fork's origin id (forkedFrom),
// absent for a session that is not a fork.
func TestIssue3639_MenuSessionCarriesForkedFrom(t *testing.T) {
	fork := session.NewInstanceWithGroupAndTool("fork", "/srv/api", "work", "claude")
	fork.ID = "fork-1"
	fork.ForkedFrom = "origin-1"
	plain := session.NewInstanceWithGroupAndTool("plain", "/srv/api", "work", "claude")
	plain.ID = "plain-1"

	for _, tc := range []struct {
		inst *session.Instance
		want any
	}{{fork, "origin-1"}, {plain, nil}} {
		data, err := json.Marshal(ToMenuSession(tc.inst))
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatal(err)
		}
		if got := m["forkedFrom"]; got != tc.want {
			t.Fatalf("%s: forkedFrom = %v, want %v\n%s", tc.inst.ID, got, tc.want, data)
		}
	}
}
