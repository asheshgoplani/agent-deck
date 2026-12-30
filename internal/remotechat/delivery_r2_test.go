package remotechat

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestMF1_AmbiguousErrorsAreUnknown verifies that for Q, o, and x only answers
// that prove nothing was queued/typed count as DeliveryRefused; everything
// ambiguous (exit-0 cut JSON, transient exit-1 errors without untyped proof,
// non-JSON exit-1) counts as DeliveryUnknown.
func TestMF1_AmbiguousErrorsAreUnknown(t *testing.T) {
	key, err := NewIntentID(time.Now())
	if err != nil {
		t.Fatal(err)
	}

	t.Run("Q exit-0 truncated JSON is unknown", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "", fullSendHelp, nil
			}
			return `{"send_id":"snd-1`, "", nil
		}}
		res := (&SSHRemote{Runner: r}).SendQueued(context.Background(), "s1", "hello", key)
		if res.State != DeliveryUnknown {
			t.Fatalf("State = %q (detail=%q), want %q", res.State, res.Detail, DeliveryUnknown)
		}
	})

	t.Run("Q exit-1 transient DB busy error is unknown", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "", fullSendHelp, nil
			}
			return `{"error":"database is locked","code":"INVALID_OPERATION"}`, "", exitErr(t)
		}}
		res := (&SSHRemote{Runner: r}).SendQueued(context.Background(), "s1", "hello", key)
		if res.State != DeliveryUnknown {
			t.Fatalf("State = %q (detail=%q), want %q", res.State, res.Detail, DeliveryUnknown)
		}
	})

	t.Run("Q exit-1 non-JSON stderr is unknown", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "", fullSendHelp, nil
			}
			return "", "transient wrapper error\n", exitErr(t)
		}}
		res := (&SSHRemote{Runner: r}).SendQueued(context.Background(), "s1", "hello", key)
		if res.State != DeliveryUnknown {
			t.Fatalf("State = %q (detail=%q), want %q", res.State, res.Detail, DeliveryUnknown)
		}
	})

	t.Run("o exit-1 generic INVALID_OPERATION without untyped proof is unknown", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "", fullSendHelp, nil
			}
			return `{"success":false,"error":"cannot persist Codex submission state","code":"INVALID_OPERATION"}`, "", exitErr(t)
		}}
		res := (&SSHRemote{Runner: r}).SendNow(context.Background(), "s1", "hello")
		if res.State != DeliveryUnknown {
			t.Fatalf("State = %q (detail=%q), want %q", res.State, res.Detail, DeliveryUnknown)
		}
	})

	t.Run("x exit-1 generic failure without untyped proof is unknown", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "", fullSendHelp + "  -require-draft-composer\n", nil
			}
			return `{"success":false,"error":"paste-buffer failed after writing to the pane","code":"INVALID_OPERATION"}`, "", exitErr(t)
		}}
		res := (&SSHRemote{Runner: r}).SendDraft(context.Background(), "s1", "hello")
		if res.State != DeliveryUnknown {
			t.Fatalf("State = %q (detail=%q), want %q", res.State, res.Detail, DeliveryUnknown)
		}
	})

	t.Run("o exit-1 send_failed is unknown", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "", fullSendHelp, nil
			}
			return `{"success":false,"error":"send failed after paste","delivery":"send_failed"}`, "", exitErr(t)
		}}
		res := (&SSHRemote{Runner: r}).SendNow(context.Background(), "s1", "hello")
		if res.State != DeliveryUnknown {
			t.Fatalf("State = %q (detail=%q), want %q", res.State, res.Detail, DeliveryUnknown)
		}
	})

	t.Run("o exit-1 no_evidence is unknown", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "", fullSendHelp, nil
			}
			return `{"success":false,"error":"no delivery evidence","delivery":"no_evidence"}`, "", exitErr(t)
		}}
		res := (&SSHRemote{Runner: r}).SendNow(context.Background(), "s1", "hello")
		if res.State != DeliveryUnknown {
			t.Fatalf("State = %q (detail=%q), want %q", res.State, res.Detail, DeliveryUnknown)
		}
	})

	t.Run("o exit-1 acceptance_refused is refused", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "", fullSendHelp, nil
			}
			return `{"success":false,"error":"cannot establish Codex turn acceptance","delivery":"acceptance_refused"}`, "", exitErr(t)
		}}
		res := (&SSHRemote{Runner: r}).SendNow(context.Background(), "s1", "hello")
		if res.State != DeliveryRefused || !errors.Is(res.Err, ErrRefused) {
			t.Fatalf("State = %q err=%v, want DeliveryRefused", res.State, res.Err)
		}
	})

	t.Run("x exit-1 failed to pre-fill prompt indeterminate is unknown", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "", fullSendHelp, nil
			}
			return `{"success":false,"error":"failed to pre-fill prompt: paste-buffer indeterminate","code":"INVALID_OPERATION"}`, "", exitErr(t)
		}}
		res := (&SSHRemote{Runner: r}).SendDraft(context.Background(), "s1", "hello")
		if res.State != DeliveryUnknown {
			t.Fatalf("State = %q (detail=%q), want %q", res.State, res.Detail, DeliveryUnknown)
		}
	})

	t.Run("o exit-0 delivered but confirmation unknown is sent unconfirmed", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "", fullSendHelp, nil
			}
			return `{"success":true,"delivery":"delivered","confirmation":"unknown"}`, "", nil
		}}
		res := (&SSHRemote{Runner: r}).SendNow(context.Background(), "s1", "hello")
		if res.State != DeliverySent || !res.Unconfirmed || res.Err != nil {
			t.Fatalf("res = %+v, want DeliverySent with Unconfirmed=true and Err=nil", res)
		}
	})
}

