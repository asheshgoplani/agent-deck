package fleet

// FieldClass is one leaf field of the snapshot and its privacy class.
type FieldClass struct {
	// Path is the field's JSON path, "sessions[].usage.today.input".
	Path  string
	Class string
}

// PrivacyFields lists every field of Snapshot with its privacy tag.
func PrivacyFields() []FieldClass { return nil }
