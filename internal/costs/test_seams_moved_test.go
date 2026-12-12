package costs

// Moved from internal/costs/scan_all.go.
//
// AccountForTranscript names the account of a transcript at
// <configdir>/projects/<slug>/<id>.jsonl (or deeper, for subagents), or ""
// when the path has no projects/ segment.
func AccountForTranscript(path string) string {
	return AccountForTranscriptIn(path, nil)
}
