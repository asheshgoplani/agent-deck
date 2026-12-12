package send

// Moved from internal/send/outcome.go.
//
// BodyArrived reports whether a new copy of the body has been observed.
func (o *Observer) BodyArrived() bool { return o.ev.BodyArrived }

// Moved from internal/send/typedcheck.go.
//
// ProbeComposerBeforeSend reads one pane capture taken immediately before an
// initial submit and returns the two facts TypeAndSubmit and its verify loop
// need from it: pasteMarkerFree (no "[Pasted text …]" marker, so a marker seen
// later is our own collapsed payload, issue #1777) and suggestionShown (a
// Claude prompt suggestion is painted, so Enter waits until our typed text
// replaced it). claude says the target is a Claude composer; the suggestion
// rule applies to nothing else. A capture failure reports both false.
func ProbeComposerBeforeSend(capture func() (string, error), claude bool) (pasteMarkerFree, suggestionShown bool) {
	p := ProbeComposer(capture, claude)
	return p.PasteMarkerFree, p.SuggestionShown
}