// TestMF2_ProbeStrictAndHardenedDraftFlag verifies:
//   - failing --help (non-zero exit) is never accepted even if stderr mentions flag names,
//   - truncated --help (> cap) is never accepted,
//   - flag substrings outside real option lines are never accepted,
//   - pre-PR #3620 main help (without -require-draft-composer) is refused by SendDraft,
//   - SendDraft always passes --require-draft-composer on the wire.
func TestMF2_ProbeStrictAndHardenedDraftFlag(t *testing.T) {
	t.Run("failing help mentioning flag names is rejected", func(t *testing.T) {
		sent := false
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "", "error: unsupported flags -draft -require-input-prompt -require-draft-composer -message-sha256\n", exitErr(t)
			}
			sent = true
			return `{"success":true}`, "", nil
		}}
		res := (&SSHRemote{Runner: r}).SendDraft(context.Background(), "s1", "hello")
		if sent {
			t.Fatal("SendDraft ran despite failing --help probe")
		}
		if res.State != DeliveryRefused || !errors.Is(res.Err, ErrUnsupported) {
			t.Fatalf("res = %+v, want DeliveryRefused ErrUnsupported", res)
		}
	})

	t.Run("non-option prose mentioning flags is rejected", func(t *testing.T) {
		sent := false
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "Usage: agent-deck session send\nNote: -draft -require-input-prompt -require-draft-composer -message-sha256\n", "", nil
			}
			sent = true
			return `{"success":true}`, "", nil
		}}
		res := (&SSHRemote{Runner: r}).SendDraft(context.Background(), "s1", "hello")
		if sent {
			t.Fatal("SendDraft ran when flags appeared only in prose")
		}
		if res.State != DeliveryRefused || !errors.Is(res.Err, ErrUnsupported) {
			t.Fatalf("res = %+v, want DeliveryRefused ErrUnsupported", res)
		}
	})

	t.Run("truncated help output is rejected", func(t *testing.T) {
		sent := false
		r := &fakeRunner{answer: func(args []string, _ string, stdout io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				// Write the full option list first (so it lands inside the
				// buffer), then overflow the 1 MiB cap in a second write.
				_, _ = io.WriteString(stdout, fullSendHelp)
				_, _ = io.WriteString(stdout, strings.Repeat("x", (1<<20)+128))
				return "", "", nil
			}
			sent = true
			return `{"success":true}`, "", nil
		}}
		res := (&SSHRemote{Runner: r}).SendDraft(context.Background(), "s1", "hello")
		if sent {
			t.Fatal("SendDraft ran despite truncated --help output")
		}
		if res.State != DeliveryRefused || !errors.Is(res.Err, ErrUnsupported) {
			t.Fatalf("res = %+v, want DeliveryRefused ErrUnsupported", res)
		}
	})

	t.Run("pre-3620 main help without -require-draft-composer is rejected", func(t *testing.T) {
		sent := false
		pre3620Help := "Usage: agent-deck session send <id> <message> [options]\n" +
			"  -draft\n  -idempotency-key string\n  -json\n  -message-sha256 string\n" +
			"  -no-wait\n  -require-input-prompt\n"
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return pre3620Help, "", nil
			}
			sent = true
			return `{"success":true}`, "", nil
		}}
		res := (&SSHRemote{Runner: r}).SendDraft(context.Background(), "s1", "hello")
		if sent {
			t.Fatal("SendDraft sent to pre-3620 main remote lacking -require-draft-composer")
		}
		if res.State != DeliveryRefused || !errors.Is(res.Err, ErrUnsupported) {
			t.Fatalf("res = %+v, want DeliveryRefused ErrUnsupported", res)
		}
	})

	t.Run("even if probe was cached/wrong, older binary unknown flag becomes ErrUnsupported", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			return "", "flag provided but not defined: -require-draft-composer\n", exitErr(t)
		}}
		rem := &SSHRemote{Runner: r, draftProbed: true}
		res := rem.SendDraft(context.Background(), "s1", "hello")
		if res.State != DeliveryRefused || !errors.Is(res.Err, ErrUnsupported) {
			t.Fatalf("res = %+v, want DeliveryRefused ErrUnsupported", res)
		}
	})

	t.Run("SendDraft sends --require-draft-composer on the wire", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return fullSendHelp + "  -require-draft-composer\n", "", nil
			}
			return `{"success":true}`, "", nil
		}}
		res := (&SSHRemote{Runner: r}).SendDraft(context.Background(), "s1", "hello")
		if res.State != DeliverySent {
			t.Fatalf("res = %+v, want DeliverySent", res)
		}
		sends := r.callsTo("send")
		if len(sends) != 2 || !strings.Contains(strings.Join(sends[1], " "), "--require-draft-composer") {
			t.Fatalf("draft argv missing --require-draft-composer: %v", sends)
		}
	})
}

