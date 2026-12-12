package todos

// Moved from internal/todos/match.go.
//
// Match returns the one open item that query names by words of its text.
// It returns ErrNotFound, an *AmbiguousError (errors.Is ErrAmbiguous) or
// a *CloseMatchError (errors.Is ErrCloseMatch), with the candidates oldest
// first.
func Match(items []Item, query string) (Item, error) {
	i, err := matchIndex(items, query)
	if err != nil {
		return Item{}, err
	}
	return items[i], nil
}
