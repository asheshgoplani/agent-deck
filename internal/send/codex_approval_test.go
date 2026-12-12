package send

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

const codexExecApprovalPrompt = `• Running curl https://example.com

  Would you like to run the following command?

  $ curl https://example.com

› 1. Yes, proceed (y)
  2. Yes, and don't ask again for commands that start with ` + "`curl`" + ` (p)
  3. No, and tell Codex what to do differently (esc)
`

type fakeCodexApprovalTarget struct {
	captures []string
	index    int
	sent     []string
	sendErr  error
}

func (f *fakeCodexApprovalTarget) CapturePaneFresh() (string, error) {
	if len(f.captures) == 0 {
		return "", errors.New("no captures configured")
	}
	idx := f.index
	if idx >= len(f.captures) {
		idx = len(f.captures) - 1
	}
	f.index++
	return f.captures[idx], nil
}

func (f *fakeCodexApprovalTarget) SendNamedKey(key string) error {
	f.sent = append(f.sent, key)
	return f.sendErr
}

func TestDetectCodexApprovalPrompt_RequiresLiveSelectedMenu(t *testing.T) {
	if got := detectCodexApprovalPrompt(codexExecApprovalPrompt); got == nil {
		t.Fatal("expected live Codex approval prompt to be detected")
	}

	staleHistoryAndComposer := strings.Replace(codexExecApprovalPrompt, "› 1.", "  1.", 1) +
		"\n› 1\n  gpt-5.4 · /tmp/project\n"
	if got := detectCodexApprovalPrompt(staleHistoryAndComposer); got != nil {
		t.Fatal("stale approval history plus a normal composer must not be detected")
	}
}

