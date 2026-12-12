package platform

// Moved from internal/platform/platform.go.
//
// IsWSL1 returns true if running specifically in WSL1
func IsWSL1() bool {
	return Detect() == PlatformWSL1
}

// Moved from internal/platform/platform.go.
//
// IsWSL2 returns true if running specifically in WSL2
func IsWSL2() bool {
	return Detect() == PlatformWSL2
}
