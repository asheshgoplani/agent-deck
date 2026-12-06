package session

import "encoding/json"

// TrackCommandExit is creation provenance stored in tool_data so a fresh CLI
// process can distinguish a one-shot command from an older interactive shell.
// False is written explicitly so edits cannot resurrect a stale true value
// through MergeToolDataExtras.
func writeTrackCommandExitToToolData(td json.RawMessage, track bool) json.RawMessage {
	return editToolData(td, func(m toolDataFields) bool { return applyTrackCommandExit(m, track) })
}

func applyTrackCommandExit(m toolDataFields, track bool) bool {
	m["track_command_exit"], _ = json.Marshal(track)
	return true
}

func readTrackCommandExitFromToolData(td json.RawMessage) bool {
	var v struct {
		Track bool `json:"track_command_exit"`
	}
	_ = json.Unmarshal(td, &v)
	return v.Track
}
