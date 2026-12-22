package remotechat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

// MaxMessageBytes bounds one outbound remote message or draft, matching the
// Chat outbox cap so oversized text refuses locally before opening SSH.
const MaxMessageBytes = maxDraftBytes

// NewIntentID generates an idempotency key in the Chat outbox format
// (`rc-YYYYMMDDTHHMMSS-<12hex>`), safe for `--idempotency-key`.
func NewIntentID(now time.Time) (string, error) {
	return newIntentID(now)
}

// DeliveryState is the unified outcome classification shared by Chat mode and
// the TUI's remote send shortcuts (`o`, `Q`, `x`).
type DeliveryState string

const (
	DeliverySent    DeliveryState = "sent"
	DeliveryPending DeliveryState = "pending"
	DeliveryRefused DeliveryState = "refused"
	DeliveryUnknown DeliveryState = "unknown"
)

// DeliveryResult summarizes one non-retrying remote send, queue, or draft
// attempt.
type DeliveryResult struct {
	State  DeliveryState
	SendID string
	Detail string
	Err    error
}

// ClassifySendOutcome maps a remotechat Send reply and error into the four
// shared delivery states (sent, pending, refused, unknown).
func ClassifySendOutcome(reply SendReply, err error) DeliveryResult {
	if reply.SendID != "" {
		switch {
		case reply.Status.State == "failed" || reply.Status.State == "cancelled":
			detail := cleanDeliveryDetail(reply.Status.Reason)
			if detail == "" && err != nil {
				detail = cleanDeliveryDetail(err.Error())
			}
			if err == nil {
				err = fmt.Errorf("%w: %s", ErrRefused, detail)
			}
			return DeliveryResult{State: DeliveryRefused, SendID: reply.SendID, Detail: detail, Err: err}
		case reply.Status.State == "uncertain" || reply.Status.Settled:
			detail := cleanDeliveryDetail(reply.Status.Reason)
			if detail == "" && err != nil {
				detail = cleanDeliveryDetail(err.Error())
			}
			return DeliveryResult{State: DeliveryUnknown, SendID: reply.SendID, Detail: detail, Err: err}
		case reply.Status.State == "landed" || reply.Status.Verdict == "delivered":
			return DeliveryResult{State: DeliverySent, SendID: reply.SendID}
		default:
			return DeliveryResult{State: DeliveryPending, SendID: reply.SendID}
		}
	}
	if err == nil {
		return DeliveryResult{State: DeliveryUnknown, Err: ErrNoSendID}
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return DeliveryResult{State: DeliveryUnknown, Detail: cleanDeliveryDetail(err.Error()), Err: err}
	case errors.Is(err, ErrUnsupported):
		return DeliveryResult{State: DeliveryRefused, Detail: cleanDeliveryDetail(err.Error()), Err: err}
	case errors.Is(err, ErrRefused), errors.Is(err, ErrNoSendID):
		return DeliveryResult{State: DeliveryRefused, Detail: cleanDeliveryDetail(err.Error()), Err: err}
	case errors.Is(err, ErrKeyConflict):
		return DeliveryResult{State: DeliveryUnknown, Detail: cleanDeliveryDetail(err.Error()), Err: err}
	case isTransport(err):
		return DeliveryResult{State: DeliveryUnknown, Detail: cleanDeliveryDetail(err.Error()), Err: err}
	default:
		return DeliveryResult{State: DeliveryRefused, Detail: cleanDeliveryDetail(err.Error()), Err: err}
	}
}

// SendQueued delivers a durable queued message (`Q`) through the exact same
// `SSHRemote.Send` transport as Chat mode, without automatic retry, and
// classifies the outcome into DeliveryResult.
func (r *SSHRemote) SendQueued(ctx context.Context, session, text, key string) DeliveryResult {
	if strings.TrimSpace(text) == "" {
		err := fmt.Errorf("%w: empty message", ErrRefused)
		return DeliveryResult{State: DeliveryRefused, Detail: "empty message", Err: err}
	}
	if len(text) > MaxMessageBytes {
		err := fmt.Errorf("%w: message is larger than %d bytes", ErrRefused, MaxMessageBytes)
		return DeliveryResult{State: DeliveryRefused, Detail: fmt.Sprintf("message is larger than %d bytes", MaxMessageBytes), Err: err}
	}
	reply, err := r.Send(ctx, session, text, key)
	if ctx.Err() != nil && err != nil && !errors.Is(err, context.DeadlineExceeded) && isTransport(err) {
		err = fmt.Errorf("%w: %v", ctx.Err(), err)
	}
	return ClassifySendOutcome(reply, err)
}