// TestMF3_MutedIsRefusedWithReason verifies muted replies are refused with the
// mute reason across x (SendDraft), o (SendNow), and Q (SendQueued).
func TestMF3_MutedIsRefusedWithReason(t *testing.T) {
	mutedJSON := `{"success":true,"muted":true,"muted_until":"2026-12-23T00:00:00Z","trigger_id":"ssh:ssh","session_id":"s1","session_title":"dst"}`

	t.Run("x draft muted is refused with reason", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return fullSendHelp + "  -require-draft-composer\n", "", nil
			}
			return mutedJSON, "", nil
		}}
		res := (&SSHRemote{Runner: r}).SendDraft(context.Background(), "s1", "hello")
		if res.State != DeliveryRefused || !errors.Is(res.Err, ErrRefused) {
			t.Fatalf("res = %+v, want DeliveryRefused", res)
		}
		if !strings.Contains(res.Detail, "ssh:ssh") || !strings.Contains(res.Detail, "2026-12-23T00:00:00Z") {
			t.Fatalf("muted detail missing trigger/until: %q", res.Detail)
		}
	})

	t.Run("o send muted is refused with reason", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return fullSendHelp, "", nil
			}
			return mutedJSON, "", nil
		}}
		res := (&SSHRemote{Runner: r}).SendNow(context.Background(), "s1", "hello")
		if res.State != DeliveryRefused || !errors.Is(res.Err, ErrRefused) {
			t.Fatalf("res = %+v, want DeliveryRefused", res)
		}
		if !strings.Contains(res.Detail, "ssh:ssh") || !strings.Contains(res.Detail, "2026-12-23T00:00:00Z") {
			t.Fatalf("muted detail missing trigger/until: %q", res.Detail)
		}
	})

	t.Run("Q queue muted is refused with reason", func(t *testing.T) {
		key, err := NewIntentID(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return fullSendHelp, "", nil
			}
			return mutedJSON, "", nil
		}}
		res := (&SSHRemote{Runner: r}).SendQueued(context.Background(), "s1", "hello", key)
		if res.State != DeliveryRefused || !errors.Is(res.Err, ErrNoSendID) {
			t.Fatalf("res = %+v, want DeliveryRefused ErrNoSendID", res)
		}
		if !strings.Contains(res.Detail, "ssh:ssh") || !strings.Contains(res.Detail, "2026-12-23T00:00:00Z") {
			t.Fatalf("muted detail missing trigger/until: %q", res.Detail)
		}
	})
}

