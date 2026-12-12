package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Regression for #1400: `session output` (-q/--json/default) returned
// byte-identical output for distinct sessions that share one claude_session_id.
// The CLI no longer calls GetLastResponseBestEffortChecked directly: it takes a
// content version and reads through GetLastResponseAtVersion, so that is the
// path that must refuse a colliding transcript (and never hand out a version
// for it), while a non-colliding peer set still reads.
func TestRegression_Issue1400_VersionedReadRefusesCollidingTranscript(t *testing.T) {
	home := isolateHome1400(t)
	projectPath := filepath.Join(home, "proj1400-versioned")
	if err := os.MkdirAll(projectPath, 0o755); err != nil {
		t.Fatal(err)
	}
	const shared = "shared-versioned-1400"
	writeAssistantTranscript1400(t, projectPath, shared, "only one session wrote this")

	a := mkInstance1400("ver-a-1400", projectPath, shared)
	b := mkInstance1400("ver-b-1400", projectPath, shared)
	solo := mkInstance1400("ver-solo-1400", projectPath, shared)

	for name, tc := range map[string]struct {
		inst      *Instance
		peers     []*Instance
		wantError bool
	}{
		"colliding_a":     {a, []*Instance{a, b}, true},
		"colliding_b":     {b, []*Instance{a, b}, true},
		"no_live_peer":    {solo, []*Instance{solo}, false},
		"stopped_peer_ok": {a, []*Instance{a, stoppedCopy1400(b)}, false},
	} {
		t.Run(name, func(t *testing.T) {
			version := tc.inst.ResponseContentVersion(tc.peers)
			resp, versioned, err := tc.inst.GetLastResponseAtVersion(tc.peers, version)
			if tc.wantError {
				if version != "" {
					t.Errorf("a colliding transcript must not get a content version, got %q", version)
				}
				if err == nil {
					t.Fatalf("expected a colliding-transcript refusal, got content %q (versioned=%v)", resp.Content, versioned)
				}
				if !strings.Contains(err.Error(), "colliding transcript") {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("non-colliding read must succeed: %v", err)
			}
			if !strings.Contains(resp.Content, "only one session wrote this") {
				t.Fatalf("unexpected content %q", resp.Content)
			}
		})
	}
}

func stoppedCopy1400(in *Instance) *Instance {
	c := mkInstance1400(in.ID, in.ProjectPath, in.ClaudeSessionID)
	c.Status = StatusStopped
	return c
}
