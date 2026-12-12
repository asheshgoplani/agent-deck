package retention

import (
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/links"
)

// Moved from internal/obs/retention/retention.go.
const day = 24 * time.Hour

// Moved from internal/obs/retention/retention.go.
//
// DefaultPolicy is MASTER-PLAN section 8: status history 30 days, security
// signals 90 days after last seen, links and errors 90 days, trace spans
// and events 30 days.
func DefaultPolicy() Policy {
	return Policy{StatusHistory: 30 * day, Security: 90 * day, Links: links.DefaultRetention, Trace: 30 * day}
}