// TestR3_MustFix2_MenuOpenAfterTypingIsUnknown reproduces Claude R2 Must-Fix #2:
// `delivery: "menu_open"` can be emitted AFTER typing and pressing Enter, so
// without `untyped: true` or `composer_residue: "none"` it must be classified
// as DeliveryUnknown rather than DeliveryRefused.
func TestR3_MustFix2_MenuOpenAfterTypingIsUnknown(t *testing.T) {
	menuAfterTyping := `{"delivery":"menu_open","confirmation":"failed","error":"interactive menu open; message not submitted"}`

	t.Run("o menu_open without untyped is unknown", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "", fullSendHelp, nil
			}
			return menuAfterTyping, "", exitErr(t)
		}}
		res := (&SSHRemote{Runner: r}).SendNow(context.Background(), "s1", "hello")
		if res.State != DeliveryUnknown {
			t.Fatalf("State = %q (detail=%q), want %q", res.State, res.Detail, DeliveryUnknown)
		}
	})

	t.Run("x menu_open without untyped is unknown", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "", fullSendHelp, nil
			}
			return menuAfterTyping, "", exitErr(t)
		}}
		res := (&SSHRemote{Runner: r}).SendDraft(context.Background(), "s1", "hello")
		if res.State != DeliveryUnknown {
			t.Fatalf("State = %q (detail=%q), want %q", res.State, res.Detail, DeliveryUnknown)
		}
	})

	t.Run("menu_open with untyped true stays refused", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "", fullSendHelp, nil
			}
			return `{"delivery":"menu_open","untyped":true,"error":"interactive menu open"}`, "", exitErr(t)
		}}
		res := (&SSHRemote{Runner: r}).SendNow(context.Background(), "s1", "hello")
		if res.State != DeliveryRefused || !errors.Is(res.Err, ErrRefused) {
			t.Fatalf("res = %+v, want DeliveryRefused", res)
		}
	})

	t.Run("menu_open with composer_residue none stays refused", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "", fullSendHelp, nil
			}
			return `{"delivery":"menu_open","composer_residue":"none","error":"interactive menu open"}`, "", exitErr(t)
		}}
		res := (&SSHRemote{Runner: r}).SendNow(context.Background(), "s1", "hello")
		if res.State != DeliveryRefused || !errors.Is(res.Err, ErrRefused) {
			t.Fatalf("res = %+v, want DeliveryRefused", res)
		}
	})
}

// TestR3_Exit2PanicIsUnknownNotRefused verifies that an exit-2 Go runtime panic
// (non-JSON output) is classified as DeliveryUnknown rather than DeliveryRefused,
// while a structured JSON exit-2 refusal from our CLI stays DeliveryRefused.
func TestR3_Exit2PanicIsUnknownNotRefused(t *testing.T) {
	cmdErr := exec.Command("sh", "-c", "exit 2").Run()
	if cmdErr == nil {
		t.Fatal("expected exit 2 error")
	}

	t.Run("go runtime panic exiting 2 is unknown for o and x", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "", fullSendHelp, nil
			}
			return "", "panic: runtime error: invalid memory address or nil pointer dereference\ngoroutine 1 [running]:\n", cmdErr
		}}
		if res := (&SSHRemote{Runner: r}).SendNow(context.Background(), "s1", "hello"); res.State != DeliveryUnknown {
			t.Fatalf("SendNow panic State = %q, want DeliveryUnknown", res.State)
		}
		if res := (&SSHRemote{Runner: r}).SendDraft(context.Background(), "s1", "hello"); res.State != DeliveryUnknown {
			t.Fatalf("SendDraft panic State = %q, want DeliveryUnknown", res.State)
		}
	})

	t.Run("structured JSON exit 2 refusal stays refused", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "", fullSendHelp, nil
			}
			return `{"success":false,"error":"session not found","code":"NOT_FOUND"}`, "", cmdErr
		}}
		if res := (&SSHRemote{Runner: r}).SendNow(context.Background(), "s1", "hello"); res.State != DeliveryRefused {
			t.Fatalf("SendNow structured exit 2 State = %q, want DeliveryRefused", res.State)
		}
		if res := (&SSHRemote{Runner: r}).SendDraft(context.Background(), "s1", "hello"); res.State != DeliveryRefused {
			t.Fatalf("SendDraft structured exit 2 State = %q, want DeliveryRefused", res.State)
		}
	})
}
