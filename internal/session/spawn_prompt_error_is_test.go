package session

import (
	"errors"
	"fmt"
	"runtime/debug"
	"testing"
	"time"
)

// The redacted error a failed spawn returns answers errors.Is by walking the
// original chain itself. That walk follows both unwrap forms and stops after
// spawnPromptMaxChainErrors visited errors, so a chain that loops back on
// itself cannot hang the caller (errors.Is in the standard library loops
// forever on such a chain), and an error further down than the bound is not
// found.

var (
	errIsOtherSentinel = errors.New("some other sentinel")
	errIsMethodTarget  = errors.New("matched by an Is method")
)

// selfLoopError unwraps to itself.
type selfLoopError struct{}

func (e *selfLoopError) Error() string { return "launcher looped" }
func (e *selfLoopError) Unwrap() error { return e }

// pairLoopError unwraps to its peer, which unwraps back to it.
type pairLoopError struct{ peer error }

func (e *pairLoopError) Error() string { return "launcher step failed" }
func (e *pairLoopError) Unwrap() error { return e.peer }

// listLoopError unwraps (list form) to itself and its extra children.
type listLoopError struct{ extra []error }

func (e *listLoopError) Error() string   { return "launch steps looped" }
func (e *listLoopError) Unwrap() []error { return append([]error{e}, e.extra...) }

// isMethodError matches errIsMethodTarget through its own Is method only.
type isMethodError struct{}

func (*isMethodError) Error() string        { return "wrapped failure" }
func (*isMethodError) Is(target error) bool { return target == errIsMethodTarget }

// sliceValueError is a value error type that cannot be compared with ==.
type sliceValueError struct{ parts []string }

func (e sliceValueError) Error() string { return "parts failed" }

// runIsWithDeadline runs errors.Is(err, target) in a goroutine and fails the
// test when it does not answer within 5s or panics.
func runIsWithDeadline(t *testing.T, err, target error) bool {
	t.Helper()
	type result struct {
		ok    bool
		panic any
	}
	done := make(chan result, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- result{panic: p}
			}
		}()
		done <- result{ok: errors.Is(err, target)}
	}()
	select {
	case r := <-done:
		if r.panic != nil {
			t.Fatalf("errors.Is panicked: %v", r.panic)
		}
		return r.ok
	case <-time.After(5 * time.Second):
		t.Fatalf("errors.Is did not answer within 5s")
		return false
	}
}

// redactedForPromptSession returns raw as a session with a prompt returns it
// from a failed spawn.
func redactedForPromptSession(t *testing.T, raw error) error {
	t.Helper()
	inst := NewInstanceWithTool("guard-test", t.TempDir(), "claude")
	inst.StartupQuery = promptRedactionQuery
	got := inst.spawnPromptError(raw)
	if got == error(raw) {
		t.Fatalf("precondition: a session with a prompt got its original error back")
	}
	return got
}

func TestSpawnDiagnostics_RedactedErrorIsBoundedOnCycle(t *testing.T) {
	a := &pairLoopError{}
	b := &pairLoopError{peer: a}
	a.peer = b
	for name, cause := range map[string]error{
		"self loop": &selfLoopError{},
		"two-cycle": a,
	} {
		t.Run(name, func(t *testing.T) {
			got := redactedForPromptSession(t, fmt.Errorf("start failed: %w", cause))
			for _, e := range []error{got, fmt.Errorf("failed to start tmux session: %w", got)} {
				if runIsWithDeadline(t, e, errIsOtherSentinel) {
					t.Errorf("errors.Is matched a sentinel that is not in the chain")
				}
			}
		})
	}
}

func TestSpawnDiagnostics_RedactedErrorIsBoundedOnListCycle(t *testing.T) {
	// A list-form loop makes errors.Is recurse; a small stack limit makes
	// an unbounded walk fail fast instead of growing a huge stack.
	defer debug.SetMaxStack(debug.SetMaxStack(64 << 20))
	single := &singleUnwrapError{}
	list := &listUnwrapError{list: []error{errors.New("step one"), single}}
	single.inner = list
	cases := map[string]struct {
		cause  error
		target error
		want   bool
	}{
		"list self loop":            {&listLoopError{extra: []error{errors.New("step one")}}, errIsOtherSentinel, false},
		"single and list two-cycle": {single, errIsOtherSentinel, false},
		"sentinel in a list loop":   {&listLoopError{extra: []error{errChainSentinel}}, errChainSentinel, true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := redactedForPromptSession(t, fmt.Errorf("start failed: %w", tc.cause))
			if ok := runIsWithDeadline(t, got, tc.target); ok != tc.want {
				t.Errorf("errors.Is = %v, want %v", ok, tc.want)
			}
		})
	}
}

// wrapSingle returns err under n single-unwrap wrappers.
func wrapSingle(err error, n int) error {
	for i := 0; i < n; i++ {
		err = &singleUnwrapError{inner: err}
	}
	return err
}

func TestSpawnDiagnostics_RedactedErrorIsFindsSentinelWithinBound(t *testing.T) {
	cases := map[string]struct {
		raw    error
		target error
		want   bool
	}{
		"sentinel behind both unwrap forms": {
			raw:    fmt.Errorf("start: %w", &singleUnwrapError{inner: &listUnwrapError{list: []error{errors.New("a"), &singleUnwrapError{inner: errors.Join(errors.New("b"), errChainSentinel)}}}}),
			target: errChainSentinel, want: true,
		},
		"element Is method": {
			raw:    fmt.Errorf("start: %w", &listUnwrapError{list: []error{errors.New("a"), &isMethodError{}}}),
			target: errIsMethodTarget, want: true,
		},
		"non-comparable element and target": {
			raw:    fmt.Errorf("start: %w", &listUnwrapError{list: []error{sliceValueError{parts: []string{"x"}}}}),
			target: sliceValueError{parts: []string{"x"}}, want: false,
		},
		"sentinel is the 64th visited error": {
			raw:    wrapSingle(errChainSentinel, spawnPromptMaxChainErrors-1),
			target: errChainSentinel, want: true,
		},
		"other sentinel not in the chain": {
			raw:    fmt.Errorf("start: %w", errors.Join(errors.New("a"), errChainSentinel)),
			target: errIsOtherSentinel, want: false,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := redactedForPromptSession(t, tc.raw)
			for _, e := range []error{got, fmt.Errorf("failed to start tmux session: %w", got)} {
				if ok := runIsWithDeadline(t, e, tc.target); ok != tc.want {
					t.Errorf("errors.Is = %v, want %v", ok, tc.want)
				}
			}
		})
	}
}

func TestSpawnDiagnostics_RedactedErrorIsStopsAfterBound(t *testing.T) {
	wide := make([]error, 0, 101)
	for i := 0; i < 100; i++ {
		wide = append(wide, errors.New("step"))
	}
	wide = append(wide, errChainSentinel)
	cases := map[string]error{
		"sentinel is the 65th visited error": wrapSingle(errChainSentinel, spawnPromptMaxChainErrors),
		"sentinel 100 deep":                  wrapSingle(errChainSentinel, 100),
		"sentinel behind 100 list siblings":  &listUnwrapError{list: wide},
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if !errors.Is(raw, errChainSentinel) {
				t.Fatalf("precondition: the sentinel is in the raw chain")
			}
			got := redactedForPromptSession(t, raw)
			if runIsWithDeadline(t, got, errChainSentinel) {
				t.Errorf("errors.Is found a sentinel past %d visited errors", spawnPromptMaxChainErrors)
			}
		})
	}
}
