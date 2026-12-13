package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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
}

func codexSendPath(id, thread string) string {
	return filepath.Join(getHooksDir(), session.SendResidueHash(id+"\x00"+thread)+".codex-send")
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
	if err := os.MkdirAll(getHooksDir(), 0700); err != nil {
		return
	}
	path := codexSendPath(turn.InstanceID, turn.CodexSessionID)
	receipts := append(pendingCodexSends(path), codexSendReceipt{
		Digest:  codexSendDigest(turn.TurnGeneration, tmux.MessageText(message)),
		Expires: time.Now().Add(24 * time.Hour).Unix(),
	})
	const maxPending = 32
	saveCodexSends(path, receipts[max(0, len(receipts)-maxPending):])
}

// Match under both the acceptance and notify writer locks. Retire only
// this generation, and only after the verified status is durable.
func matchCodexSend(id, thread, generation, prompt string) (string, func()) {
	sender := session.PromptSender(prompt)
	if !validCodexSender(sender) || !strings.HasPrefix(prompt, session.SendEnvelope(sender)+"\n") || strings.ContainsRune(generation, '\x00') {
		return "", nil
	}
	path := codexSendPath(id, thread)
	receipts := pendingCodexSends(path)
	digest := codexSendDigest(generation, prompt)
	for i, rec := range receipts {
		if rec.Digest == digest {
			return sender, func() { saveCodexSends(path, append(receipts[:i], receipts[i+1:]...)) }
		}
	}
	return "", nil
}
