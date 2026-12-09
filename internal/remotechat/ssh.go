package remotechat

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
)

// Runner is the part of session.SSHRunner the SSH remote uses: plain
// commands (RunIO) and reads negotiated on the owner host (RunReadIO).
type Runner interface {
	RunIO(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, args ...string) error
	RunReadIO(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, unsupported []byte, follow bool, args ...string) error
}

// unsupportedMarker is what RunReadIO prints when the owner's agent-deck
// cannot run the read with these flags.
var unsupportedMarker = []byte(`{"code":"REMOTE_UNSUPPORTED"}` + "\n")

// maxAnswerBytes bounds one buffered remote answer; maxFrameBytes one
// follow frame.
const (
	maxAnswerBytes = 16 << 20
	maxFrameBytes  = 8 << 20
)

// SSHRemote is Remote over `agent-deck` on the owner host, through a
// session.SSHRunner. Every argument is a fixed flag, a value inline in its
// flag (--flag=value) or a validated id, so no value reads as an option.
type SSHRemote struct {
	Runner Runner

	mu        sync.Mutex
	keyProbed bool // the remote's `session send --help` lists --idempotency-key
}

// cappedBuffer fails a write past max instead of growing without bound.
type cappedBuffer struct {
	bytes.Buffer
	max int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.Len()+len(p) > c.max {
		return 0, fmt.Errorf("remote answer exceeded %d bytes", c.max)
	}
	return c.Buffer.Write(p)
}

// remoteError is the JSON error the CLI prints with --json.
type remoteError struct {
	Error string `json:"error"`
	Code  string `json:"code"`
}

// answerError turns a failed run into the engine's error kinds: the
// unsupported marker, a RESYNC_REQUIRED answer, another JSON error the
// remote printed, or the transport error itself.
func answerError(out []byte, runErr error) error {
	trimmed := bytes.TrimSpace(out)
	if bytes.Equal(trimmed, bytes.TrimSpace(unsupportedMarker)) {
		return ErrUnsupported
	}
	var re remoteError
	if json.Unmarshal(trimmed, &re) == nil && (re.Error != "" || re.Code != "") {
		if re.Code == "RESYNC_REQUIRED" {
			return fmt.Errorf("%w: %s", ErrResync, re.Error)
		}
		return fmt.Errorf("remote: %s: %w", re.Error, errRemoteAnswer)
	}
	return fmt.Errorf("remote call failed: %w", runErr)
}

// Timeline runs `recall timeline <session> --json --kinds=user,assistant`
// with --since=<cursor> or --tail=<n>.
func (r *SSHRemote) Timeline(ctx context.Context, session, since string, tail int) (Page, error) {
	if !componentRE.MatchString(session) {
		return Page{}, fmt.Errorf("remotechat: invalid session id %q", session)
	}
	args := []string{"recall", "timeline", "--json", "--kinds=" + strings.Join(ChatKinds, ",")}
	if since != "" {
		if !validCursor(since) {
			return Page{}, ErrResync
		}
		args = append(args, "--since="+since)
	} else {
		args = append(args, "--tail="+strconv.Itoa(tail))
	}
	args = append(args, session)
	out := &cappedBuffer{max: maxAnswerBytes}
	errOut := &cappedBuffer{max: 64 << 10}
	if err := r.Runner.RunReadIO(ctx, nil, out, errOut, unsupportedMarker, false, args...); err != nil {
		return Page{}, answerError(out.Bytes(), err)
	}
	if bytes.Equal(bytes.TrimSpace(out.Bytes()), bytes.TrimSpace(unsupportedMarker)) {
		return Page{}, ErrUnsupported
	}
	var tl struct {
		Schema  string `json:"schema"`
		Session struct {
			ID string `json:"id"`
		} `json:"session"`
		Turns         []json.RawMessage `json:"turns"`
		Updates       []json.RawMessage `json:"updates"`
		Removed       []string          `json:"removed"`
		ThroughCursor string            `json:"through_cursor"`
		NextCursor    string            `json:"next_cursor"`
	}
	if err := json.Unmarshal(out.Bytes(), &tl); err != nil {
		return Page{}, fmt.Errorf("remotechat: parse the remote timeline: %w", errRemoteAnswer)
	}
	if tl.Schema != "agent-deck.recall.rows/v2" || tl.Session.ID != session {
		return Page{}, fmt.Errorf("remotechat: the remote answered something other than this session's timeline: %w", errRemoteAnswer)
	}
	cursor := tl.NextCursor
	if cursor == "" {
		cursor = tl.ThroughCursor
	}
	if cursor != "" && !validCursor(cursor) {
		return Page{}, fmt.Errorf("remotechat: the remote answered an invalid cursor: %w", errRemoteAnswer)
	}
	return Page{Turns: tl.Turns, Updates: tl.Updates, Removed: tl.Removed, Cursor: cursor}, nil
}

