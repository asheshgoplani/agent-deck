package agentpaths

import (
	"io"
	"sync"
)

// Moved from internal/agentpaths/paths.go.
func setUnsafeTestPathWarnSink(w io.Writer) func() {
	unsafeTestPathWarnMu.Lock()
	prev := unsafeTestPathWarnSink
	unsafeTestPathWarnSink = w
	unsafeTestPathWarnMu.Unlock()
	return func() {
		unsafeTestPathWarnMu.Lock()
		unsafeTestPathWarnSink = prev
		unsafeTestPathWarnMu.Unlock()
	}
}

// Moved from internal/agentpaths/paths.go.
func resetUnsafeTestPathWarnOnce() {
	unsafeTestPathWarnMu.Lock()
	unsafeTestPathWarnOnce = sync.Once{}
	unsafeTestPathWarnMu.Unlock()
}
