package remotechat

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/termtext"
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

	mu          sync.Mutex
	keyProbed   bool // the remote's `session send --help` lists --idempotency-key and --message-sha256
	nowProbed   bool // the remote's `session send --help` lists --no-wait and --message-sha256
	draftProbed bool // the remote's `session send --help` lists --draft, --require-input-prompt and --message-sha256
}

// cappedBuffer fails a write past max instead of growing without bound,
// and remembers that it did. The buffer is a named field, not embedded:
// an embedded bytes.Buffer would lend it ReadFrom and WriteString, which
// io.Copy (os/exec's output copy) and io.WriteString call instead of
// Write, past the cap.
type cappedBuffer struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.buf.Len()+len(p) > c.max {
		c.over = true
		return 0, errAnswerTooLarge
	}
	return c.buf.Write(p)
}

func (c *cappedBuffer) Bytes() []byte  { return c.buf.Bytes() }
func (c *cappedBuffer) String() string { return c.buf.String() }
func (c *cappedBuffer) Len() int       { return c.buf.Len() }

// headWriter keeps the first max bytes (diagnostics) and accepts the rest
// without storing it, so a chatty stderr never fails the command. Like
// cappedBuffer it has only Write. over reports whether any bytes were dropped.
type headWriter struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (h *headWriter) Write(p []byte) (int, error) {
	if room := h.max - h.buf.Len(); room > 0 {
		if len(p) > room {
			h.over = true
		}
		h.buf.Write(p[:min(room, len(p))])
	} else if len(p) > 0 {
		h.over = true
	}
	return len(p), nil
}

func (h *headWriter) String() string { return h.buf.String() }
func (h *headWriter) Len() int       { return h.buf.Len() }

// remoteError is the JSON error the CLI prints with --json.
type remoteError struct {
	Error string `json:"error"`
	Code  string `json:"code"`
}

// remoteAnswerErr is a JSON error the remote's CLI printed: the remote
// ran the command and decided, so it is never a link failure.
type remoteAnswerErr struct {
	msg, code string
}

func (e *remoteAnswerErr) Error() string { return "remote: " + e.msg }

func (e *remoteAnswerErr) Is(target error) bool {
	return target == errRemoteAnswer || (target == ErrSendGone && e.code == "NOT_FOUND")
}

// answerError turns a failed run into the engine's error kinds: an answer
// over the cap, the unsupported marker, a RESYNC_REQUIRED answer, another
// JSON error the remote printed, a remote exit without JSON (the remote
// ran and failed), or a link failure (ssh's own exit 255, a signal, a
// context deadline).
func answerError(out *cappedBuffer, errOut *headWriter, runErr error) error {
	if out.over {
		return errAnswerTooLarge
	}
	trimmed := bytes.TrimSpace(out.Bytes())
	if bytes.Equal(trimmed, bytes.TrimSpace(unsupportedMarker)) {
		return ErrUnsupported
	}
	var re remoteError
	if json.Unmarshal(trimmed, &re) == nil && (re.Error != "" || re.Code != "") {
		if re.Code == "RESYNC_REQUIRED" {
			return fmt.Errorf("%w: %s", ErrResync, re.Error)
		}
		return &remoteAnswerErr{msg: re.Error, code: re.Code}
	}
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) && exitErr.ExitCode() > 0 && exitErr.ExitCode() != 255 {
		return fmt.Errorf("remote command exited %d%s: %w", exitErr.ExitCode(), stderrNote(errOut), errRemoteAnswer)
	}
	return fmt.Errorf("remote call failed: %w", runErr)
}

