package session

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"
)

// An error a failed spawn returns may carry a credential or the session
// prompt anywhere in its chain, not only in its own text: in a child reached
// through Unwrap() []error, or in a field of a typed cause whose text is
// clean (exec.ExitError keeps the child's stderr). For a session with a
// prompt the returned error is always the redacted wrapper, which hands no
// error of the original chain out. A session without a prompt still gets its
// own error back when nothing in the chain needs redaction, and the chain
// check reads the children of both unwrap forms.

const chainCredential = "SECRETCHAIN"

var errChainSentinel = errors.New("chain sentinel")

// chainCredentialCause is a typed cause whose text carries a credential.
type chainCredentialCause struct{}

func (*chainCredentialCause) Error() string {
	return "launcher rejected --api-key=" + chainCredential
}

// bothUnwrapError has a clean text and implements both unwrap forms: the
// single form leads to a clean sentinel, the list form to children that
// carry a credential and the session prompt.
type bothUnwrapError struct {
	single error
	list   []error
}

func (e *bothUnwrapError) Error() string   { return "launcher failed" }
func (e *bothUnwrapError) Unwrap() error   { return e.single }
func (e *bothUnwrapError) Unwrap() []error { return e.list }

// walkBothUnwrapForms returns every error reachable from err through either
// unwrap form, err included (bounded, so a cycle cannot hang the test).
func walkBothUnwrapForms(err error) []error {
	var out []error
	queue := []error{err}
	for len(queue) > 0 && len(out) < 1000 {
		e := queue[0]
		queue = queue[1:]
		if e == nil {
			continue
		}
		out = append(out, e)
		if u, ok := e.(interface{ Unwrap() error }); ok {
			queue = append(queue, u.Unwrap())
		}
		if u, ok := e.(interface{ Unwrap() []error }); ok {
			queue = append(queue, u.Unwrap()...)
		}
	}
	return out
}

func TestSpawnDiagnostics_RedactedErrorChecksBothUnwrapForms(t *testing.T) {
	for name, query := range map[string]string{
		"with a prompt":    promptRedactionQuery,
		"without a prompt": "",
	} {
		t.Run(name, func(t *testing.T) {
			inst := NewInstanceWithTool("guard-test", t.TempDir(), "claude")
			inst.StartupQuery = query

			inner := &bothUnwrapError{
				single: errChainSentinel,
				list: []error{
					&chainCredentialCause{},
					errors.New("tool echoed: " + promptRedactionQuery),
				},
			}
			raw := fmt.Errorf("start failed: %w", inner)
			if strings.Contains(raw.Error(), chainCredential) || strings.Contains(raw.Error(), promptRedactionMarker) {
				t.Fatalf("precondition: the outer text must look clean: %q", raw.Error())
			}

			got := inst.spawnPromptError(raw)
			if got == error(raw) {
				t.Fatalf("the original error came back although a child of its Unwrap() []error carries a credential")
			}
			for _, e := range []error{got, fmt.Errorf("failed to start tmux session: %w", got)} {
				var cred *chainCredentialCause
				if errors.As(e, &cred) {
					t.Errorf("errors.As handed out the credential-carrying child")
				}
				var both *bothUnwrapError
				if errors.As(e, &both) {
					t.Errorf("errors.As handed out the error whose children carry the credential")
				}
				for u := errors.Unwrap(e); u != nil; u = errors.Unwrap(u) {
					if strings.Contains(u.Error(), chainCredential) {
						t.Errorf("errors.Unwrap reached the credential: %q", u.Error())
					}
				}
				for _, r := range walkBothUnwrapForms(e) {
					if strings.Contains(r.Error(), chainCredential) {
						t.Errorf("a walk of both unwrap forms reached the credential: %q", r.Error())
					}
					if query != "" && strings.Contains(r.Error(), promptRedactionMarker) {
						t.Errorf("a walk of both unwrap forms reached the prompt: %q", r.Error())
					}
					if _, ok := r.(*bothUnwrapError); ok {
						t.Errorf("a walk of both unwrap forms reached the original error")
					}
				}
				if !errors.Is(e, errChainSentinel) {
					t.Errorf("errors.Is no longer finds the sentinel")
				}
			}
		})
	}
}

// exitErrorWithStderr runs a child that writes a credential to stderr and
// exits 1, and returns the *exec.ExitError Output reports: its text is
// "exit status 1", its Stderr field holds the credential.
func exitErrorWithStderr(t *testing.T) *exec.ExitError {
	t.Helper()
	_, err := exec.Command("sh", "-c", "echo PASSWORD=hunter2 >&2; exit 1").Output()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("precondition: want an *exec.ExitError, got %T: %v", err, err)
	}
	if exitErr.Error() != "exit status 1" || !strings.Contains(string(exitErr.Stderr), "hunter2") {
		t.Fatalf("precondition: text %q, stderr %q", exitErr.Error(), exitErr.Stderr)
	}
	return exitErr
}

func TestSpawnDiagnostics_PromptSessionErrorHandsOutNoExitError(t *testing.T) {
	for name, query := range map[string]string{
		"startup query":    promptRedactionQuery,
		"quoted credential": quotedCredentialPrompt,
	} {
		t.Run(name, func(t *testing.T) {
			inst := NewInstanceWithTool("guard-test", t.TempDir(), "claude")
			inst.StartupQuery = query
			raw := fmt.Errorf("tmux start: %w", errors.Join(exitErrorWithStderr(t), errChainSentinel))

			got := inst.spawnPromptError(raw)
			if got == error(raw) {
				t.Fatalf("a session with a prompt got its original error back")
			}
			if want := redactSpawnPromptLines(raw.Error(), inst.spawnPromptTexts()); got.Error() != want {
				t.Errorf("error text = %q, want the redacted text of the chain %q", got.Error(), want)
			}
			if errors.Unwrap(got) != nil {
				t.Errorf("the redacted error unwraps")
			}
			if len(walkBothUnwrapForms(got)) != 1 {
				t.Errorf("a walk of both unwrap forms reached past the redacted error")
			}
			for _, e := range []error{got, fmt.Errorf("failed to start tmux session: %w", got)} {
				var exitErr *exec.ExitError
				if errors.As(e, &exitErr) {
					t.Errorf("errors.As handed out the exit error, stderr %q", exitErr.Stderr)
				}
				if !errors.Is(e, errChainSentinel) {
					t.Errorf("errors.Is no longer finds the sentinel")
				}
			}
		})
	}

	// A session without a prompt keeps today's behaviour: a chain with
	// nothing to redact in its text comes back as it is.
	t.Run("without a prompt", func(t *testing.T) {
		inst := NewInstanceWithTool("guard-test", t.TempDir(), "claude")
		raw := fmt.Errorf("tmux start: %w", exitErrorWithStderr(t))
		if got := inst.spawnPromptError(raw); got != error(raw) {
			t.Errorf("a session without a prompt lost its clean error: %T %v", got, got)
		}
	})
}
