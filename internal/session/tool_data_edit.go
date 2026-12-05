package session

import "encoding/json"

// toolDataFields is a decoded tool_data blob: its top-level keys with their
// raw JSON values.
type toolDataFields = map[string]json.RawMessage

// editToolData decodes td, applies one edit and encodes the result. The edit
// returns false to leave td exactly as it was (nothing to write, or a value
// that cannot be encoded). A blob that is not a JSON object decodes as empty,
// as every Write*ToToolData helper has always treated it.
//
// The Write*ToToolData helpers are each one apply* edit wrapped in this.
// instanceToRow runs all of its edits on one decoded blob instead
// (applyInstanceToolDataExtras): the same result, decoded and encoded once
// rather than once per helper.
func editToolData(td json.RawMessage, apply func(toolDataFields) bool) json.RawMessage {
	m := toolDataFields{}
	if len(td) > 0 {
		_ = json.Unmarshal(td, &m)
	}
	if !apply(m) {
		return td
	}
	out, err := json.Marshal(m)
	if err != nil {
		return td
	}
	return out
}
