//go:build !darwin

package tmux

// processStartFingerprintOS has no exec-free fingerprint to offer here. On
// Linux the start time itself comes from /proc and is never cached, so this
// only matters on a host without /proc, where a cached `ps` read is bounded
// by liveness and processStartCacheTTL instead.
func processStartFingerprintOS(int) (string, bool) { return "", false }
