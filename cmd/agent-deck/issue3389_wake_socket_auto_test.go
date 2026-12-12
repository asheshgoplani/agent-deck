package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3389: an inbox wake into a Claude parent that is not a conductor is
// a `session send --no-wait --require-input-prompt` run with
// session.MachineSendEnv set. performSend routed every guarded send to tmux
// before it read send_transport, so with send_transport = "auto" the wake was
// still typed into the parent's composer, into whatever the operator was
// typing. A wake now takes the socket when "auto" resolves one (nothing is
// typed, so there is no prompt to guard), and its typed fallback keeps the
// guard. These tests drive performSend with the tuning the wake subprocess
// builds (sendTuning with the env set) and stub socket and pane seams.

// wakeTuning is the tuning a wake subprocess builds, with the waits shrunk.
func wakeTuning(t *testing.T) sendExecTuning {
	t.Helper()
	tun := sendTuning(true, true)
	fast := testGuardTuning(sendRetryOptions{maxRetries: 1, verifyDelivery: true})
	tun.guardHold, tun.guardPoll, tun.guardClearWait = fast.guardHold, fast.guardPoll, fast.guardClearWait
	tun.preflightWait, tun.preflightPoll, tun.settleDelay = fast.preflightWait, fast.preflightPoll, fast.settleDelay
	tun.retry = fast.retry
	return tun
}

// socketSpy records the socket writes performSend makes.
type socketSpy struct {
	calls int
	msg   string
	err   error
}

func (s *socketSpy) send(_ send.ClaudeSocketTarget, msg string) (string, error) {
	s.calls++
	s.msg = msg
	if s.err != nil {
		return "", s.err
	}
	return "msg-1", nil
}

func resolveNoRecord(*session.Instance) (send.ClaudeSocketTarget, error) {
	return send.ClaudeSocketTarget{}, &send.Unavailable{Reason: send.ReasonNoRecord}
}

const wakeLine = "[INBOX] reply · child (abc): done (ok)"

func paneWrites(m *mockSendRetryTarget) int32 {
	return m.sendKeysCalls + m.sendChunkedCalls + m.sendEnterCalls + m.sendCtrlCCalls
}

// The reported case: auto, a resolvable socket, the operator typing in the
// parent's input box. The wake goes over the socket and types nothing.
func TestIssue3389_WakeWithAutoAndSocket_GoesOverSocket(t *testing.T) {
	t.Setenv(session.MachineSendEnv, "1")
	pane := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{claudeComposer("half-written operator mess")}}
	spy := &socketSpy{}

	res, err := performSend(claudeInst("sid"), pane, wakeLine, true, wakeTuning(t), "auto", false, nil, instResolveOK, spy.send)
	if err != nil {
		t.Fatalf("wake over socket: %v", err)
	}
	if res.transport != "socket" || res.delivery != deliveryQueuedSocket {
		t.Fatalf("transport=%q delivery=%q, want socket/%s", res.transport, res.delivery, deliveryQueuedSocket)
	}
	if spy.calls != 1 || spy.msg != wakeLine {
		t.Fatalf("socket writes=%d msg=%q, want one write of the wake line", spy.calls, spy.msg)
	}
	if n := paneWrites(pane); n != 0 {
		t.Fatalf("the wake typed into the parent's pane (%d writes)", n)
	}
}

// The socket answers even while the parent shows a menu: a peer message joins
// Claude's queue and cannot pick a menu item, so nothing is refused or typed.
func TestIssue3389_WakeWithAutoAndSocket_MenuIsNotTyped(t *testing.T) {
	t.Setenv(session.MachineSendEnv, "1")
	pane := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{guardedMenu}}
	spy := &socketSpy{}

	res, err := performSend(claudeInst("sid"), pane, wakeLine, true, wakeTuning(t), "auto", false, nil, instResolveOK, spy.send)
	if err != nil || res.transport != "socket" {
		t.Fatalf("transport=%q err=%v, want socket", res.transport, err)
	}
	if n := paneWrites(pane); n != 0 {
		t.Fatalf("a menu received %d writes", n)
	}
}

// Every case where the wake is typed keeps --require-input-prompt: an open
// menu refuses it before any key is typed.
func TestIssue3389_WakeTypedFallbackKeepsGuard(t *testing.T) {
	late := &send.Unavailable{Reason: send.ReasonDialFailed, Err: errors.New("connect: connection refused")}
	cases := []struct {
		name      string
		transport string
		resolve   func(*session.Instance) (send.ClaudeSocketTarget, error)
		sendErr   error
		inst      *session.Instance
	}{
		{"auto, no socket", "auto", resolveNoRecord, nil, claudeInst("sid")},
		{"auto, socket gone at write", "auto", instResolveOK, late, claudeInst("sid")},
		{"auto, no claude session id", "auto", instResolveOK, nil, claudeInst("")},
		{"tmux pin", "tmux", instResolveOK, nil, claudeInst("sid")},
		{"unset", "", instResolveOK, nil, claudeInst("sid")},
		{"unknown value", "sockett", instResolveOK, nil, claudeInst("sid")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(session.MachineSendEnv, "1")
			pane := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{guardedMenu}}
			spy := &socketSpy{err: tc.sendErr}

			res, err := performSend(tc.inst, pane, wakeLine, true, wakeTuning(t), tc.transport, false, nil, tc.resolve, spy.send)
			if err == nil || res.delivery != deliveryMenuOpen || !strings.Contains(err.Error(), "no keys typed") {
				t.Fatalf("delivery=%q err=%v, want the guard's menu_open refusal", res.delivery, err)
			}
			if res.transport != "tmux" {
				t.Fatalf("transport=%q, want tmux", res.transport)
			}
			if n := paneWrites(pane); n != 0 {
				t.Fatalf("guarded fallback typed into a menu (%d writes)", n)
			}
			if tc.sendErr == nil && spy.calls != 0 {
				t.Fatalf("socket written %d times on a typed route", spy.calls)
			}
		})
	}
}

// A guarded send a person or another client runs (no MachineSendEnv) keeps
// its documented contract: it always takes the tmux transport.
func TestIssue3389_GuardedSendOutsideWakeStaysOnTmux(t *testing.T) {
	t.Setenv(session.MachineSendEnv, "")
	pane := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{guardedMenu}}
	spy := &socketSpy{}

	res, err := performSend(claudeInst("sid"), pane, "hello", true, wakeTuning(t), "auto", false, nil, instResolveOK, spy.send)
	if err == nil || res.delivery != deliveryMenuOpen {
		t.Fatalf("delivery=%q err=%v, want menu_open on the tmux path", res.delivery, err)
	}
	if spy.calls != 0 {
		t.Fatalf("a guarded non-wake send used the socket")
	}
}

// An unguarded wake (a pi doorbell's typed fallback, a non-Claude, non-Codex
// conductor's) is routed by send_transport like any other send. A Claude
// conductor's wake is guarded since #3131 and takes the routes above.
func TestIssue3389_UnguardedWakeFollowsSendTransport(t *testing.T) {
	t.Setenv(session.MachineSendEnv, "1")
	pane := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{claudeComposer("")}}
	spy := &socketSpy{}
	tun := wakeTuning(t)
	tun.requireInputPrompt = false

	res, err := performSend(claudeInst("sid"), pane, wakeLine, true, tun, "auto", false, nil, instResolveOK, spy.send)
	if err != nil || res.transport != "socket" || spy.calls != 1 {
		t.Fatalf("transport=%q calls=%d err=%v, want socket", res.transport, spy.calls, err)
	}
}
