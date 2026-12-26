package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/testutil"
)

// With --require-input-prompt (voice) a send into a running turn is refused,
// types nothing and says that the program is working, not only that there is
// no prompt.
func TestStrictSendSaysTheProgramIsWorking(t *testing.T) {
	var rows testutil.Rows
	for tool, want := range map[string]string{"gemini": "Gemini CLI", "copilot": "Copilot CLI", "opencode": "OpenCode"} {
		files, err := filepath.Glob("../../internal/send/testdata/input_boxes/" + tool + "-*-work*.txt")
		if err != nil || len(files) == 0 {
			t.Fatalf("%s: no working screens: %v", tool, err)
		}
		for _, file := range files {
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			rows.Add(filepath.Base(file), func(t *testing.T) {
				pane := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{string(raw)}}
				gated := send.Gated(pane, tool)
				guard := &promptGuardTarget{sendRetryTarget: gated, tool: tool}
				refusal := guard.SendKeysAndEnter("hello")
				if refusal != nil && errors.Is(refusal, errInputPromptUnavailable) {
					_, refusal = guard.refusal()
				}
				if refusal == nil || !strings.Contains(refusal.Error(), want+" is working") || !strings.Contains(refusal.Error(), "no keys typed") {
					t.Errorf("%s: %v", filepath.Base(file), refusal)
				}
			})
		}
	}
	rows.Run(t, 8)
}
