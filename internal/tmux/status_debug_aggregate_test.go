package tmux

import (
	"cmp"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/logging"
)

// These fire on every status pass of every row, so each must reach the log as one event_summary per window.
func TestPerCaptureStatusEventsAreAggregated(t *testing.T) {
	cases := []struct {
		name        string
		tool        string
		content     string
		readyMarker string
		title       string
		acknowledge bool
		wantStatus  string
		events      []string
	}{
		{
			name: "done title, prompt waiting", content: realisticClaudeDoneContent, readyMarker: "Cooked for 32s",
			title: "✳ Done", wantStatus: "waiting",
			events: []string{"title_done_fallthrough", "needs_busy_check", "busy_no_spinner", "prompt_detected_waiting"},
		},
		{
			name: "done title, prompt acknowledged", content: realisticClaudeDoneContent, readyMarker: "Cooked for 32s",
			title: "✳ Done", acknowledge: true, wantStatus: "idle",
			events: []string{"title_done_fallthrough", "needs_busy_check", "busy_no_spinner", "prompt_detected_idle"},
		},
		{
			name: "working title", content: realisticClaudeDoneContent, readyMarker: "Cooked for 32s",
			title: "⠂ Testing", wantStatus: "active",
			events: []string{"title_working"},
		},
		{
			name: "busy line in pane", content: realisticClaudeContent, readyMarker: "Cooking",
			title: "plain pane", wantStatus: "active",
			events: []string{"needs_busy_check", "busy_pattern_match", "busy_indicator_active"},
		},
		{
			name: "interrupt hint in pane", content: "Running the tool\nesc to interrupt\n", readyMarker: "esc to interrupt",
			title: "plain pane", wantStatus: "active",
			events: []string{"needs_busy_check", "busy_string_match", "busy_indicator_active"},
		},
		{
			name: "braille spinner in pane", content: "Reading files\n⠋ Loading context\n", readyMarker: "Loading context",
			title: "plain pane", wantStatus: "active",
			events: []string{"needs_busy_check", "busy_spinner_found", "busy_indicator_active"},
		},
		{
			name: "codex status line", tool: "codex", content: "• Working (9m 41s • esc to interrupt)\n\n› Ask Codex\n", readyMarker: "Ask Codex",
			title: "plain pane", wantStatus: "active",
			events: []string{"busy_codex_status_line", "busy_indicator_active"},
		},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			logging.Shutdown()
			logging.Init(logging.Config{
				Debug:                 true,
				LogDir:                dir,
				Level:                 "debug",
				AggregateIntervalSecs: 1,
			})
			defer logging.Shutdown()

			s := startPaneWithContent(t, "status-debug-aggregate-"+string(rune('a'+i)), tc.content, cmp.Or(tc.tool, "claude"), tc.readyMarker)
			if out, err := s.tmuxCmd("select-pane", "-t", s.Name+":", "-T", tc.title).CombinedOutput(); err != nil {
				t.Fatalf("set pane title: %v: %s", err, out)
			}

			const polls = 3
			for poll := 1; poll <= polls; poll++ {
				RefreshPaneInfoCache()
				if info, ok := GetCachedPaneInfo(s.Name); !ok || info.Title != tc.title {
					t.Fatalf("precondition: pane title %q not cached (title=%q, cached=%v)", tc.title, info.Title, ok)
				}
				s.invalidateCache()
				s.mu.Lock()
				if s.stateTracker != nil {
					s.stateTracker.lastActivityTimestamp = 0
				}
				s.mu.Unlock()
				if tc.acknowledge {
					s.Acknowledge()
				}
				status, err := s.GetStatus()
				if err != nil {
					t.Fatalf("poll %d: GetStatus: %v", poll, err)
				}
				if status != tc.wantStatus {
					t.Fatalf("poll %d = %q, want %q", poll, status, tc.wantStatus)
				}
			}

			summaries := map[string]float64{}
			allSummarized := func() bool {
				for _, event := range tc.events {
					if summaries[event] < polls {
						return false
					}
				}
				return true
			}
			for deadline := time.Now().Add(3 * time.Second); !allSummarized() && time.Now().Before(deadline); {
				time.Sleep(100 * time.Millisecond)
				clear(summaries)
				for _, r := range tmuxFilterRec(tmuxReadJSONLines(t, dir), "event_summary") {
					event, _ := r["event"].(string)
					count, _ := r["count"].(float64)
					summaries[event] += count
				}
			}

			records := tmuxReadJSONLines(t, dir)
			for _, event := range tc.events {
				if hits := tmuxFilterRec(records, event); len(hits) > 0 {
					t.Errorf("%s logged %d per-call records, want none", event, len(hits))
				}
				if summaries[event] < polls {
					t.Errorf("%s event_summary count = %v, want >= %d", event, summaries[event], polls)
				}
			}
		})
	}
}
