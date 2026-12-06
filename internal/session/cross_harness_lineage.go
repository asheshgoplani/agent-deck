package session

import (
	"encoding/json"
	"strings"
)

const (
	crossHarnessSupersededByKey = "cross_harness_superseded_by"
	crossHarnessSupersedesKey   = "cross_harness_supersedes"
)

// WriteCrossHarnessLineageToToolData keeps reversible replacement lineage in
// the forward-compatible tool_data extras zone. It deliberately records IDs
// only: no transcript, prompt, account material, or native metadata is copied.
func WriteCrossHarnessLineageToToolData(td json.RawMessage, supersededBy, supersedes string) json.RawMessage {
	return editToolData(td, func(m toolDataFields) bool { return applyCrossHarnessLineage(m, supersededBy, supersedes) })
}

func applyCrossHarnessLineage(m toolDataFields, supersededBy, supersedes string) bool {
	for key, value := range map[string]string{
		crossHarnessSupersededByKey: strings.TrimSpace(supersededBy),
		crossHarnessSupersedesKey:   strings.TrimSpace(supersedes),
	} {
		encoded, _ := json.Marshal(value)
		m[key] = encoded
	}
	return true
}

func readCrossHarnessLineage(td json.RawMessage, key string) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal(td, &fields) != nil {
		return ""
	}
	var value string
	if json.Unmarshal(fields[key], &value) != nil {
		return ""
	}
	return value
}

func ReadCrossHarnessSupersededByFromToolData(td json.RawMessage) string {
	return readCrossHarnessLineage(td, crossHarnessSupersededByKey)
}

func ReadCrossHarnessSupersedesFromToolData(td json.RawMessage) string {
	return readCrossHarnessLineage(td, crossHarnessSupersedesKey)
}