// stderrNote is the last non-empty line of the remote's stderr, cleaned of
// terminal controls and bounded, for an error message.
func stderrNote(errOut *headWriter) string {
	if errOut == nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(errOut.String()), "\n")
	last := termtext.CleanField(lines[len(lines)-1])
	if last == "" {
		return ""
	}
	return " (" + cutText(last, 200) + ")"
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
	errOut := &headWriter{max: 64 << 10}
	if err := r.Runner.RunReadIO(ctx, nil, out, errOut, unsupportedMarker, false, args...); err != nil || out.over {
		return Page{}, answerError(out, errOut, err)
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
// each line to fn. The owner's follow wrapper ends the stream when its
// stdin reaches EOF (that is how a dropped controller stops it), so the
// stream's stdin is a pipe held open until Follow returns. The stream runs
// in a goroutine that Follow always joins before it returns.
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
	inR, inW := io.Pipe()
	errOut := &headWriter{max: 64 << 10}
	done := make(chan error, 1)
	go func() {
		err := r.Runner.RunReadIO(ctx, inR, pw, errOut, unsupportedMarker, true, "recall", "follow", "--jsonl", "--after="+after, session)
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
	_ = inW.Close() // EOF on the remote's stdin ends the stream there too
	_ = pr.CloseWithError(io.EOF)
	runErr := <-done
	_ = inR.Close()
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
	return r.probeSendFlags(ctx, &r.keyProbed, "-idempotency-key", "-message-sha256")
}

func (r *SSHRemote) probeSendFlags(ctx context.Context, cached *bool, required ...string) error {
	r.mu.Lock()
	probed := *cached
	r.mu.Unlock()
	if probed {
		return nil
	}
	out := &cappedBuffer{max: 1 << 20}
	errOut := &headWriter{max: 1 << 20}
	err := r.Runner.RunIO(ctx, nil, out, errOut, "session", "send", "--help")
	help := out.String() + errOut.String()
	if err == nil && !out.over && !errOut.over && strings.Contains(help, "Usage:") {
		hasAll := true
		for _, flag := range required {
			if !helpListsOption(help, flag) {
				hasAll = false
				break
			}
		}
		if hasAll {
			r.mu.Lock()
			*cached = true
			r.mu.Unlock()
			return nil
		}
		return ErrUnsupported
	}
	if err == nil {
		// Exit 0 with truncated output or missing Usage: cannot confirm flags.
		return ErrUnsupported
	}
	var exitErr *exec.ExitError
	if !strings.Contains(help, "Usage:") && !(errors.As(err, &exitErr) && exitErr.ExitCode() > 0 && exitErr.ExitCode() != 255) {
		// The link failed (ssh's 255, a signal, a deadline): try again
		// with the next send. A remote exit (1..254, e.g. 127: no agent-deck
		// there) is an answer.
		return fmt.Errorf("remote help probe failed: %w", err)
	}
	return ErrUnsupported
}

// helpListsOption reports whether help contains a real indented Go flag option
// line (such as "  -draft" or "  --require-draft-composer") rather than a
// substring in an arbitrary error or prose line.
func helpListsOption(help, flagName string) bool {
	opt := strings.TrimLeft(flagName, "-")
	if opt == "" {
		return false
	}
	for _, rawLine := range strings.Split(help, "\n") {
		line := strings.TrimRight(rawLine, "\r")
		if len(line) == 0 || (line[0] != ' ' && line[0] != '\t') {
			continue
		}
		trimmed := strings.TrimLeft(line, " \t")
		var rest string
		var ok bool
		if rest, ok = strings.CutPrefix(trimmed, "--"+opt); !ok {
			rest, ok = strings.CutPrefix(trimmed, "-"+opt)
		}
		if !ok {
			continue
		}
		if rest == "" || rest[0] == ' ' || rest[0] == '\t' || rest[0] == '=' || rest[0] == ',' {
			return true
		}
	}
	return false
}

// Send runs `session send <session> --queue --json --no-tag
// --idempotency-key=<key> --message-sha256=<sum> --message-file=-` with
// text on stdin, after checking once that the remote knows both flags (an
// older remote would queue the text with no protection against a retry,
// or a cut upload as a whole message).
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
	// The answer echoes the message, which JSON may escape to six times its
	// size: bounded by maxAnswerBytes, not by the message limit.
	out := &cappedBuffer{max: maxAnswerBytes}
	errOut := &headWriter{max: 64 << 10}
	runErr := r.Runner.RunIO(ctx, strings.NewReader(text), out, errOut,
		"session", "send", "--queue", "--json", "--no-tag", "--idempotency-key="+key, "--message-sha256="+messageSHA256(text), "--message-file=-", session)
	var ans struct {
		SendID      string `json:"send_id"`
		State       string `json:"state"`
		Verdict     string `json:"verdict"`
		Reason      string `json:"reason"`
		LandedRowID string `json:"landed_row_id"`
		Settled     bool   `json:"settled"`
		Muted       bool   `json:"muted"`
		MutedUntil  string `json:"muted_until"`
		TriggerID   string `json:"trigger_id"`
		Note        string `json:"note"`
		Error       string `json:"error"`
	}
	parseErr := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &ans)
	if parseErr == nil && ans.SendID != "" {
		if !sendIDRE.MatchString(ans.SendID) {
			return SendReply{}, fmt.Errorf("remotechat: the remote answered an invalid send_id: %w", errRemoteAnswer)
		}
		reply := SendReply{SendID: ans.SendID, Status: RemoteStatus{State: ans.State, Verdict: ans.Verdict, Reason: ans.Reason, LandedRowID: ans.LandedRowID, Settled: ans.Settled}}
		if runErr != nil {
			return reply, fmt.Errorf("remote: %s: %w", ans.Error, errRemoteAnswer)
		}
		return reply, nil
	}
	if runErr == nil && parseErr != nil {
		// Exit 0 with output that is not the answer (stray output, a cut
		// answer): the remote may have queued it, so retry under the key.
		return SendReply{}, fmt.Errorf("remotechat: parse the remote send answer: %w", errRemoteAnswer)
	}
	if runErr == nil {
		// A JSON success without a send_id (a muted send): retrying would
		// get the same answer.
		if ans.Muted {
			return SendReply{}, fmt.Errorf("%s: %w", mutedReason(ans.TriggerID, ans.MutedUntil, ans.Note), ErrNoSendID)
		}
		return SendReply{}, fmt.Errorf("remotechat: the remote send answered no send_id: %w", ErrNoSendID)
	}
	err := answerError(out, errOut, runErr)
	var re *remoteAnswerErr
	var exitErr *exec.ExitError
	switch {
	case !errors.As(err, &re):
		return SendReply{}, err
	case strings.Contains(re.msg, "idempotency key already used"):
		// Only answered when a send is already recorded under this key
		// with other text, target or options: something was queued.
		return SendReply{}, fmt.Errorf("%w: %s", ErrKeyConflict, re.msg)
	case errors.As(runErr, &exitErr) && exitErr.ExitCode() == 2, re.code == "BUDGET_EXCEEDED":
		// Exit 2 is the CLI's usage class (no such session, a refused
		// option, a cut message), checked before anything is queued; the
		// send budget refuses before queueing too. Retrying gets the same.
		return SendReply{}, fmt.Errorf("%w: %s", ErrRefused, re.msg)
	}
	// Any other JSON error without a send_id (a busy state database, a
	// key-lookup read error) may pass: retried under the same key.
	return SendReply{}, err
}

// messageSHA256 is the lowercase hex sha256 of text as the remote reads
// it: --message-file trims trailing newlines.
func messageSHA256(text string) string {
	sum := sha256.Sum256([]byte(strings.TrimRight(text, "\r\n")))
	return hex.EncodeToString(sum[:])
}

// SendStatus runs `session send-status <send_id> --json`.
func (r *SSHRemote) SendStatus(ctx context.Context, sendID string) (RemoteStatus, error) {
	if !sendIDRE.MatchString(sendID) {
		return RemoteStatus{}, fmt.Errorf("remotechat: invalid send_id %q", sendID)
	}
	out := &cappedBuffer{max: maxAnswerBytes} // echoes the message too
	errOut := &headWriter{max: 64 << 10}
	if err := r.Runner.RunIO(ctx, nil, out, errOut, "session", "send-status", "--json", sendID); err != nil || out.over {
		return RemoteStatus{}, answerError(out, errOut, err)
	}
	var st RemoteStatus
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &st); err != nil || st.State == "" {
		return RemoteStatus{}, fmt.Errorf("remotechat: parse the remote send-status: %w", errRemoteAnswer)
	}
	return st, nil
}
