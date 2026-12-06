// Package retention is the one prune entry point of the observability
// layer (MASTER-PLAN section 8). (red stub)
package retention

import (
	"context"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/trace"
)

// Policy is how long each kind of observability data is kept. Zero keeps
// that data forever (pruning off).
type Policy struct {
	StatusHistory time.Duration
	Security      time.Duration
	Links         time.Duration
	Trace         time.Duration
}

// DefaultPolicy is MASTER-PLAN section 8. (red stub)
func DefaultPolicy() Policy { return Policy{} }

// StatusHistoryPruner is the state.db side (*statedb.StateDB).
type StatusHistoryPruner interface {
	PruneStatusHistory(olderThan time.Time) (int64, error)
}

// Targets are the open stores to prune; a nil one is skipped.
type Targets struct {
	State StatusHistoryPruner
	Trace *trace.Store
}

// Result counts the rows each prune deleted.
type Result struct {
	StatusHistory int64
	Security      int64
	Links         int64
	TraceSpans    int64
	TraceEvents   int64
	Traces        int64
}

// Run prunes every target by p, relative to now. (red stub)
func Run(ctx context.Context, t Targets, p Policy, now time.Time) (Result, error) {
	return Result{}, nil
}
