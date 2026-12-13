package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/sendqueue"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

func validCodexSender(id string) bool {
	return session.ValidRemoteSessionID(id) && validInstanceID.MatchString(id) && !strings.Contains(id, "..")
}

// A worker inherits the environment of whoever started it. Only the active
// queue record can identify the sender, never that environment or the body.
func queuedCodexTag(storage *session.Storage, inst *session.Instance, instances []*session.Instance, message string) bool {
	rec, err := sendqueue.Load(sendQueueDir(storage), os.Getenv(queueSendIDEnv))
	return err == nil && rec.CodexTagged && rec.State == sendqueue.StateTyping && rec.ChildPID == os.Getpid() &&
		rec.SessionID == inst.ID && strings.TrimRight(rec.Message, "\r\n") == message &&
		rec.Sender != inst.ID && rec.Sender != sendSenderCLI && validCodexSender(rec.Sender) && session.IsClaudeCompatible(sendSenderTool(rec.Sender, instances)) &&
		strings.HasPrefix(message, session.SendEnvelope(rec.Sender)+"\n") && sendTagsEnabled()
}

// Accessed under the thread's acceptance lock. A bounded list lets two
// accepted sends await notify independently, even with identical text.
// The file and its entries contain hashes, never prompts or replies.
type codexSendReceipt struct {
	Digest  string
	Expires int64
	// Published marks a generation whose verified reply was written. It
	// outlives the status snapshot (the TUI removes that on attach-return).
	// The completion record is what protects a newer reply; this marker
	// only lets a duplicate of a routed turn skip early.
	Published bool `json:",omitempty"`
}

const maxCodexSendReceipts = 32

func codexPublishedDigest(generation string) string {
	return session.SendResidueHash("published\x00" + generation)
}

// Keep the newest receipts of each kind, so published markers never evict
// receipts that still await their notify, nor the reverse.
func trimCodexSends(receipts []codexSendReceipt) []codexSendReceipt {
	var pending, published int
	kept := make([]codexSendReceipt, 0, len(receipts))
	for n := len(receipts) - 1; n >= 0; n-- {
		count := &pending
		if receipts[n].Published {
			count = &published
		}
		if *count < maxCodexSendReceipts {
			*count++
			kept = append(kept, receipts[n])
		}
	}
	for l, r := 0, len(kept)-1; l < r; l, r = l+1, r-1 {
		kept[l], kept[r] = kept[r], kept[l]
	}
	return kept
}

// codexGenerationPublished reports whether this thread already published a
// verified reply for generation. Reads only; the marker is written by the
// consume step of matchCodexSend under the acceptance lock.
func codexGenerationPublished(id, thread, generation string) bool {
	if id == "" || thread == "" || generation == "" || strings.ContainsRune(generation, '\x00') {
		return false
	}
	digest := codexPublishedDigest(generation)
	for _, rec := range pendingCodexSends(codexSendPath(id, thread)) {
		if rec.Published && rec.Digest == digest {
			return true
		}
	}
	return false
}

// codexSendDir holds one session's reply receipts and completion records.
// It sits beside the session's other hook artifacts, so deleting the session
// prunes it with them.
func codexSendDir(id string) string {
	if !validInstanceID.MatchString(id) || strings.Contains(id, "..") {
		return ""
	}
	return filepath.Join(getHooksDir(), ".codex-send", id)
}

func codexSendPath(id, thread string) string {
	dir := codexSendDir(id)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, session.SendResidueHash(id+"\x00"+thread)+".codex-send")
}

// codexCompletionPath names the record of a completed thread:turn
// generation. A turn completes once, so a later completion of a recorded
// generation is a replay. Records are neither capped nor expired: they
// live until the session is deleted.
func codexCompletionPath(id, generation string) string {
	dir := codexSendDir(id)
	if dir == "" || generation == "" || strings.ContainsRune(generation, '\x00') {
		return ""
	}
	return filepath.Join(dir, session.SendResidueHash("completed\x00"+generation)+".done")
}

