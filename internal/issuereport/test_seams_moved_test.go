package issuereport

import "time"

// Moved from internal/issuereport/scrub.go.
//
// resetIdentity drops the cached identity words (tests).
func resetIdentity() {
	identityMu.Lock()
	identityAt = time.Time{}
	identityMu.Unlock()
}
