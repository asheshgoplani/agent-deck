package remotechat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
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
	State       DeliveryState
	Unconfirmed bool
	SendID      string
	Detail      string
	Err         error
}

// ClassifySendOutcome maps a remotechat Send reply and error into the four
// shared delivery states (sent, pending, refused, unknown). Only answers that
// prove nothing was queued (ErrUnsupported, ErrRefused, ErrNoSendID, or a
// final failed/cancelled SendID) count as DeliveryRefused; everything else
// (exit-0 cut JSON, transient non-exit-2 errors, transport errors, timeouts)
// is DeliveryUnknown.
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
	case errors.Is(err, ErrUnsupported):
		return DeliveryResult{State: DeliveryRefused, Detail: cleanDeliveryDetail(err.Error()), Err: err}
	case errors.Is(err, ErrRefused), errors.Is(err, ErrNoSendID):
		return DeliveryResult{State: DeliveryRefused, Detail: cleanDeliveryDetail(err.Error()), Err: err}
	default:
		return DeliveryResult{State: DeliveryUnknown, Detail: cleanDeliveryDetail(err.Error()), Err: err}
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
// `session send --draft --require-input-prompt --require-draft-composer --json --no-tag --message-sha256=... --message-file=- -- <session>`
// after probing that the remote supports all four flags. Passing
// --require-draft-composer also ensures an older binary rejects the command
// during flag parsing before typing anything, even if a probe was wrong. Never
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
	if err := r.probeSendFlags(ctx, &r.draftProbed, "-draft", "-require-input-prompt", "-require-draft-composer", "-message-sha256"); err != nil {
		return classifyProbeError(ctx, err)
	}
	out := &cappedBuffer{max: maxAnswerBytes}
	errOut := &headWriter{max: 64 << 10}
	runErr := r.Runner.RunIO(ctx, strings.NewReader(text), out, errOut,
		"session", "send", "--draft", "--require-input-prompt", "--require-draft-composer", "--json", "--no-tag",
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
	return DeliveryResult{State: DeliveryUnknown, Detail: cleanDeliveryDetail(err.Error()), Err: err}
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
		Success         bool   `json:"success"`
		Muted           bool   `json:"muted"`
		MutedUntil      string `json:"muted_until"`
		TriggerID       string `json:"trigger_id"`
		Delivery        string `json:"delivery"`
		Confirmation    string `json:"confirmation"`
		Untyped         bool   `json:"untyped"`
		ComposerResidue string `json:"composer_residue"`
		Note            string `json:"note"`
		Error           string `json:"error"`
		Code            string `json:"code"`
	}
	parseErr := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &ans)
	if runErr == nil {
		if parseErr != nil || out.over {
			err := fmt.Errorf("remotechat: parse the remote send answer: %w", errRemoteAnswer)
			return DeliveryResult{State: DeliveryUnknown, Detail: cleanDeliveryDetail(err.Error()), Err: err}
		}
		if ans.Muted {
			reason := mutedReason(ans.TriggerID, ans.MutedUntil, ans.Note)
			return DeliveryResult{State: DeliveryRefused, Detail: reason, Err: fmt.Errorf("%w: %s", ErrRefused, reason)}
		}
		switch {
		case ans.Delivery == "queued":
			return DeliveryResult{State: DeliveryPending, Detail: cleanDeliveryDetail(ans.Note)}
		case ans.Confirmation == "unknown" || ans.Delivery == "delivered" || ans.Delivery == "unverified" || ans.Delivery == "queued_socket":
			if ans.Success {
				return DeliveryResult{State: DeliverySent, Unconfirmed: true, Detail: cleanDeliveryDetail(ans.Note)}
			}
			return DeliveryResult{State: DeliveryUnknown, Detail: cleanDeliveryDetail(ans.Note)}
		case ans.Success:
			return DeliveryResult{State: DeliverySent, Detail: cleanDeliveryDetail(ans.Note)}
		default:
			detail := cleanDeliveryDetail(ans.Error)
			return DeliveryResult{State: DeliveryUnknown, Detail: detail}
		}
	}
	if isUnknownFlagOutput(out, errOut) {
		return DeliveryResult{State: DeliveryRefused, Detail: cleanDeliveryDetail(ErrUnsupported.Error()), Err: ErrUnsupported}
	}
	err := answerError(out, errOut, runErr)
	detail := cleanDeliveryDetail(ans.Error)
	if detail == "" {
		detail = cleanDeliveryDetail(err.Error())
	}
	if provesNothingTyped(runErr, parseErr == nil, ans.Error, ans.Code, ans.Delivery, ans.Untyped, ans.ComposerResidue) {
		return DeliveryResult{State: DeliveryRefused, Detail: detail, Err: fmt.Errorf("%w: %s", ErrRefused, detail)}
	}
	return DeliveryResult{State: DeliveryUnknown, Detail: detail, Err: err}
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
		Success         bool   `json:"success"`
		Muted           bool   `json:"muted"`
		MutedUntil      string `json:"muted_until"`
		TriggerID       string `json:"trigger_id"`
		Note            string `json:"note"`
		Delivery        string `json:"delivery"`
		Untyped         bool   `json:"untyped"`
		ComposerResidue string `json:"composer_residue"`
		Error           string `json:"error"`
		Code            string `json:"code"`
	}
	parseErr := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &ans)
	if runErr == nil {
		if parseErr != nil || out.over || !ans.Success {
			err := fmt.Errorf("remotechat: parse the remote draft answer: %w", errRemoteAnswer)
			return DeliveryResult{State: DeliveryUnknown, Detail: cleanDeliveryDetail(err.Error()), Err: err}
		}
		if ans.Muted {
			reason := mutedReason(ans.TriggerID, ans.MutedUntil, ans.Note)
			return DeliveryResult{State: DeliveryRefused, Detail: reason, Err: fmt.Errorf("%w: %s", ErrRefused, reason)}
		}
		return DeliveryResult{State: DeliverySent}
	}
	if isUnknownFlagOutput(out, errOut) {
		return DeliveryResult{State: DeliveryRefused, Detail: cleanDeliveryDetail(ErrUnsupported.Error()), Err: ErrUnsupported}
	}
	err := answerError(out, errOut, runErr)
	detail := cleanDeliveryDetail(ans.Error)
	if detail == "" {
		detail = cleanDeliveryDetail(err.Error())
	}
	if provesNothingTyped(runErr, parseErr == nil, ans.Error, ans.Code, ans.Delivery, ans.Untyped, ans.ComposerResidue) {
		return DeliveryResult{State: DeliveryRefused, Detail: detail, Err: fmt.Errorf("%w: %s", ErrRefused, detail)}
	}
	return DeliveryResult{State: DeliveryUnknown, Detail: detail, Err: err}
}

