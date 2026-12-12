package procowner

// Moved from internal/procowner/store.go.
//
// NoCrossProcessLock is an explicit opt-out, for single-process tests that
// document why they do not need cross-process serialization. It is a named,
// greppable function rather than a nil default: a store that silently skips its
// lock is the failure this whole file exists to prevent.
func NoCrossProcessLock(string) (func(), error) { return func() {}, nil }
