package openpages

// Moved from internal/openpages/render.go.
//
// Render reads p from disk under roots and returns it as one document a
// phone WebView can show from a string: HTML as written with its allowed
// relative assets inlined as data: URIs, Markdown rendered by
// RenderMarkdown, text in <pre>, an image in <img>. The page and every asset
// pass the phone policy (privacy.go) at every call, and the document carries
// PageCSP in a <meta> at its top.
func Render(roots []string, p Page) (Rendered, error) { return RenderLinked(roots, p, nil) }

// Moved from internal/openpages/store.go.
//
// Last returns the newest page of a session.
func Last(profile, sessionID string) (Page, error) {
	pages, err := List(profile, sessionID)
	if err != nil {
		return Page{}, err
	}
	if len(pages) == 0 {
		return Page{}, ErrNotFound
	}
	return pages[0], nil
}
