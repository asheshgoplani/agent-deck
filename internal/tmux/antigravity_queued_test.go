package tmux

import "testing"

// Realistic captured Antigravity CLI pane fixtures (no secrets or host paths)
// covering a running turn with a follow-up message queued behind it.
const (
	antigravityQueuedInComposerPane = "" +
		"  Antigravity CLI v2.4.0 · Gemini Pro\n" +
		"\n" +
		"  > Run the unit tests for internal/tmux and summarize any failures.\n" +
		"\n" +
		"  Running go test ./internal/tmux/...\n" +
		"  Queued (1): Also check go vet once the tests finish.\n" +
		"────────────────────────────────────────────────────────────────────────────────\n" +
		"> Press up to edit queued messages\n" +
		"────────────────────────────────────────────────────────────────────────────────\n" +
		"  ? for shortcuts                                         Gemini Pro · 18% ctx\n"

	antigravityQueuedInFooterPane = "" +
		"  Running go test ./internal/tmux/...\n" +
		"────────────────────────────────────────────────────────────────────────────────\n" +
		"> \n" +
		"────────────────────────────────────────────────────────────────────────────────\n" +
		"  ? for shortcuts · Press up to edit queued messages      Gemini Pro · 18% ctx\n"

	antigravityQueuedSecondFooterRowPane = "" +
		"  Running go test ./internal/tmux/...\n" +
		"────────────────────────────────────────────────────────────────────────────────\n" +
		"> \n" +
		"────────────────────────────────────────────────────────────────────────────────\n" +
		"  ? for shortcuts                                         Gemini Pro · 18% ctx\n" +
		"  Press up to edit queued messages\n"

	antigravityQueuedAboveComposerPane = "" +
		"  Running go test ./internal/tmux/...\n" +
		"  Queued (1): Also check go vet once the tests finish.\n" +
		"  Press up to edit queued messages\n" +
		"────────────────────────────────────────────────────────────────────────────────\n" +
		"> \n" +
		"────────────────────────────────────────────────────────────────────────────────\n" +
		"  ? for shortcuts                                         Gemini Pro · 18% ctx\n"

	antigravityQueuedQuotedInTranscriptPane = "" +
		"  Fixed the detector so \"Press up to edit queued messages\" marks the pane busy.\n" +
		"  All tests pass.\n" +
		"────────────────────────────────────────────────────────────────────────────────\n" +
		"> \n" +
		"────────────────────────────────────────────────────────────────────────────────\n" +
		"  ? for shortcuts                                         Gemini Pro · 22% ctx\n"

	antigravityQueuedStaleComposerPane = "" +
		"────────────────────────────────────────────────────────────────────────────────\n" +
		"> Press up to edit queued messages\n" +
		"────────────────────────────────────────────────────────────────────────────────\n" +
		"  ? for shortcuts\n" +
		"  Turn completed.\n" +
		"────────────────────────────────────────────────────────────────────────────────\n" +
		"> \n" +
		"────────────────────────────────────────────────────────────────────────────────\n" +
		"  ? for shortcuts                                         Gemini Pro · 24% ctx\n"
)

func TestAntigravityQueuedMessageStatus(t *testing.T) {
	tests := []struct {
		name        string
		pane        string
		wantBusy    bool
		wantPrompt  bool
		wantVerdict FrameVerdict
	}{
		{
			name:        "queued hint inside composer placeholder",
			pane:        antigravityQueuedInComposerPane,
			wantBusy:    true,
			wantPrompt:  false,
			wantVerdict: FrameActive,
		},
		{
			name:        "queued hint with ANSI styling in composer",
			pane:        "────────────────────────────────────────\n> \x1b[2mPress up to edit queued messages\x1b[0m\n────────────────────────────────────────\n? for shortcuts    Gemini Pro\n",
			wantBusy:    true,
			wantPrompt:  false,
			wantVerdict: FrameActive,
		},
		{
			name:        "queued hint on same footer row as shortcuts",
			pane:        antigravityQueuedInFooterPane,
			wantBusy:    true,
			wantPrompt:  false,
			wantVerdict: FrameActive,
		},
		{
			name:        "queued hint on second footer row",
			pane:        antigravityQueuedSecondFooterRowPane,
			wantBusy:    true,
			wantPrompt:  false,
			wantVerdict: FrameActive,
		},
		{
			name:        "queued hint immediately above composer top rule",
			pane:        antigravityQueuedAboveComposerPane,
			wantBusy:    true,
			wantPrompt:  false,
			wantVerdict: FrameActive,
		},
		{
			name:        "queued phrase quoted in transcript above idle composer",
			pane:        antigravityQueuedQuotedInTranscriptPane,
			wantBusy:    false,
			wantPrompt:  true,
			wantVerdict: FrameWaiting,
		},
		{
			name:        "stale queued composer above newer idle composer",
			pane:        antigravityQueuedStaleComposerPane,
			wantBusy:    false,
			wantPrompt:  true,
			wantVerdict: FrameWaiting,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := NewSession("antigravity-queued", t.TempDir())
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
