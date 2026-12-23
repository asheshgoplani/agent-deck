package stats

// SetHistoryRowHook lets tests see the session id of every status_history
// row the reader scans. It returns a function that removes the hook.
func SetHistoryRowHook(fn func(id string)) func() {
	historyRowHook = fn
	return func() { historyRowHook = nil }
}

// PathCell exposes pathCell for width tests.
func PathCell(s string, max int) string { return pathCell(s, max) }
