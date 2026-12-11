package tmux

import "testing"

// Devin CLI (`devin`): tmux-layer detection tests.
//
// The busy/status vocabulary asserted here comes from a running devin pane
// (live capture: "⠇ Running tools · 5m 13s (esc twice to interrupt)") and
// the status-line strings embedded in the binary ("Devin is awaiting
// instructions", "blocked:kind=…", "Devin crashed. …", "Devin went to
// sleep"), matching the provenance comment on the preset in patterns.go.

const (
	devinBusyStatusLine = "⠇ Running tools · 5m 13s (esc twice to interrupt)"
	devinBusyComposer   = "❭ Guide Devin while it works"
	devinIdleComposer   = "❭ Ask Devin to build features, fix bugs, or work on your code"
	devinIdleFooterHint = "Type @ to mention files and add them as context"
	devinBlockedLine    = "blocked:kind=question"
	devinAwaitingBanner = "Devin is awaiting instructions"
)

func TestDetectToolFromCommand_Devin(t *testing.T) {
	tests := []struct {
		name    string
		command string
		want    string
	}{
		{"bare devin", "devin", "devin"},
		{"devin with resume flag", "devin --resume luminous-macaroni", "devin"},
		{"devin continue", "devin -c", "devin"},
		{"absolute path", "/usr/local/bin/devin", "devin"},
		// agent-deck's own launch string can put env assignments first, so
		// the program is not fields[0].
		{"env-prefixed launch", "AGENTDECK_TOOL=devin DEVIN_HOME=/home/u/.devin devin", "devin"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := detectToolFromCommand(tt.command); got != tt.want {
				t.Fatalf("detectToolFromCommand(%q) = %q, want %q", tt.command, got, tt.want)
			}
		})
	}
}

func TestDetectToolFromCommand_Devin_Negative(t *testing.T) {
	// "devin" is five very common letters on a Devin user's machine — path
	// and directory names carry it (agent-deck's own devin worktrees
	// included). Only the command-position token may classify, same guard
	// as dsh: incidental argument text is not evidence.
	tests := []string{
		"devin-tool",
		"/home/u/agent-deck/.worktrees/devin-tool/bin/x",
		"echo devin",
		"grep devin README.md",
		"cat devin.log",
		"git -C /tmp/devin-proj status",
		"nodevin",
		"my-wrapper devin --flag",
	}
	for _, cmd := range tests {
		t.Run(cmd, func(t *testing.T) {
			if got := detectToolFromCommand(cmd); got == "devin" {
				t.Fatalf("detectToolFromCommand(%q) = %q, should NOT match devin", cmd, got)
			}
		})
	}
}

func TestDefaultRawPatterns_Devin(t *testing.T) {
	raw := DefaultRawPatterns("devin")
	if raw == nil {
		t.Fatal("DefaultRawPatterns(\"devin\") = nil, want a preset")
	}

	resolved, err := CompilePatterns(raw)
	if err != nil {
		t.Fatalf("CompilePatterns: %v", err)
	}

	// The live status line is the busy signal, and so is the busy-state
	// composer placeholder.
	for _, line := range []string{devinBusyStatusLine, devinBusyComposer} {
		busyMatched := false
		for _, s := range resolved.BusyStrings {
			if containsFold(line, s) {
				busyMatched = true
			}
		}
		for _, re := range resolved.BusyRegexps {
			if re.MatchString(line) {
				busyMatched = true
			}
		}
		if !busyMatched {
			t.Errorf("no busy pattern matches %q", line)
		}
	}

	// The idle composer placeholder and footer hint are the waiting
	// signals. Plain patterns land in PromptStrings, not PromptRegexps.
	for _, line := range []string{devinIdleComposer, devinIdleFooterHint} {
		promptMatched := false
		for _, s := range resolved.PromptStrings {
			if containsFold(line, s) {
				promptMatched = true
			}
		}
		for _, re := range resolved.PromptRegexps {
			if re.MatchString(line) {
				promptMatched = true
			}
		}
		if !promptMatched {
			t.Errorf("no prompt pattern matches %q", line)
		}
		// Idle signals must NOT read as busy, or a waiting pane would show a
		// spinner forever (busy is checked before prompt in the detector).
		for _, s := range resolved.BusyStrings {
			if containsFold(line, s) {
				t.Errorf("busy pattern %q matches idle frame %q", s, line)
			}
		}
	}

	// A blocked turn (question/permission/auth) waits on the user: prompt,
	// never busy.
	for _, s := range resolved.BusyStrings {
		if containsFold(devinBlockedLine, s) {
			t.Errorf("busy pattern %q matches a blocked turn", s)
		}
	}
}

func TestPromptDetector_Devin(t *testing.T) {
	d := NewPromptDetector("devin")

	if d.HasPrompt(devinBusyStatusLine) {
		t.Error("a live status line was reported as waiting")
	}
	if d.HasPrompt(devinBusyComposer) {
		t.Error("the busy-state composer was reported as waiting")
	}
	if !d.HasPrompt(devinIdleComposer) {
		t.Error("the idle composer was not detected as waiting")
	}
	if !d.HasPrompt(devinBlockedLine) {
		t.Error("a blocked turn was not detected as waiting")
	}
	if !d.HasPrompt(devinAwaitingBanner) {
		t.Error("the awaiting-instructions banner was not detected as waiting")
	}
	// Busy wins over the composer: a wrapped status line can sit next to an
	// idle hint from the previous frame.
	if d.HasPrompt(devinBusyStatusLine + "\n" + devinIdleComposer) {
		t.Error("busy did not win over the idle composer")
	}
	// The arm ADDS to the previous behaviour: anything the cues do not
	// explain still falls through to the generic shell heuristic, same as
	// the deepseek arm.
	if !d.HasPrompt("user@host:~/proj$ ") {
		t.Error("the generic fallback was lost")
	}
}

// A status word quoted in the transcript is not the live status line: with
// the idle composer below it the pane is waiting (review of #3346). A live
// status line above a stale idle hint is still busy.
func TestDevin_TranscriptStatusWordIsNotBusy(t *testing.T) {
	transcriptQuote := "Running tools is optional.\n" + devinIdleComposer
	d := NewPromptDetector("devin")
	if !d.HasPrompt(transcriptQuote) {
		t.Error("a transcript line starting with a status word held the idle pane busy")
	}
	if got := ClassifyPaneFrame("devin", transcriptQuote); got != FrameWaiting {
		t.Errorf("ClassifyPaneFrame = %s, want %s", got, FrameWaiting)
	}
	if d.HasPrompt(devinBusyStatusLine + "\n" + devinIdleComposer) {
		t.Error("the live status line above a stale idle hint no longer reads busy")
	}
	if got := ClassifyPaneFrame("devin", devinBusyStatusLine+"\n"+devinBusyComposer); got != FrameActive {
		t.Errorf("ClassifyPaneFrame(busy) = %s, want %s", got, FrameActive)
	}
}
