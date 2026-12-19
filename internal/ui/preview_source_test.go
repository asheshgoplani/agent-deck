package ui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

const previewSrcLink = "\x1b]8;id=w;https://evil.example/stored\x07CLICKME\x1b]8;;\x07"

var previewSrcOpener = regexp.MustCompile(`\x1b\]8;[^;\x07]*;[^\x07]+\x07`)

var previewSrcStatuses = []session.Status{
	session.StatusError, session.StatusStopped, session.StatusStarting,
	session.StatusRunning, session.StatusIdle, session.StatusWaiting,
}

// Every stored (non-pane) preview source draws zero links in every status and
// both layouts: the spawn-failure record and the auth-hold record, fetched the
// real way (fetchPreview -> Update -> View) with the link in each field.
func TestPreviewStoredSourcesDrawNoLinks(t *testing.T) {
	writeSpawn := func(t *testing.T, id string) {
		dir, err := agentpaths.EffectiveDataPath(filepath.Join("runtime", "spawn-failure"), "runtime")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		rec, _ := json.Marshal(map[string]any{
			"instance_id": id, "tool": "claude " + previewSrcLink,
			"command": "claude --flag " + previewSrcLink,
			"reason":  "tool not found on PATH: " + previewSrcLink, "dying_output": "out " + previewSrcLink,
			"elapsed_ms": 5, "ts": 1,
		})
		p := filepath.Join(dir, id+".json")
		if err := os.WriteFile(p, rec, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(p) })
	}
	cases := map[string]func(t *testing.T, inst *session.Instance){
		"spawn-failure": func(t *testing.T, inst *session.Instance) { writeSpawn(t, inst.ID) },
		"auth-hold": func(t *testing.T, inst *session.Instance) {
			dir, err := agentpaths.EffectiveDataPath(filepath.Join("runtime", "auth-hold"), "runtime")
			if err != nil {
				t.Skip(err)
			}
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			rec, _ := json.Marshal(map[string]any{
				"instance_id": inst.ID, "reason": "auth_death", "evidence": "ev " + previewSrcLink, "ts": 1,
			})
			p := filepath.Join(dir, inst.ID+".json")
			if err := os.WriteFile(p, rec, 0o600); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Remove(p) })
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			h, inst, _ := armHomeWithOneSession(t)
			setup(t, inst)
			msg := h.fetchPreview(inst, inst.ID, -1)().(previewFetchedMsg)
			if msg.err != nil || strings.TrimSpace(msg.content) == "" {
				t.Fatalf("fallback not taken: err=%v content=%q", msg.err, msg.content)
			}
			if strings.Contains(msg.content, "\x1b]8;") {
				t.Errorf("fallback text still carries an OSC 8: %q", msg.content)
			}
			h.Update(msg)
			for _, layout := range []bool{false, true} {
				h.embeddedLayout = layout
				for _, st := range previewSrcStatuses {
					inst.SetStatusThreadSafe(st)
					if l := previewSrcOpener.FindAllString(h.View(), -1); len(l) != 0 {
						t.Errorf("embedded=%v status=%s: links from stored record: %q", layout, st, l)
					}
				}
			}
		})
	}
}

// Even raw (uncleaned) text marked as non-pane draws no link, and the same
// text marked as pane output still does: the source, not a heuristic, decides.
func TestPreviewSourceDecidesTagging(t *testing.T) {
	for _, fromPane := range []bool{false, true} {
		for _, layout := range []bool{false, true} {
			for _, st := range previewSrcStatuses {
				h, inst, _ := armHomeWithOneSession(t)
				h.embeddedLayout = layout
				inst.SetStatusThreadSafe(st)
				h.previewCacheMu.Lock()
				h.previewCache[inst.ID] = previewSrcLink
				h.setPreviewSourceLocked(inst.ID, fromPane)
				h.previewCacheMu.Unlock()
				frame := h.View()
				n := len(previewSrcOpener.FindAllString(frame, -1))
				live := fromPane && layout && st != session.StatusError && st != session.StatusStopped
				switch {
				case live && n != 1:
					t.Errorf("pane link lost: status=%s links=%d", st, n)
				case !live && n != 0:
					t.Errorf("fromPane=%v embedded=%v status=%s: %d links", fromPane, layout, st, n)
				}
				if !strings.Contains(ansi.Strip(frame), "CLICKME") && layout && st == session.StatusIdle {
					t.Errorf("link text not shown")
				}
			}
		}
	}
}
