package update

import "github.com/asheshgoplani/agent-deck/internal/termtext"

// Clean makes every printable field of a decoded timer status safe to print
// (termtext.CleanField). A status read from another machine (a remote's
// `update --timer-status --json`, the remote cache) is cleaned right after
// it is decoded; the CLI and the TUI print these fields as they are.
func (s *TimerStatus) Clean() {
	s.Kind = termtext.CleanField(s.Kind)
	s.Path = termtext.CleanField(s.Path)
	s.Detail = termtext.CleanField(s.Detail)
	s.LegacyUnit = termtext.CleanField(s.LegacyUnit)
	s.LegacyPath = termtext.CleanField(s.LegacyPath)
	s.LastRun = termtext.CleanField(s.LastRun)
	s.NextRun = termtext.CleanField(s.NextRun)
	s.Note = termtext.CleanField(s.Note)
}

// Clean is TimerStatus.Clean for a decoded install/ensure answer.
func (r *TimerEnsureResult) Clean() {
	r.Action = termtext.CleanField(r.Action)
	r.Reason = termtext.CleanField(r.Reason)
	r.Migrated = termtext.CleanField(r.Migrated)
	for i := range r.Backups {
		r.Backups[i] = termtext.CleanField(r.Backups[i])
	}
	r.Note = termtext.CleanField(r.Note)
	r.Status.Clean()
}
