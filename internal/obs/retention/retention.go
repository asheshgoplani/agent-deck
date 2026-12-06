// Package retention is the one prune entry point of the observability
// layer (MASTER-PLAN section 8): status history in state.db, and security
// signals, session links and errors, and trace spans and events in the
// per-profile trace.db. Each store keeps its own Prune; Run applies one
// Policy to all of them so the windows live in one place.
package retention

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/links"
	"github.com/asheshgoplani/agent-deck/internal/obs/security"
	"github.com/asheshgoplani/agent-deck/internal/trace"
)

// Policy is how long each kind of observability data is kept. Zero keeps
// that data forever (pruning off).
type Policy struct {
	// StatusHistory: state.db status_history rows by changed_at (each live
	// session's newest row is always kept).
	StatusHistory time.Duration
	// Security: obs_security_signal rows by last_seen.
	Security time.Duration
	// Links: obs_session_link rows by first_seen and obs_session_error
	// rows by last_at.
	Links time.Duration
	// Trace: trace.db spans by started_at and events by at.
	Trace time.Duration
}

const day = 24 * time.Hour

// DefaultPolicy is MASTER-PLAN section 8: status history 30 days, security
// signals 90 days after last seen, links and errors 90 days, trace spans
// and events 30 days.
func DefaultPolicy() Policy {
	return Policy{StatusHistory: 30 * day, Security: 90 * day, Links: links.DefaultRetention, Trace: 30 * day}
}

// StatusHistoryPruner is the state.db side (*statedb.StateDB).
type StatusHistoryPruner interface {
	PruneStatusHistory(olderThan time.Time) (int64, error)
}

// Targets are the open stores to prune; a nil one is skipped.
type Targets struct {
	State StatusHistoryPruner
	// Trace is a writable trace.db (trace.Open, so at schema v2).
	Trace *trace.Store
}

// Result counts the rows each prune deleted.
type Result struct {
	StatusHistory int64
	Security      int64
	// Links counts link and error rows together.
	Links       int64
	TraceSpans  int64
	TraceEvents int64
	Traces      int64
}

// Run prunes every target by p, relative to now. Every prune runs even when
// an earlier one fails; the errors are joined.
func Run(ctx context.Context, t Targets, p Policy, now time.Time) (Result, error) {
	var res Result
	var errs []error
	if t.State != nil && p.StatusHistory > 0 {
		n, err := t.State.PruneStatusHistory(now.Add(-p.StatusHistory))
		res.StatusHistory = n
		if err != nil {
			errs = append(errs, fmt.Errorf("pruning status history: %w", err))
		}
	}
	if t.Trace != nil {
		db := t.Trace.DB()
		if p.Security > 0 {
			n, err := security.Prune(ctx, db, now.Add(-p.Security))
			res.Security = n
			if err != nil {
				errs = append(errs, err)
			}
		}
		if p.Links > 0 {
			n, err := links.Prune(db, now.Add(-p.Links))
			res.Links = n
			if err != nil {
				errs = append(errs, err)
			}
		}
		if p.Trace > 0 {
			tr, err := t.Trace.PruneOlderThan(now.Add(-p.Trace))
			res.TraceSpans, res.TraceEvents, res.Traces = tr.Spans, tr.Events, tr.Traces
			if err != nil {
				errs = append(errs, err)
			}
		}
	}
	return res, errors.Join(errs...)
}
