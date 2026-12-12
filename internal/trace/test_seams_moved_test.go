package trace

import (
	"strings"
)

// Moved from internal/trace/level.go.
//
// ResolveLevel applies the env-over-config rule: a non-empty env value wins,
// otherwise the config value applies.
func ResolveLevel(envValue, configValue string) Level {
	if strings.TrimSpace(envValue) != "" {
		return ParseLevel(envValue)
	}
	return ParseLevel(configValue)
}
