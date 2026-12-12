package sshcontrol

// Moved from internal/sshcontrol/sshcontrol.go.
//
// PreferredDir is the per-user directory path without creating or checking
// it, for tooling that only needs to inspect it.
func PreferredDir() string {
	return defaultResolver.preferred()
}
