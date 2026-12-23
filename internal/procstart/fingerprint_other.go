//go:build !darwin

package procstart

// fingerprintOS has no exec-free fingerprint to offer here. On
// Linux the start time itself comes from /proc and is never cached, so this
// only matters on a host without /proc, where a cached `ps` read is bounded
// by liveness and Cache.TTL instead.
func fingerprintOS(int) (string, bool) { return "", false }