// provesNothingTyped reports whether a failed remote `session send` response
// proves zero keystrokes reached the target pane: our own structured JSON
// exit-2 refusal (not an unstructured crash or Go runtime panic), a budget
// refusal, explicit untyped=true, composer_residue=none, or a strictly
// pre-typing delivery refusal. `menu_open` is NOT included on its own because
// post-typing verification can also emit `menu_open`; it counts as refused only
// with `untyped=true` or `composer_residue="none"`.
func provesNothingTyped(runErr error, parsed bool, errMsg, code, delivery string, untyped bool, composerResidue string) bool {
	if !parsed {
		return false
	}
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) && exitErr.ExitCode() == 2 && (errMsg != "" || code != "") {
		return true
	}
	if code == "BUDGET_EXCEEDED" || untyped || composerResidue == "none" {
		return true
	}
	switch delivery {
	case "composer_blocked", "target_busy", "line_too_long", "acceptance_refused":
		return true
	}
	return false
}

func isUnknownFlagOutput(out *cappedBuffer, errOut *headWriter) bool {
	return strings.Contains(out.String(), "flag provided but not defined") ||
		strings.Contains(errOut.String(), "flag provided but not defined")
}

func mutedReason(triggerID, mutedUntil, note string) string {
	tid := cleanDeliveryDetail(triggerID)
	until := cleanDeliveryDetail(mutedUntil)
	switch {
	case tid != "" && until != "":
		return fmt.Sprintf("muted by trigger %s until %s", tid, until)
	case tid != "":
		return fmt.Sprintf("muted by trigger %s", tid)
	case until != "":
		return fmt.Sprintf("muted until %s", until)
	}
	if clean := cleanDeliveryDetail(note); clean != "" {
		return clean
	}
	return "target is muted"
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
