package security

// Moved from internal/obs/security/keys.go.
//
// parseAuthorizedKeys parses data without a digest key: option values are
// not in the tokens.
func parseAuthorizedKeys(data []byte, display string) []Signal {
	return mergeAuthorizedKeys(nil, map[string]*keyState{}, data, display, nil)
}

// Moved from internal/obs/security/keys.go.
//
// mergeAuthorizedKeys appends one signal per new fingerprint in data;
// index tracks each fingerprint's signal, forced-command state and option
// lines. digestKey keys the option-value digests (nil: no values).
func mergeAuthorizedKeys(signals []Signal, index map[string]*keyState, data []byte, display string, digestKey []byte) []Signal {
	return mergeAuthorizedKeysFile(signals, index, data, display, digestKey, false)
}
