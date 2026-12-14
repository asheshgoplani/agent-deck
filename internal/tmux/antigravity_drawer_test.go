package tmux

import "testing"

// Synthesized Antigravity CLI pane fixtures (no secrets or host paths)
// covering the ruled background-task drawer rendered between the composer's
// bottom rule and the status footer when timers, crons, background shell
// commands, or subagents are active.
func TestAntigravityTaskDrawerStatus(t *testing.T) {
	rule := "────────────────────────────────────────────────────────────────────────────────\n"
	idleComposer := rule + ">\n" + rule
	queuedComposer := rule + "> Press up to edit queued messages\n" + rule

	timerDrawer := "  ● [02:27:43] 4h 2m timer running\n" + rule
	subagentAndCronDrawer := "" +
		"  ● Agent(slot-ops: Monitor) · Gemini Pro  Generating · 12m34s\n" +
		"  ● [02:03:29] cron (every 15 minutes) running\n" +
		rule
	wrappedBashDrawer := "" +
		"  ● [15:15:51] bash ./scripts/check.sh --verbose --timeout 300\n" +
		"    --retry 3 running\n" +
		rule

	tests := []struct {
		name        string
		pane        string
		wantBusy    bool
		wantPrompt  bool
		wantVerdict FrameVerdict
	}{
		{
			name:        "idle composer with background timer drawer",
			pane:        "  Done.\n" + idleComposer + timerDrawer + "? for shortcuts    auto · Gemini Pro · 1 task(s) · /tasks\n",
			wantBusy:    false,
			wantPrompt:  true,
			wantVerdict: FrameWaiting,
		},
		{
			name:        "idle composer with generating subagent and cron drawer",
			pane:        "  Waiting for subagent.\n" + idleComposer + subagentAndCronDrawer + "? for shortcuts    auto · Gemini Pro · 1 subagent(s) · 1 task(s) · /tasks\n",
			wantBusy:    false,
			wantPrompt:  true,
			wantVerdict: FrameWaiting,
		},
		{
			name:        "idle composer with wrapped background shell command drawer",
			pane:        idleComposer + wrappedBashDrawer + "? for shortcuts    Gemini Pro · 1 task(s) · /tasks\n",
			wantBusy:    false,
			wantPrompt:  true,
			wantVerdict: FrameWaiting,
		},
		{
			name:        "busy composer with active subagent and cron drawer",
			pane:        "  Running command...\n" + idleComposer + subagentAndCronDrawer + "esc to cancel    auto · Gemini Pro · 1 subagent(s) · 1 task(s) · /tasks\n",
			wantBusy:    true,
			wantPrompt:  false,
			wantVerdict: FrameActive,
		},
		{
			name:        "queued message in composer with active task drawer",
			pane:        queuedComposer + timerDrawer + "? for shortcuts    Gemini Pro · 1 task(s) · /tasks\n",
			wantBusy:    true,
			wantPrompt:  false,
			wantVerdict: FrameActive,
		},
		{
			name:        "queued message in footer with active task drawer",
			pane:        idleComposer + subagentAndCronDrawer + "? for shortcuts · Press up to edit queued messages    Gemini Pro\n",
			wantBusy:    true,
			wantPrompt:  false,
			wantVerdict: FrameActive,
		},
		{
			name: "stale queued composer with drawer above newer idle composer with drawer",
			pane: queuedComposer + timerDrawer + "? for shortcuts\n" +
				"  Turn completed.\n" +
				idleComposer + timerDrawer + "? for shortcuts    Gemini Pro · 1 task(s) · /tasks\n",
			wantBusy:    false,
			wantPrompt:  true,
			wantVerdict: FrameWaiting,
		},
		{
			name: "stale busy composer with drawer above newer idle composer with drawer",
			pane: idleComposer + timerDrawer + "esc to cancel\n" +
				idleComposer + subagentAndCronDrawer + "? for shortcuts    Gemini Pro · 1 subagent(s) · 1 task(s) · /tasks\n",
			wantBusy:    false,
			wantPrompt:  true,
			wantVerdict: FrameWaiting,
		},
		{
			name: "stale idle composer with drawer above newer busy composer with drawer",
			pane: idleComposer + timerDrawer + "? for shortcuts\n" +
				idleComposer + timerDrawer + "esc to cancel    Gemini Pro · 1 task(s) · /tasks\n",
			wantBusy:    true,
			wantPrompt:  false,
			wantVerdict: FrameActive,
		},
		{
			name: "stale idle composer with drawer above workspace trust menu rejects ready",
			pane: idleComposer + timerDrawer + "? for shortcuts\n" +
				"Trust this folder?\n> Yes\n  No\n",
			wantBusy:    false,
			wantPrompt:  false,
			wantVerdict: FrameWaiting,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := NewSession("antigravity-drawer", t.TempDir())
			s.Command = "agy"

			if got := s.hasBusyIndicator(StripANSI(tt.pane)); got != tt.wantBusy {
				t.Errorf("hasBusyIndicator = %v, want %v", got, tt.wantBusy)
			}
			if got := NewPromptDetector("antigravity").HasPrompt(tt.pane); got != tt.wantPrompt {
				t.Errorf("PromptDetector.HasPrompt = %v, want %v", got, tt.wantPrompt)
			}
			if got := ClassifyPaneFrame("antigravity", tt.pane); got != tt.wantVerdict {
				t.Errorf("ClassifyPaneFrame = %q, want %q", got, tt.wantVerdict)
			}
		})
	}
}
