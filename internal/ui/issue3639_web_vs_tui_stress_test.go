package ui

import (
	"fmt"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// A web PATCH (WebMutator.UpdateSession) rewrites a session's title, tool,
// command, path, notes and color on the HTTP goroutine, under the session's
// lock, while the TUI runs. Every TUI read of those fields, on the update
// loop or in View, must take the render snapshot or a non-blocking locked
// copy instead of the live fields (#3639). Here a goroutine edits three
// sessions in a loop while this goroutine, standing in for the update loop,
// types in the `/` search (a status word included), opens the `x` picker,
// draws the group and fork previews and the whole View. Clean under -race.
func TestIssue3639_WebEditsVsTUIReadsStress(t *testing.T) {
	setIsolatedAgentDeckDir(t)
	h, origin, fork, other := issue3639Home(t)
	t.Cleanup(h.cancel)
	h.search.SetSize(120, 40)
	other.SetStatusThreadSafe(session.StatusRunning)
	// The origin was added after the last snapshot refresh, so draws of it
	// take the try-lock copy rather than the snapshot.
	h.refreshSessionRenderSnapshot([]*session.Instance{fork, other})

	dirs := []string{t.TempDir(), t.TempDir()}
	m := NewWebMutator(h)
	sessions := []*session.Instance{origin, fork, other}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tools := []string{"codex", "claude", "gemini"}
		colors := []string{"#ff0000", "42", ""}
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			inst := sessions[i%len(sessions)]
			updates := map[string]string{
				session.FieldTitle:   fmt.Sprintf("experiment %s %d", inst.ID, i),
				session.FieldTool:    tools[i%len(tools)],
				session.FieldCommand: "cmd-" + tools[i%len(tools)],
				session.FieldPath:    dirs[i%len(dirs)],
				session.FieldNotes:   fmt.Sprintf("note %d", i),
				session.FieldColor:   colors[i%len(colors)],
			}
			if _, _, err := m.UpdateSession(inst.ID, updates); err != nil {
				t.Errorf("web edit: %v", err)
				return
			}
		}
	}()

	key := func(k string) {
		switch k {
		case "esc":
			h.Update(tea.KeyMsg{Type: tea.KeyEsc})
		case "backspace":
			h.Update(tea.KeyMsg{Type: tea.KeyBackspace})
		default:
			for _, r := range k {
				h.Update(issue3639Key(r))
			}
		}
	}
	deadline := time.Now().Add(1500 * time.Millisecond)
	rounds := 0
	for time.Now().Before(deadline) {
		rounds++
		// `/` search: open, type a query, erase it, type a status word.
		key("/")
		key("exp")
		_ = h.search.View()
		for range 3 {
			key("backspace")
		}
		key("running")
		_ = h.search.View()
		_ = h.View()
		key("esc")

		// `x` picker from the fork: the origin is a target.
		issue3639Select(t, h, fork.ID)
		key("x")
		_ = h.sessionPickerDialog.View()
		_ = h.View()
		key("esc")

		// Group and local fork previews, then the whole frame.
		_ = h.renderGroupPreview(h.groupTree.Groups["lab"], 100, 30)
		h.embeddedLayout = rounds%2 == 0
		issue3639Select(t, h, fork.ID)
		_ = h.renderPreviewPane(100, 30)
		issue3639Select(t, h, origin.ID)
		_ = h.renderPreviewPane(100, 30)
		_ = h.View()
		if rounds%5 == 0 {
			h.refreshSessionRenderSnapshot(nil)
		}
	}
	close(stop)
	<-done
	if rounds < 2 {
		t.Fatalf("only %d TUI rounds ran", rounds)
	}
}
