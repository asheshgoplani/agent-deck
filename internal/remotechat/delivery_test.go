package remotechat

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

const fullSendHelp = "Usage: agent-deck session send <id> <message> [options]\n" +
	"  -draft\n  -idempotency-key string\n  -json\n  -message-sha256 string\n" +
	"  -no-wait\n  -require-draft-composer\n  -require-input-prompt\n"

func TestSSHRemote_SendNowStatuses(t *testing.T) {
	t.Run("sent", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "", fullSendHelp, nil
			}
			return `{"success":true,"delivery":"submitted","confirmation":"confirmed"}`, "", nil
		}}
		res := (&SSHRemote{Runner: r}).SendNow(context.Background(), "s1", "hello")
		if res.State != DeliverySent || res.Err != nil {
			t.Fatalf("res = %+v, want DeliverySent", res)
		}
		sends := r.callsTo("send")
		if len(sends) != 2 {
			t.Fatalf("calls = %d, want 1 probe + 1 send", len(sends))
		}
		joined := strings.Join(sends[1], " ")
		for _, want := range []string{"--no-wait", "--json", "--no-tag", "--message-sha256=", "--message-file=-", "-- s1"} {
			if !strings.Contains(joined, want) {
				t.Fatalf("argv %q missing %q", joined, want)
			}
		}
	})

	t.Run("pending when queued on busy target", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "", fullSendHelp, nil
			}
			return `{"success":true,"delivery":"queued","confirmation":"confirmed"}`, "", nil
		}}
		res := (&SSHRemote{Runner: r}).SendNow(context.Background(), "s1", "hello")
		if res.State != DeliveryPending || res.Err != nil {
			t.Fatalf("res = %+v, want DeliveryPending", res)
		}
	})

	t.Run("refused on remote error", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "", fullSendHelp, nil
			}
			return `{"success":false,"error":"interactive menu open","delivery":"menu_open","untyped":true}`, "", exitErr(t)
		}}
		res := (&SSHRemote{Runner: r}).SendNow(context.Background(), "s1", "hello")
		if res.State != DeliveryRefused || !errors.Is(res.Err, ErrRefused) || !strings.Contains(res.Detail, "interactive menu open") {
			t.Fatalf("res = %+v, want DeliveryRefused", res)
		}
	})

	t.Run("unknown after timeout never retries", func(t *testing.T) {
		sendCalls := 0
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "", fullSendHelp, nil
			}
			sendCalls++
			return "", "", context.DeadlineExceeded
		}}
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()
		rem := &SSHRemote{Runner: r, nowProbed: true}
		res := rem.SendNow(ctx, "s1", "hello")
		if res.State != DeliveryUnknown || !errors.Is(res.Err, context.DeadlineExceeded) {
			t.Fatalf("res = %+v, want DeliveryUnknown with DeadlineExceeded", res)
		}
		if sendCalls != 1 {
			t.Fatalf("sendCalls = %d, want 1 (never retry)", sendCalls)
		}
	})

	t.Run("refuses oversized message before SSH", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			t.Fatalf("SSH called for oversized message: %v", args)
			return "", "", nil
		}}
		big := strings.Repeat("a", MaxMessageBytes+1)
		res := (&SSHRemote{Runner: r}).SendNow(context.Background(), "s1", big)
		if res.State != DeliveryRefused || !errors.Is(res.Err, ErrRefused) {
			t.Fatalf("res = %+v, want DeliveryRefused", res)
		}
	})
}

func TestSSHRemote_SendQueuedStatuses(t *testing.T) {
	key, err := NewIntentID(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	t.Run("pending with send_id", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "", fullSendHelp, nil
			}
			return `{"success":true,"send_id":"snd-1","state":"queued","verdict":"queued"}`, "", nil
		}}
		res := (&SSHRemote{Runner: r}).SendQueued(context.Background(), "s1", "hello", key)
		if res.State != DeliveryPending || res.SendID != "snd-1" || res.Err != nil {
			t.Fatalf("res = %+v, want DeliveryPending with snd-1", res)
		}
	})

	t.Run("sent when landed", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "", fullSendHelp, nil
			}
			return `{"success":true,"send_id":"snd-2","state":"landed","verdict":"delivered"}`, "", nil
		}}
		res := (&SSHRemote{Runner: r}).SendQueued(context.Background(), "s1", "hello", key)
		if res.State != DeliverySent || res.SendID != "snd-2" || res.Err != nil {
			t.Fatalf("res = %+v, want DeliverySent with snd-2", res)
		}
	})

	t.Run("refused when older remote lacks flags", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "", "Usage: agent-deck session send\n  -json\n", nil
			}
			t.Fatalf("sent to older remote: %v", args)
			return "", "", nil
		}}
		res := (&SSHRemote{Runner: r}).SendQueued(context.Background(), "s1", "hello", key)
		if res.State != DeliveryRefused || !errors.Is(res.Err, ErrUnsupported) {
			t.Fatalf("res = %+v, want DeliveryRefused ErrUnsupported", res)
		}
	})
}

func TestSSHRemote_SendDraftGuardedAndFailClosed(t *testing.T) {
	t.Run("sends guarded draft when remote supports flags", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "", fullSendHelp, nil
			}
			return `{"success":true,"session_id":"s1"}`, "", nil
		}}
		res := (&SSHRemote{Runner: r}).SendDraft(context.Background(), "s1", "line 1\nline 2")
		if res.State != DeliverySent || res.Err != nil {
			t.Fatalf("res = %+v, want DeliverySent", res)
		}
		sends := r.callsTo("send")
		if len(sends) != 2 {
			t.Fatalf("calls = %d, want 1 probe + 1 draft send", len(sends))
		}
		joined := strings.Join(sends[1], " ")
		for _, want := range []string{"--draft", "--require-input-prompt", "--require-draft-composer", "--json", "--no-tag", "--message-sha256=", "--message-file=-", "-- s1"} {
			if !strings.Contains(joined, want) {
				t.Fatalf("draft argv %q missing %q", joined, want)
			}
		}
	})

	t.Run("refuses old remote missing draft or guard", func(t *testing.T) {
		r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
			if args[len(args)-1] == "--help" {
				return "", "Usage: agent-deck session send\n  -draft\n  -message-sha256\n", nil
			}
			t.Fatalf("draft sent to remote without --require-input-prompt: %v", args)
			return "", "", nil
		}}
		res := (&SSHRemote{Runner: r}).SendDraft(context.Background(), "s1", "hello")
		if res.State != DeliveryRefused || !errors.Is(res.Err, ErrUnsupported) {
			t.Fatalf("res = %+v, want DeliveryRefused ErrUnsupported", res)
		}
	})
}
