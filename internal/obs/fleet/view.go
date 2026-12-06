package fleet

import "time"

// ViewSchemaV1 is the value of View.Schema.
const ViewSchemaV1 = "agent-deck.fleet/v1"

// DefaultStaleAfter is the age past which a box's snapshot is stale.
const DefaultStaleAfter = 30 * time.Minute

// View is the merged fleet record.
type View struct {
	Schema            string        `json:"schema"`
	GeneratedAt       time.Time     `json:"generated_at"`
	StaleAfterSeconds int64         `json:"stale_after_seconds"`
	Unsafe            []BoxSignal   `json:"unsafe"`
	Boxes             []Box         `json:"boxes"`
	Totals            FleetTotals   `json:"totals"`
	Problems          []LoadProblem `json:"problems,omitempty"`
}

// Box is one box's line of the fleet view.
type Box struct {
	Box        string        `json:"box"`
	Profile    string        `json:"profile"`
	Local      bool          `json:"local"`
	TakenAt    time.Time     `json:"taken_at"`
	AgeSeconds int64         `json:"age_seconds"`
	Stale      bool          `json:"stale"`
	Sessions   int           `json:"sessions"`
	WithUsage  int           `json:"with_usage"`
	Usage      Usage         `json:"usage"`
	ByStatus   []StatusCount `json:"by_status"`
	// HighSignals counts the box's active unsafe (new high) signals.
	HighSignals   int        `json:"high_signals"`
	SecurityRunAt *time.Time `json:"security_run_at,omitempty"`
}

// BoxSignal is one unsafe signal and the box it came from.
type BoxSignal struct {
	Box string `json:"box"`
	Signal
}

// FleetTotals sums every box.
type FleetTotals struct {
	Boxes        int   `json:"boxes"`
	StaleBoxes   int   `json:"stale_boxes"`
	Sessions     int   `json:"sessions"`
	WithUsage    int   `json:"with_usage"`
	WithoutUsage int   `json:"without_usage"`
	Usage        Usage `json:"usage"`
}

// LoadProblem is a snapshot file that could not be used.
type LoadProblem struct {
	File   string `json:"file"`
	Reason string `json:"reason"`
}

// LoadDir reads every *.json snapshot in dir.
func LoadDir(dir string) ([]*Snapshot, []LoadProblem, error) { return nil, nil, errNotImplemented }

// Merge builds the fleet view of the local snapshot and the others.
func Merge(local *Snapshot, others []*Snapshot, problems []LoadProblem, now time.Time, staleAfter time.Duration) *View {
	return &View{}
}
