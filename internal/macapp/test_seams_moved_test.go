package macapp

import (
	"strings"
	"time"
)

// Moved from internal/macapp/browser.go.
//
// ActiveClaim returns the newest valid claim (last focused wins). Claims are
// in log order, so on equal claimed_at the later one wins.
func ActiveClaim(claims []FocusClaim, now time.Time) (FocusClaim, bool) {
	var active FocusClaim
	found := false
	for _, claim := range claims {
		if !claim.Valid(now) {
			continue
		}
		if !found || !claim.ClaimedAt.Before(active.ClaimedAt) {
			active, found = claim, true
		}
	}
	return active, found
}

// Moved from internal/macapp/browser.go.
//
// Valid reports whether the claim names an app and its lease covers now.
func (c FocusClaim) Valid(now time.Time) bool {
	return strings.TrimSpace(c.AppID) != "" && !c.ClaimedAt.IsZero() && c.LeaseUntil.After(c.ClaimedAt) && now.Before(c.LeaseUntil)
}
