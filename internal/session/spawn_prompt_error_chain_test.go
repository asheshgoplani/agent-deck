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
// through Unwrap() []error under an Unwrap() error parent, or in a field of a
// typed cause whose text is clean (exec.ExitError keeps the child's stderr).
// For a session with a prompt the returned error is always the redacted
// wrapper, which hands no error of the original chain out. A session without
// a prompt still gets its own error back when nothing in the chain needs
// redaction, and the chain check reads the children of both unwrap forms.
//
// Go does not let one type declare both Unwrap() error and Unwrap() []error
// (they share a name), so the two forms are mixed along the chain instead:
// a single-unwrap parent whose child has the list form.

const chainCredential = "SECRETCHAIN"

var errChainSentinel = errors.New("chain sentinel")

// chainCredentialCause is a typed cause whose text carries a credential.
type chainCredentialCause struct{}

func (*chainCredentialCause) Error() string {
	return "launcher rejected --api-key=" + chainCredential
}

// chainFieldCause is a typed cause with a clean text that keeps the session
// prompt and a credential in a field, as exec.ExitError keeps stderr.
type chainFieldCause struct{ Output string }

func (*chainFieldCause) Error() string { return "child exited" }

// singleUnwrapError has a clean text and the single unwrap form.
type singleUnwrapError struct{ inner error }

func (e *singleUnwrapError) Error() string { return "launcher failed" }
func (e *singleUnwrapError) Unwrap() error { return e.inner }

// listUnwrapError has a clean text and the list unwrap form.
type listUnwrapError struct{ list []error }

func (e *listUnwrapError) Error() string   { return "launch steps failed" }
func (e *listUnwrapError) Unwrap() []error { return e.list }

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
	fieldValue := "PASSWORD=hunter2 " + promptRedactionQuery
	cases := map[string]struct {
		query string
		// child is the list-form child under test: a credential in its
		// text (caught by the chain check in any session) or a credential
		// and the prompt in a field only (no text check can see it, so only
		// a session with a prompt withholds it).
		child error
	}{
		"with a prompt, credential in a child's text":     {promptRedactionQuery, &chainCredentialCause{}},
		"with a prompt, prompt and credential in a field": {promptRedactionQuery, &chainFieldCause{Output: fieldValue}},
		"without a prompt, credential in a child's text":  {"", &chainCredentialCause{}},
		"with a prompt, prompt in a child's text":         {promptRedactionQuery, errors.New("tool echoed: " + promptRedactionQuery)},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			inst := NewInstanceWithTool("guard-test", t.TempDir(), "claude")
			inst.StartupQuery = tc.query

			inner := &singleUnwrapError{inner: &listUnwrapError{list: []error{errChainSentinel, tc.child}}}
			raw := fmt.Errorf("start failed: %w", inner)
			if strings.Contains(raw.Error(), chainCredential) || strings.Contains(raw.Error(), promptRedactionMarker) {
				t.Fatalf("precondition: the outer text must look clean: %q", raw.Error())
			}
			var pre *chainCredentialCause
			var preField *chainFieldCause
			if !errors.As(raw, &pre) && !errors.As(raw, &preField) && !strings.Contains(fmt.Sprint(walkBothUnwrapForms(raw)), promptRedactionMarker) {
				t.Fatalf("precondition: the child must be reachable from the original error")
			}

			got := inst.spawnPromptError(raw)
			if got == error(raw) {
				t.Errorf("the original error came back")
			}
			for _, e := range []error{got, fmt.Errorf("failed to start tmux session: %w", got)} {
				var cred *chainCredentialCause
				if errors.As(e, &cred) {
					t.Errorf("errors.As handed out the credential-carrying child")
				}
				var field *chainFieldCause
				if errors.As(e, &field) {
					t.Errorf("errors.As handed out the child whose field carries %q", field.Output)
				}
				var single *singleUnwrapError
				if errors.As(e, &single) {
					t.Errorf("errors.As handed out the original single-unwrap error")
				}
				var list *listUnwrapError
				if errors.As(e, &list) {
					t.Errorf("errors.As handed out the original list-unwrap error")
				}
				for u := errors.Unwrap(e); u != nil; u = errors.Unwrap(u) {
					if strings.Contains(u.Error(), chainCredential) || strings.Contains(u.Error(), promptRedactionMarker) {
						t.Errorf("errors.Unwrap reached %q", u.Error())
					}
				}
				for _, r := range walkBothUnwrapForms(e) {
					if strings.Contains(r.Error(), chainCredential) || strings.Contains(r.Error(), promptRedactionMarker) {
						t.Errorf("a walk of both unwrap forms reached %q", r.Error())
					}
					switch r.(type) {
					case *singleUnwrapError, *listUnwrapError, *chainCredentialCause, *chainFieldCause:
						t.Errorf("a walk of both unwrap forms reached an error of the original chain: %T", r)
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
		"startup query":     promptRedactionQuery,
		"quoted credential": quotedCredentialPrompt,
	} {
		t.Run(name, func(t *testing.T) {
			inst := NewInstanceWithTool("guard-test", t.TempDir(), "claude")
			inst.StartupQuery = query
			raw := fmt.Errorf("tmux start: %w", errors.Join(exitErrorWithStderr(t), errChainSentinel))

			got := inst.spawnPromptError(raw)
			if got == error(raw) {
				t.Errorf("a session with a prompt got its original error back")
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
