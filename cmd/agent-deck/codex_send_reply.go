package main

import (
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
	return err == nil && rec.State == sendqueue.StateTyping && rec.SessionID == inst.ID && rec.Message == message &&
		rec.Sender != inst.ID && rec.Sender != sendSenderCLI && validCodexSender(rec.Sender) && session.IsClaudeCompatible(sendSenderTool(rec.Sender, instances)) &&
		strings.HasPrefix(message, session.SendEnvelope(rec.Sender)+"\n") && sendTagsEnabled()
}

// The Codex composer accepts arbitrary user text. A leading sender line
// alone is not proof of a send. Keep one short-lived, single-use digest per
// target next to its hook status, without storing the prompt.
func codexSendPath(id string) string {
	return filepath.Join(getHooksDir(), session.SendResidueHash(id)+".codex-send")
}

func codexSendDigest(thread, message string) string {
	return session.SendResidueHash(thread + "\x00" + strings.TrimSpace(message))
}

func rememberCodexSend(id, thread, message string) {
	if err := os.MkdirAll(getHooksDir(), 0700); err != nil {
		return
	}
	// Hash the text the paste transport actually delivers (including CR
	// normalization and removal of terminal controls).
	digest := codexSendDigest(thread, tmux.MessageText(message))
	if err := atomicHookWrite(codexSendPath(id), []byte(digest)); err != nil {
		codexNotifyLog.Warn("codex_send_receipt_failed", "error", err)
	}
}

func forgetCodexSend(id string) {
	_ = os.Remove(codexSendPath(id))
}

func takeCodexSender(id, thread, prompt string) string {
	sender := session.PromptSender(prompt)
	if thread == "" || !validCodexSender(sender) || !strings.HasPrefix(prompt, session.SendEnvelope(sender)+"\n") {
		return ""
	}
	path := codexSendPath(id)
	info, err := os.Lstat(path)
	if err != nil || time.Since(info.ModTime()) > 24*time.Hour {
		return ""
	}
	digest, err := readHookFileBounded(path)
	if err != nil || string(digest) != codexSendDigest(thread, prompt) || os.Remove(path) != nil {
		return ""
	}
	return sender
}