// codexGenerationCompleted reports whether a completion of generation was
// already published. Called under the notify writer lock.
func codexGenerationCompleted(id, generation string) bool {
	path := codexCompletionPath(id, generation)
	if path == "" {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

// rememberCodexCompletion records generation as completed. Call it before
// the status write: a completion published without its record would look
// new when replayed and could erase a newer verified reply. ok is false
// when the record could not be written; the caller then must not publish.
// created reports that this call made the record, so a caller whose status
// write then fails can drop it again and keep the completion retryable.
func rememberCodexCompletion(id, generation string) (created, ok bool) {
	path := codexCompletionPath(id, generation)
	if path == "" {
		return false, true
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		codexNotifyLog.Warn("codex_completion_record_failed", "error", err)
		return false, false
	}
	f, err := openCodexCompletionRecord(path)
	if err != nil {
		if os.IsExist(err) {
			return false, true
		}
		codexNotifyLog.Warn("codex_completion_record_failed", "error", err)
		return false, false
	}
	closeChecked(f)
	return true, true
}

// forgetCodexCompletion drops a record this notify created when its status
// write failed, so a retry of the same completion still publishes.
func forgetCodexCompletion(id, generation string) {
	path := codexCompletionPath(id, generation)
	if path == "" {
		return
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		codexNotifyLog.Warn("codex_completion_record_rollback_failed", "error", err)
	}
}

// openCodexCompletionRecord creates a completion record exclusively. It runs
// under the notify writer lock, so the open never blocks and the descriptor
// must be a regular file. Tests replace it to inject a write failure.
var openCodexCompletionRecord = func(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		closeChecked(f)
		return nil, fmt.Errorf("codex completion record %s: not a regular file", path)
	}
	return f, nil
}

func codexSendDigest(generation, message string) string {
	return session.SendResidueHash(generation + "\x00" + strings.TrimSpace(message))
}

func pendingCodexSends(path string) []codexSendReceipt {
	var receipts []codexSendReceipt
	data, err := readHookFileBounded(path)
	if err != nil || json.Unmarshal(data, &receipts) != nil {
		return nil
	}
	live := receipts[:0]
	now := time.Now().Unix()
	for _, rec := range receipts {
		if rec.Expires > now {
			live = append(live, rec)
		}
	}
	return live
}

func saveCodexSends(path string, receipts []codexSendReceipt) {
	if len(receipts) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			codexNotifyLog.Warn("codex_send_receipt_remove_failed", "error", err)
		}
		return
	}
	data, err := json.Marshal(receipts)
	if err == nil {
		err = atomicHookWrite(path, data)
	}
	if err != nil {
		codexNotifyLog.Warn("codex_send_receipt_failed", "error", err)
	}
}

func rememberCodexSend(turn *codexAcceptedTurnReceipt, message string) {
	path := codexSendPath(turn.InstanceID, turn.CodexSessionID)
	if path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return
	}
	receipts := append(pendingCodexSends(path), codexSendReceipt{
		Digest:  codexSendDigest(turn.TurnGeneration, tmux.MessageText(message)),
		Expires: time.Now().Add(24 * time.Hour).Unix(),
	})
	saveCodexSends(path, trimCodexSends(receipts))
}

// Match under both the acceptance and notify writer locks. Retire only
// this generation, and only after the verified status is durable.
func matchCodexSend(id, thread, generation, prompt string) (string, func()) {
	sender := session.PromptSender(prompt)
	if !validCodexSender(sender) || !strings.HasPrefix(prompt, session.SendEnvelope(sender)+"\n") || strings.ContainsRune(generation, '\x00') {
		return "", nil
	}
	path := codexSendPath(id, thread)
	if path == "" {
		return "", nil
	}
	receipts := pendingCodexSends(path)
	digest := codexSendDigest(generation, prompt)
	for i, rec := range receipts {
		if !rec.Published && rec.Digest == digest {
			return sender, func() {
				rest := append(receipts[:i:i], receipts[i+1:]...)
				rest = append(rest, codexSendReceipt{
					Digest:    codexPublishedDigest(generation),
					Expires:   time.Now().Add(24 * time.Hour).Unix(),
					Published: true,
				})
				saveCodexSends(path, trimCodexSends(rest))
			}
		}
	}
	return "", nil
}
