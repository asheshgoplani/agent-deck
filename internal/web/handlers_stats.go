package web

import (
	"context"

	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
)

// StatsSource builds the stats record of the server's profile, read-only,
// the same record `agent-deck stats --json` prints.
type StatsSource func(ctx context.Context, filter stats.Filter) (*stats.Report, error)

// SetStatsSource injects the stats record builder behind GET /api/stats.
func (s *Server) SetStatsSource(src StatsSource) {
	s.statsSource = src
}
