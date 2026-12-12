package watcher

// Moved from internal/watcher/webhook.go.
//
// replaySize reports how many accepted signatures are remembered.
func (a *WebhookAdapter) replaySize() int {
	a.seenMu.Lock()
	defer a.seenMu.Unlock()
	return len(a.seen)
}
