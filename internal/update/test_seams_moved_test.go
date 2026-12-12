package update

import (
	"context"
	"errors"
)

// Moved from internal/update/checksum.go.
//
// DownloadVerifiedBinary downloads the release archive for goos/goarch, verifies
// its SHA-256 against the release's checksums.txt, then extracts and returns the
// agent-deck binary bytes. It is the integrity gate for remote deploys and is
// safe to reuse for local self-update. It fails closed: a missing platform
// asset, a missing checksums.txt asset, an asset absent from checksums.txt, or a
// hash mismatch all abort BEFORE any binary is returned.
func DownloadVerifiedBinary(release *Release, goos, goarch string) ([]byte, error) {
	return DownloadVerifiedBinaryContext(context.Background(), release, goos, goarch, nil)
}

// Moved from internal/update/launchd.go.
//
// IsAgentRestartError reports whether err is an AgentRestartError.
func IsAgentRestartError(err error) bool {
	var e *AgentRestartError
	return errors.As(err, &e)
}

// Moved from internal/update/update.go.
//
// Moved from internal/update/update.go.
//
// fetchRecentReleases fetches the most recent `limit` releases from GitHub
// (newest first). Used by CheckForUpdate to compute ReleasesBehind.
func fetchRecentReleases(limit int) ([]Release, error) {
	releases, _, _, err := fetchRecentReleasesConditional(limit, "")
	return releases, err
}
