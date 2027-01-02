package tmux

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// PinnedPane is one tmux pane addressed by its immutable pane id ("%17").
// Every capture and every key it sends goes to that pane, so the frame a
// send judged is the frame of the pane that receives its keys.
//
// A session-name target is re-resolved by tmux on every command: if the
// operator switches window or pane between a capture and a send-keys, the
// two hit different panes. send.Gated pins the pane once, before its first
// capture, and keeps it for the whole send (PR #3619 review).
type PinnedPane struct {
	s  *Session
	id string

	mark string
}

// PinPane resolves the pane the session's target points at right now and
// returns it pinned. An error means no pane could be resolved, and nothing
// may be typed.
func (s *Session) PinPane() (*PinnedPane, error) {
	id, err := s.resolvePaneID(s.TmuxName())
	if err != nil {
		return nil, fmt.Errorf("resolve pane: %w", err)
	}
	if !strings.HasPrefix(id, "%") {
		return nil, fmt.Errorf("resolve pane: unexpected pane id %q", id)
	}
	return &PinnedPane{s: s, id: id}, nil
}

// ID is the pinned pane id.
func (p *PinnedPane) ID() string { return p.id }

// CapturePaneFresh captures the pinned pane (ANSI attributes intact, no
// cache), like Session.CapturePaneFresh.
func (p *PinnedPane) CapturePaneFresh() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	output, err := commandOutput(p.s.tmuxCmdContext(ctx, "capture-pane", "-t", p.id, "-p", "-e"))
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", ErrCaptureTimeout
		}
		if captureGoneFromErr(err) {
			return "", fmt.Errorf("failed to capture pane: %w", ErrCaptureGone)
		}
		return "", fmt.Errorf("failed to capture pane: %w", err)
	}
	return string(output), nil
}

// Cursor is where the pinned pane's program has put the cursor: its column and
// its row on the visible screen, and whether it is shown.
func (p *PinnedPane) Cursor() (column, row int, shown bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	output, err := commandOutput(p.s.tmuxCmdContext(ctx, "display-message", "-t", p.id, "-p", "#{cursor_flag} #{cursor_x} #{cursor_y}"))
	if err != nil {
		return 0, 0, false, fmt.Errorf("read cursor: %w", err)
	}
	var flag int
	if _, err := fmt.Sscan(string(output), &flag, &column, &row); err != nil {
		return 0, 0, false, fmt.Errorf("read cursor: %w", err)
	}
	return column, row, flag == 1, nil
}

// GetStatus is the session's status (it is not pane specific).
func (p *PinnedPane) GetStatus() (string, error) { return p.s.GetStatus() }

// SendKeysAndEnterCheckedGuarded types keys into the pinned pane, runs check
// on a capture of it, and presses Enter there. before runs immediately
// before every key batch (vim insert keys, the paste or each fallback chunk,
// and the Enter), after any transport preparation such as staging the
// paste buffer.
func (p *PinnedPane) SendKeysAndEnterCheckedGuarded(keys string, capture func() (string, error), check PostPasteCheck, before func() error) error {
	return p.s.sendWithSubmit(p.id, keys, capture, check, before, p.submit)
}

// SendEnterChecked presses Enter in the pinned pane; before runs
// immediately before every key batch (the vim insert keys and the Enter).
func (p *PinnedPane) SendEnterChecked(before func() error) error {
	if err := p.s.ensureInsertModeOnTargetChecked(p.id, before); err != nil {
		return err
	}
	if err := beforeKeyBatch(before); err != nil {
		return err
	}
	return p.submit(p.id)
}

// SendKeysChunkedChecked types content into the pinned pane without
// pressing Enter; before runs immediately before every key batch.
func (p *PinnedPane) SendKeysChunkedChecked(content string, before func() error) error {
	return p.s.sendKeysChunkedToTargetChecked(p.id, content, before)
}

// SendDraftChecked pastes content into the pinned pane as an unsent draft
// through tmux's framed paste transport, never falling back to unframed
// send-keys -l and never pressing Enter; before runs immediately before
// paste-buffer.
func (p *PinnedPane) SendDraftChecked(content string, before func() error) error {
	return p.s.sendDraftToTargetChecked(p.id, content, before)
}

// SendCtrlCChecked sends Ctrl+C to the pinned pane after before passes.
func (p *PinnedPane) SendCtrlCChecked(before func() error) error {
	if err := beforeKeyBatch(before); err != nil {
		return err
	}
	p.s.invalidateCache()
	defer p.s.invalidateAfterSend()
	return runSendKeysBounded(p.s.tmuxCmd("send-keys", "-t", p.id, "C-c"))
}

func (p *PinnedPane) submit(target string) error {
	key := p.s.submitKeyForSend()
	if p.mark == "" {
		return p.s.pressKeyOnTarget(target, key)
	}
	if !numericPaneID.MatchString(target) || target != p.id || key != "Enter" {
		return ErrClaudeChanged
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	p.s.invalidateCache()
	defer p.s.invalidateAfterSend()
	out, err := commandOutput(p.s.tmuxCmdContext(ctx, "if-shell", "-F", "-t", target, "#{==:"+claudeMark+","+p.mark+"}", "send-keys -t "+target+" Enter ; display-message -p sent", "display-message -p held"))
	if err != nil {
		return err
	}
	switch strings.TrimSpace(string(out)) {
	case "sent":
		return nil
	case "held":
		return ErrClaudeChanged
	default:
		return errors.New("unclear tmux reply after Claude submit")
	}
}