func TestApproveCodexPrompt_OnceSendsOneDigitWithoutEnter(t *testing.T) {
	target := &fakeCodexApprovalTarget{
		captures: []string{
			codexExecApprovalPrompt,
			codexExecApprovalPrompt,
			"• Running curl https://example.com\n  press esc to interrupt\n",
		},
	}

	result, err := ApproveCodexPrompt(target, "once", CodexApprovalOptions{
		VerifyTimeout: 50 * time.Millisecond,
		PollInterval:  time.Millisecond,
	})
	if err != nil {
		t.Fatalf("ApproveCodexPrompt: %v", err)
	}
	if len(target.sent) != 1 || target.sent[0] != "1" {
		t.Fatalf("sent keys = %v, want exactly [1]", target.sent)
	}
	if !result.KeySent || !result.Verified || result.OptionNumber != 1 {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestApproveCodexPrompt_AlwaysSelectsDisplayedPersistentOption(t *testing.T) {
	target := &fakeCodexApprovalTarget{
		captures: []string{
			codexExecApprovalPrompt,
			codexExecApprovalPrompt,
			"› Continue with another task\n",
		},
	}

	result, err := ApproveCodexPrompt(target, "always", CodexApprovalOptions{
		VerifyTimeout: 50 * time.Millisecond,
		PollInterval:  time.Millisecond,
	})
	if err != nil {
		t.Fatalf("ApproveCodexPrompt: %v", err)
	}
	if len(target.sent) != 1 || target.sent[0] != "2" {
		t.Fatalf("sent keys = %v, want exactly [2]", target.sent)
	}
	if result.OptionNumber != 2 {
		t.Fatalf("option number = %d, want 2", result.OptionNumber)
	}
}

func TestApproveCodexPrompt_NumericChoiceMustBeDisplayed(t *testing.T) {
	target := &fakeCodexApprovalTarget{captures: []string{codexExecApprovalPrompt}}

	_, err := ApproveCodexPrompt(target, "4", CodexApprovalOptions{})
	if err == nil || !strings.Contains(err.Error(), "not displayed") {
		t.Fatalf("expected not-displayed error, got %v", err)
	}
	if len(target.sent) != 0 {
		t.Fatalf("must fail before sending; sent %v", target.sent)
	}
}

func TestApproveCodexPrompt_RejectsMultiDigitOption(t *testing.T) {
	// Options must be numbered 1..n, so reaching 10 takes a full menu.
	var rows []string
	for n := 3; n <= 9; n++ {
		rows = append(rows, fmt.Sprintf("  %d. Yes, variant %d", n, n))
	}
	rows = append(rows, "  10. No, and tell Codex what to do differently (esc)")
	prompt := strings.Replace(codexExecApprovalPrompt,
		"  3. No, and tell Codex what to do differently (esc)",
		strings.Join(rows, "\n"), 1)
	target := &fakeCodexApprovalTarget{captures: []string{prompt}}

	_, err := ApproveCodexPrompt(target, "10", CodexApprovalOptions{})
	if err == nil || !strings.Contains(err.Error(), "single keypress") {
		t.Fatalf("expected single-keypress error, got %v", err)
	}
	if len(target.sent) != 0 {
		t.Fatalf("multi-digit option must fail before sending; sent %v", target.sent)
	}
}

func TestApproveCodexPrompt_HighlightMovementDoesNotVerify(t *testing.T) {
	moved := strings.Replace(codexExecApprovalPrompt, "› 1.", "  1.", 1)
	moved = strings.Replace(moved, "  2.", "› 2.", 1)
	target := &fakeCodexApprovalTarget{
		captures: []string{codexExecApprovalPrompt, codexExecApprovalPrompt, moved},
	}

	result, err := ApproveCodexPrompt(target, "1", CodexApprovalOptions{
		VerifyTimeout: 2 * time.Millisecond,
		PollInterval:  100 * time.Microsecond,
	})
	if err == nil || !strings.Contains(err.Error(), "did not clear") {
		t.Fatalf("highlight movement must not verify the prompt, got %v", err)
	}
	if !result.KeySent || result.Verified {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestApproveCodexPrompt_FailsClosedWhenPromptChangesBeforeSend(t *testing.T) {
	changed := strings.Replace(
		codexExecApprovalPrompt,
		"curl https://example.com",
		"curl https://openai.com",
		-1,
	)
	target := &fakeCodexApprovalTarget{
		captures: []string{codexExecApprovalPrompt, changed},
	}

	_, err := ApproveCodexPrompt(target, "1", CodexApprovalOptions{})
	if err == nil || !strings.Contains(err.Error(), "changed before") {
		t.Fatalf("expected changed-prompt error, got %v", err)
	}
	if len(target.sent) != 0 {
		t.Fatalf("changed prompt must not receive a key; sent %v", target.sent)
	}
}

func TestApproveCodexPrompt_DoesNotRetryUnverifiedKey(t *testing.T) {
	target := &fakeCodexApprovalTarget{
		captures: []string{codexExecApprovalPrompt},
	}

	result, err := ApproveCodexPrompt(target, "1", CodexApprovalOptions{
		VerifyTimeout: 2 * time.Millisecond,
		PollInterval:  100 * time.Microsecond,
	})
	if err == nil || !strings.Contains(err.Error(), "not retrying automatically") {
		t.Fatalf("expected bounded verification error, got %v", err)
	}
	if len(target.sent) != 1 || target.sent[0] != "1" {
		t.Fatalf("sent keys = %v, want exactly one [1]", target.sent)
	}
	if !result.KeySent || result.Verified {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestInspectCodexApprovalPrompt_ReadsWithoutSendingKeys(t *testing.T) {
	target := &fakeCodexApprovalTarget{captures: []string{codexExecApprovalPrompt}}
	prompt, err := InspectCodexApprovalPrompt(target)
	if err != nil {
		t.Fatalf("InspectCodexApprovalPrompt: %v", err)
	}
	if prompt == nil || prompt.Fingerprint == "" {
		t.Fatalf("expected a prompt with a fingerprint, got %+v", prompt)
	}
	if !strings.Contains(prompt.Question, "Would you like to run the following command?") ||
		!strings.Contains(prompt.Question, "$ curl https://example.com") {
		t.Fatalf("question = %q", prompt.Question)
	}
	if len(prompt.Options) != 3 || prompt.Options[0].Number != 1 || prompt.Options[0].Label != "Yes, proceed (y)" ||
		prompt.Options[2].Number != 3 || !strings.HasPrefix(prompt.Options[2].Label, "No,") {
		t.Fatalf("options = %+v", prompt.Options)
	}
	if len(target.sent) != 0 || target.index != 1 {
		t.Fatalf("inspect must capture once and send nothing; captures=%d sent=%v", target.index, target.sent)
	}
}

func TestInspectCodexApprovalPrompt_NoPrompt(t *testing.T) {
	target := &fakeCodexApprovalTarget{captures: []string{"› \n  gpt-5.4 · /tmp/project\n"}}
	prompt, err := InspectCodexApprovalPrompt(target)
	if err != nil || prompt != nil {
		t.Fatalf("got %+v, %v; want nil, nil", prompt, err)
	}
	if _, err := InspectCodexApprovalPrompt(nil); err == nil {
		t.Fatal("nil target must be an error")
	}
}

func TestApproveCodexPrompt_ExpectedFingerprint(t *testing.T) {
	inspected, err := InspectCodexApprovalPrompt(&fakeCodexApprovalTarget{captures: []string{codexExecApprovalPrompt}})
	if err != nil || inspected == nil {
		t.Fatalf("inspect: %+v, %v", inspected, err)
	}
	other := strings.Replace(codexExecApprovalPrompt, "example.com", "example.org", 2)

	for _, tc := range []struct {
		name     string
		captures []string
		expected string
		wantErr  error
		wantSent []string
	}{
		{name: "same prompt", captures: []string{codexExecApprovalPrompt, codexExecApprovalPrompt, codexIdleComposerFrame}, expected: inspected.Fingerprint, wantSent: []string{"1"}},
		{name: "different prompt", captures: []string{other}, expected: inspected.Fingerprint, wantErr: ErrCodexApprovalPromptChanged},
		{name: "prompt gone", captures: []string{""}, expected: inspected.Fingerprint, wantErr: ErrNoCodexApprovalPrompt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := &fakeCodexApprovalTarget{captures: tc.captures}
			result, err := ApproveCodexPrompt(target, "1", CodexApprovalOptions{
				VerifyTimeout:       10 * time.Millisecond,
				PollInterval:        time.Millisecond,
				ExpectedFingerprint: tc.expected,
			})
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) || result.KeySent {
					t.Fatalf("err = %v, result = %+v; want %v and no key", err, result, tc.wantErr)
				}
			} else if err != nil || !result.Verified {
				t.Fatalf("err = %v, result = %+v", err, result)
			}
			if strings.Join(target.sent, ",") != strings.Join(tc.wantSent, ",") {
				t.Fatalf("sent = %v, want %v", target.sent, tc.wantSent)
			}
		})
	}
}

func TestApproveCodexPrompt_KeyAttempted(t *testing.T) {
	captureFails := &fakeCodexApprovalTarget{}
	result, err := ApproveCodexPrompt(captureFails, "1", CodexApprovalOptions{})
	if err == nil || result.KeyAttempted || result.KeySent || len(captureFails.sent) != 0 {
		t.Fatalf("capture failure: err=%v result=%+v sent=%v", err, result, captureFails.sent)
	}

	sendFails := &fakeCodexApprovalTarget{captures: []string{codexExecApprovalPrompt}, sendErr: errors.New("send-keys failed")}
	result, err = ApproveCodexPrompt(sendFails, "1", CodexApprovalOptions{})
	if err == nil || !result.KeyAttempted || result.KeySent {
		t.Fatalf("send failure: err=%v result=%+v", err, result)
	}

	ok := &fakeCodexApprovalTarget{captures: []string{codexExecApprovalPrompt, codexExecApprovalPrompt, ""}}
	result, err = ApproveCodexPrompt(ok, "1", CodexApprovalOptions{VerifyTimeout: 10 * time.Millisecond, PollInterval: time.Millisecond})
	if err != nil || !result.KeyAttempted || !result.KeySent {
		t.Fatalf("success: err=%v result=%+v", err, result)
	}
}