// SendNow delivers an immediate remote message (`o`) through the remote's
// `session send --no-wait --json --no-tag --message-sha256=... --message-file=- -- <session>`
// once, reusing the same capability probe, digest check, bounded capture, and
// status classification as Chat mode. Never retries on its own.
func (r *SSHRemote) SendNow(ctx context.Context, session, text string) DeliveryResult {
	if !componentRE.MatchString(session) {
		err := fmt.Errorf("%w: invalid session id %q", ErrRefused, session)
		return DeliveryResult{State: DeliveryRefused, Detail: cleanDeliveryDetail(err.Error()), Err: err}
	}
	if strings.TrimSpace(text) == "" {
		err := fmt.Errorf("%w: empty message", ErrRefused)
		return DeliveryResult{State: DeliveryRefused, Detail: "empty message", Err: err}
	}
	if len(text) > MaxMessageBytes {
		err := fmt.Errorf("%w: message is larger than %d bytes", ErrRefused, MaxMessageBytes)
		return DeliveryResult{State: DeliveryRefused, Detail: fmt.Sprintf("message is larger than %d bytes", MaxMessageBytes), Err: err}
	}
	if err := r.probeSendFlags(ctx, &r.nowProbed, "-no-wait", "-message-sha256"); err != nil {
		return classifyProbeError(ctx, err)
	}
	out := &cappedBuffer{max: maxAnswerBytes}
	errOut := &headWriter{max: 64 << 10}
	runErr := r.Runner.RunIO(ctx, strings.NewReader(text), out, errOut,
		"session", "send", "--no-wait", "--json", "--no-tag",
		"--message-sha256="+messageSHA256(text), "--message-file=-", "--", session)
	return classifyImmediateReply(ctx, out, errOut, runErr)
}

// SendDraft pre-fills a remote agent composer (`x`) through
// `session send --draft --require-input-prompt --json --no-tag --message-sha256=... --message-file=- -- <session>`
// after probing that the remote supports all three flags. If the remote cannot
// guarantee draft-only delivery, it refuses before sending anything. Never
// submits and never retries on its own.
func (r *SSHRemote) SendDraft(ctx context.Context, session, text string) DeliveryResult {
	if !componentRE.MatchString(session) {
		err := fmt.Errorf("%w: invalid session id %q", ErrRefused, session)
		return DeliveryResult{State: DeliveryRefused, Detail: cleanDeliveryDetail(err.Error()), Err: err}
	}
	if strings.TrimSpace(text) == "" {
		err := fmt.Errorf("%w: empty draft", ErrRefused)
		return DeliveryResult{State: DeliveryRefused, Detail: "empty draft", Err: err}
	}
	if len(text) > MaxMessageBytes {
		err := fmt.Errorf("%w: draft is larger than %d bytes", ErrRefused, MaxMessageBytes)
		return DeliveryResult{State: DeliveryRefused, Detail: fmt.Sprintf("draft is larger than %d bytes", MaxMessageBytes), Err: err}
	}
	if err := r.probeSendFlags(ctx, &r.draftProbed, "-draft", "-require-input-prompt", "-message-sha256"); err != nil {
		return classifyProbeError(ctx, err)
	}
	out := &cappedBuffer{max: maxAnswerBytes}
	errOut := &headWriter{max: 64 << 10}
	runErr := r.Runner.RunIO(ctx, strings.NewReader(text), out, errOut,
		"session", "send", "--draft", "--require-input-prompt", "--json", "--no-tag",
		"--message-sha256="+messageSHA256(text), "--message-file=-", "--", session)
	return classifyDraftReply(ctx, out, errOut, runErr)
}

func classifyProbeError(ctx context.Context, err error) DeliveryResult {
	if errors.Is(err, ErrUnsupported) {
		return DeliveryResult{State: DeliveryRefused, Detail: cleanDeliveryDetail(err.Error()), Err: err}
	}
	if ctx.Err() != nil {
		wrapped := fmt.Errorf("%w: %v", ctx.Err(), err)
		return DeliveryResult{State: DeliveryUnknown, Detail: cleanDeliveryDetail(wrapped.Error()), Err: wrapped}
	}
	if isTransport(err) {
		return DeliveryResult{State: DeliveryUnknown, Detail: cleanDeliveryDetail(err.Error()), Err: err}
	}
	return DeliveryResult{State: DeliveryRefused, Detail: cleanDeliveryDetail(err.Error()), Err: err}
}