// Follow runs `recall follow <session> --after=<cursor> --jsonl` and hands
// each line to fn. The stream runs in a goroutine that Follow always joins
// before it returns.
func (r *SSHRemote) Follow(ctx context.Context, session, after string, fn func(json.RawMessage) error) error {
	if !componentRE.MatchString(session) {
		return fmt.Errorf("remotechat: invalid session id %q", session)
	}
	if !validCursor(after) {
		return ErrResync
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pr, pw := io.Pipe()
	errOut := &cappedBuffer{max: 64 << 10}
	done := make(chan error, 1)
	go func() {
		err := r.Runner.RunReadIO(ctx, nil, pw, errOut, unsupportedMarker, true, "recall", "follow", "--jsonl", "--after="+after, session)
		_ = pw.CloseWithError(io.EOF)
		done <- err
	}()
	sc := bufio.NewScanner(pr)
	sc.Buffer(make([]byte, 0, 64<<10), maxFrameBytes)
	var fnErr error
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		if bytes.Equal(line, bytes.TrimSpace(unsupportedMarker)) {
			fnErr = ErrUnsupported
			break
		}
		if line[0] != '{' {
			continue
		}
		if fnErr = fn(append(json.RawMessage(nil), line...)); fnErr != nil {
			break
		}
	}
	scanErr := sc.Err()
	// Stop the stream and drain the pipe so the writer never blocks, then
	// join the goroutine.
	cancel()
	_ = pr.CloseWithError(io.EOF)
	runErr := <-done
	switch {
	case fnErr != nil:
		return fnErr
	case scanErr != nil:
		return fmt.Errorf("remotechat: read the follow stream: %w", scanErr)
	case runErr != nil:
		return fmt.Errorf("remote follow failed: %w", runErr)
	}
	return nil
}

// supportsKey asks the remote's `session send --help` once whether it
// knows --idempotency-key. Only a definitive answer is remembered: a probe
// that failed on the link is retried with the next send, and is reported
// as the link failure, not as an old remote.
func (r *SSHRemote) supportsKey(ctx context.Context) error {
	r.mu.Lock()
	probed := r.keyProbed
	r.mu.Unlock()
	if probed {
		return nil
	}
	out := &cappedBuffer{max: 1 << 20}
	errOut := &cappedBuffer{max: 1 << 20}
	err := r.Runner.RunIO(ctx, nil, out, errOut, "session", "send", "--help")
	help := out.String() + errOut.String()
	if strings.Contains(help, "-idempotency-key") {
		r.mu.Lock()
		r.keyProbed = true
		r.mu.Unlock()
		return nil
	}
	if err != nil && !strings.Contains(help, "Usage:") {
		return fmt.Errorf("remote help probe failed: %w", err)
	}
	return ErrUnsupported
}

// Send runs `session send <session> --queue --json --no-tag
// --idempotency-key=<key> --message-file=-` with text on stdin, after
// checking once that the remote knows the key flag (an older remote would
// queue the text with no protection against a retry).
func (r *SSHRemote) Send(ctx context.Context, session, text, key string) (SendReply, error) {
	if !componentRE.MatchString(session) {
		return SendReply{}, fmt.Errorf("remotechat: invalid session id %q", session)
	}
	if !intentIDRE.MatchString(key) {
		return SendReply{}, fmt.Errorf("remotechat: invalid idempotency key %q", key)
	}
	if err := r.supportsKey(ctx); err != nil {
		return SendReply{}, err
	}
	out := &cappedBuffer{max: 1 << 20}
	errOut := &cappedBuffer{max: 64 << 10}
	runErr := r.Runner.RunIO(ctx, strings.NewReader(text), out, errOut,
		"session", "send", "--queue", "--json", "--no-tag", "--idempotency-key="+key, "--message-file=-", session)
	var ans struct {
		SendID      string `json:"send_id"`
		State       string `json:"state"`
		Verdict     string `json:"verdict"`
		Reason      string `json:"reason"`
		LandedRowID string `json:"landed_row_id"`
		Error       string `json:"error"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &ans); err == nil && ans.SendID != "" {
		if !sendIDRE.MatchString(ans.SendID) {
			return SendReply{}, fmt.Errorf("remotechat: the remote answered an invalid send_id: %w", errRemoteAnswer)
		}
		reply := SendReply{SendID: ans.SendID, Status: RemoteStatus{State: ans.State, Verdict: ans.Verdict, Reason: ans.Reason, LandedRowID: ans.LandedRowID}}
		if runErr != nil {
			return reply, fmt.Errorf("remote: %s: %w", ans.Error, errRemoteAnswer)
		}
		return reply, nil
	}
	if runErr == nil {
		return SendReply{}, fmt.Errorf("remotechat: the remote send answered no send_id: %w", errRemoteAnswer)
	}
	return SendReply{}, answerError(out.Bytes(), runErr)
}

// SendStatus runs `session send-status <send_id> --json`.
func (r *SSHRemote) SendStatus(ctx context.Context, sendID string) (RemoteStatus, error) {
	if !sendIDRE.MatchString(sendID) {
		return RemoteStatus{}, fmt.Errorf("remotechat: invalid send_id %q", sendID)
	}
	out := &cappedBuffer{max: 1 << 20}
	errOut := &cappedBuffer{max: 64 << 10}
	if err := r.Runner.RunIO(ctx, nil, out, errOut, "session", "send-status", "--json", sendID); err != nil {
		return RemoteStatus{}, answerError(out.Bytes(), err)
	}
	var st RemoteStatus
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &st); err != nil || st.State == "" {
		return RemoteStatus{}, fmt.Errorf("remotechat: parse the remote send-status: %w", errRemoteAnswer)
	}
	return st, nil
}
