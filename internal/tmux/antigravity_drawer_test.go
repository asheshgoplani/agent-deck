package tmux

import (
	"os"
	"strings"
	"testing"
)

// Synthetic and redacted live Antigravity CLI pane fixtures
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

	capture, err := os.ReadFile("testdata/agy-drawer.txt")
	if err != nil {
		t.Fatal(err)
	}
	tall := strings.Repeat("  ● timer running\n", 30) + rule
	tests := []struct {
		name        string
		pane        string
		wantBusy    bool
		wantPrompt  bool
		wantVerdict FrameVerdict
	}{
		{"subagent only", idleComposer + "  ● Agent(worker) Generating\n" + rule + "? for shortcuts · 1 subagent(s)\n", false, true, FrameWaiting},
		{"busy during redraw", idleComposer + timerDrawer + "esc to cancel · 1 task(s)\n" + idleComposer, true, false, FrameActive},
		{"queued during redraw", queuedComposer + timerDrawer + "? for shortcuts · 1 task(s)\n" + rule, true, false, FrameActive},
		{"rule in command", idleComposer + "  ● echo ───── running\n" + rule + "? for shortcuts · 1 task(s)\n", false, true, FrameWaiting},
		{"redacted live agy capture", string(capture), false, true, FrameWaiting},
		{"tall busy drawer", idleComposer + tall + "esc to cancel · 30 task(s)\n", true, false, FrameActive},
		{"tall queued drawer", queuedComposer + tall + "? for shortcuts · 30 task(s)\n", true, false, FrameActive},
		{"indented stale queued drawer", queuedComposer + "  ● timer running\n  " + rule + "? for shortcuts\n  Turn completed.\n  " + rule + "  >\n  " + rule + "? for shortcuts\n", false, true, FrameWaiting},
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

func TestAntigravityDrawerRejectsUnsafeFrames(t *testing.T) {
	const composer = "────────\n>\n────────\n"
	const task = "  ● timer running\n"
	const footer = "────────\n? for shortcuts · 1 task(s)\n"
	const ready = composer + task + footer
	for name, pane := range map[string]string{
		"options":        composer + task + "  ❯ 1. Yes\n    2. No\n" + footer,
		"question":       composer + task + "  Allow this action?  \n" + footer,
		"menu in drawer": composer + task + "  Trust this folder?\n  1. Yes\n" + footer,
	} {
		t.Run(name, func(t *testing.T) {
			if !antigravityMenuAfterFooter(pane) || NewPromptDetector("antigravity").HasPrompt(pane) {
				t.Fatal("menu must block both the input gate and readiness")
			}
		})
	}
	for name, pane := range map[string]string{
		"no task count":             composer + task + "────────\n? for shortcuts\n",
		"partial redraw":            ready + composer,
		"indented redraw":           ready + "  ────────\n  >\n  ────────\n",
		"new rule":                  ready + "\t────────\n",
		"plain partial redraw":      composer + "? for shortcuts\n" + composer,
		"indented prompt in drawer": composer + task + "  >\n" + footer,
	} {
		t.Run(name, func(t *testing.T) {
			if NewPromptDetector("antigravity").HasPrompt(pane) {
				t.Fatal("unsafe frame accepted as ready")
			}
		})
	}
}

func TestAntigravityBusyPatternWindows(t *testing.T) {
	const rule = "────────\n"
	const idle = rule + ">\n" + rule
	const queued = rule + "> Press up to edit queued messages\n" + rule
	tall := strings.Repeat("  ● timer running\n", 30) + rule
	raw := MergeRawPatterns(DefaultRawPatterns("antigravity"), nil, &RawPatterns{BusyPatterns: []string{"re:custom-busy"}})
	patterns, err := CompilePatterns(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, tool, pane string
		busy             bool
	}{
		{"stale custom marker", "antigravity", rule + "custom-busy\n" + strings.Repeat("text\n", 30) + idle + "? for shortcuts\n", false},
		{"recent custom marker", "antigravity", "custom-busy\n" + idle + "? for shortcuts\n", true},
		{"inherited busy", "wrapper", idle + tall + "esc to cancel · 30 task(s)\n", true},
		{"inherited queued", "wrapper", queued + tall + "? for shortcuts · 30 task(s)\n", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := NewSession("drawer", t.TempDir())
			s.customToolName = tt.tool
			s.SetPatterns(patterns)
			if got := s.hasBusyIndicator(tt.pane); got != tt.busy {
				t.Fatalf("busy = %v, want %v", got, tt.busy)
			}
		})
	}
}

func BenchmarkAntigravityHasPrompt(b *testing.B) {
	d := NewPromptDetector("antigravity")
	prefix := strings.Repeat("transcript line\n", 196) + "────────\n>\n────────\n"
	for name, tail := range map[string]string{"plain": "? for shortcuts\n", "drawer": "  ● timer running\n────────\n? for shortcuts · 1 task(s)\n"} {
		b.Run(name, func(b *testing.B) {
			pane := prefix + tail
			for b.Loop() {
				if !d.HasPrompt(pane) {
					b.Fatal("expected ready")
				}
			}
		})
	}
}