func classifyImmediateReply(ctx context.Context, out *cappedBuffer, errOut *headWriter, runErr error) DeliveryResult {
	if ctx.Err() != nil {
		err := ctx.Err()
		if runErr != nil && !errors.Is(runErr, err) {
			err = fmt.Errorf("%w: %v", err, runErr)
		}
		return DeliveryResult{State: DeliveryUnknown, Detail: cleanDeliveryDetail(err.Error()), Err: err}
	}
	var ans struct {
		Success      bool   `json:"success"`
		Muted        bool   `json:"muted"`
		Delivery     string `json:"delivery"`
		Confirmation string `json:"confirmation"`
		Note         string `json:"note"`
		Error        string `json:"error"`
		Code         string `json:"code"`
	}
	parseErr := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &ans)
	if runErr == nil {
		if parseErr != nil || out.over {
			err := fmt.Errorf("remotechat: parse the remote send answer: %w", errRemoteAnswer)
			return DeliveryResult{State: DeliveryUnknown, Detail: cleanDeliveryDetail(err.Error()), Err: err}
		}
		if ans.Muted {
			detail := cleanDeliveryDetail(ans.Note)
			if detail == "" {
				detail = "target is muted"
			}
			return DeliveryResult{State: DeliveryRefused, Detail: detail, Err: fmt.Errorf("%w: %s", ErrRefused, detail)}
		}
		switch {
		case ans.Delivery == "queued":
			return DeliveryResult{State: DeliveryPending, Detail: cleanDeliveryDetail(ans.Note)}
		case ans.Confirmation == "unknown" || ans.Delivery == "delivered" || ans.Delivery == "unverified" || ans.Delivery == "queued_socket":
			return DeliveryResult{State: DeliveryUnknown, Detail: cleanDeliveryDetail(ans.Note)}
		case ans.Success:
			return DeliveryResult{State: DeliverySent, Detail: cleanDeliveryDetail(ans.Note)}
		default:
			detail := cleanDeliveryDetail(ans.Error)
			return DeliveryResult{State: DeliveryUnknown, Detail: detail}
		}
	}
	if parseErr == nil && (ans.Delivery == "typed_not_submitted" || ans.Delivery == "socket_write_failed") {
		detail := cleanDeliveryDetail(ans.Error)
		err := fmt.Errorf("remote: %s: %w", detail, errRemoteAnswer)
		return DeliveryResult{State: DeliveryUnknown, Detail: detail, Err: err}
	}
	err := answerError(out, errOut, runErr)
	if isTransport(err) {
		return DeliveryResult{State: DeliveryUnknown, Detail: cleanDeliveryDetail(err.Error()), Err: err}
	}
	detail := cleanDeliveryDetail(ans.Error)
	if detail == "" {
		detail = cleanDeliveryDetail(err.Error())
	}
	return DeliveryResult{State: DeliveryRefused, Detail: detail, Err: fmt.Errorf("%w: %s", ErrRefused, detail)}
}

func classifyDraftReply(ctx context.Context, out *cappedBuffer, errOut *headWriter, runErr error) DeliveryResult {
	if ctx.Err() != nil {
		err := ctx.Err()
		if runErr != nil && !errors.Is(runErr, err) {
			err = fmt.Errorf("%w: %v", err, runErr)
		}
		return DeliveryResult{State: DeliveryUnknown, Detail: cleanDeliveryDetail(err.Error()), Err: err}
	}
	var ans struct {
		Success  bool   `json:"success"`
		Delivery string `json:"delivery"`
		Untyped  bool   `json:"untyped"`
		Error    string `json:"error"`
		Code     string `json:"code"`
	}
	parseErr := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &ans)
	if runErr == nil {
		if parseErr != nil || out.over || !ans.Success {
			err := fmt.Errorf("remotechat: parse the remote draft answer: %w", errRemoteAnswer)
			return DeliveryResult{State: DeliveryUnknown, Detail: cleanDeliveryDetail(err.Error()), Err: err}
		}
		return DeliveryResult{State: DeliverySent}
	}
	if parseErr == nil && ans.Delivery == "typed_not_submitted" {
		detail := cleanDeliveryDetail(ans.Error)
		return DeliveryResult{State: DeliveryUnknown, Detail: detail, Err: fmt.Errorf("remote: %s: %w", detail, errRemoteAnswer)}
	}
	err := answerError(out, errOut, runErr)
	if isTransport(err) {
		return DeliveryResult{State: DeliveryUnknown, Detail: cleanDeliveryDetail(err.Error()), Err: err}
	}
	detail := cleanDeliveryDetail(ans.Error)
	if detail == "" {
		detail = cleanDeliveryDetail(err.Error())
	}
	return DeliveryResult{State: DeliveryRefused, Detail: detail, Err: fmt.Errorf("%w: %s", ErrRefused, detail)}
}

func cleanDeliveryDetail(raw string) string {
	for _, line := range strings.Split(termtext.CleanText(raw), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			return cutText(line, 240)
		}
	}
	return ""
}
