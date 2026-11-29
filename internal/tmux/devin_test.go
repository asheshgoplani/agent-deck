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
	devinIdleComposer   = "Type @ to mention files · Use /help to see all available slash commands"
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

	// The live status line is the busy signal.
	busyMatched := false
	for _, s := range resolved.BusyStrings {
		if containsFold(devinBusyStatusLine, s) {
			busyMatched = true
		}
	}
	for _, re := range resolved.BusyRegexps {
		if re.MatchString(devinBusyStatusLine) {
			busyMatched = true
		}
	}
	if !busyMatched {
		t.Errorf("no busy pattern matches the live status line %q", devinBusyStatusLine)
	}

	// The idle composer hint is the waiting signal.
	promptMatched := false
	for _, re := range resolved.PromptRegexps {
		if re.MatchString(devinIdleComposer) {
			promptMatched = true
		}
	}
	if !promptMatched {
		t.Errorf("no prompt pattern matches the idle composer %q", devinIdleComposer)
	}
	// The composer must NOT read as busy.
	for _, s := range resolved.BusyStrings {
		if containsFold(devinIdleComposer, s) {
			t.Errorf("busy pattern %q matches the idle composer", s)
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
