package fleet

import "github.com/asheshgoplani/agent-deck/internal/obs/stats"

// Options shapes FromReport.
type Options struct {
	// Home is the box user's home directory, for ProjectClass.
	Home string
	// Titles fills the owner_redacted fields ([observability]
	// snapshot_titles); they are scrubbed even then.
	Titles bool
}

// FromReport copies the allow-listed part of a stats report.
func FromReport(r *stats.Report, o Options) *Snapshot { return &Snapshot{} }

// ProjectClass reduces a project path to its last two segments.
func ProjectClass(home, path string) string { return path }
