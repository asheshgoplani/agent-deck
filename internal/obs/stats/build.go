package stats

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"time"
)

var errNotImplemented = errors.New("stats: not implemented")

// Format is an output format.
type Format int

const (
	FormatText Format = iota
	FormatMarkdown
	FormatJSON
)

// QuotaFunc returns an account's plan usage from the local quota cache, and
// false when the cache has nothing for it. It must not touch the network.
type QuotaFunc func(account string) (Limit, bool)

// Options configure Build.
type Options struct {
	DB       *sql.DB
	Box      string
	Profile  string
	Now      time.Time
	Location *time.Location
	Filter   Filter
	Quota    QuotaFunc
}

// Querier is the read side of *sql.DB, *sql.Tx and *sql.Conn.
type Querier interface {
	Query(query string, args ...any) (*sql.Rows, error)
}

// HistoryColumns names the columns of a status_history table.
type HistoryColumns struct {
	ID     string
	Status string
	At     string
}

// DetectHistory reports whether status_history exists and its columns.
func DetectHistory(q Querier) (HistoryColumns, bool, error) {
	return HistoryColumns{}, false, errNotImplemented
}

// Build builds the record.
func Build(ctx context.Context, opts Options) (*Report, error) {
	return nil, errNotImplemented
}

// Render writes one view of r.
func Render(w io.Writer, r *Report, view string, f Format) error {
	return errNotImplemented
}

// ViewNames lists the views.
func ViewNames() []string { return nil }
