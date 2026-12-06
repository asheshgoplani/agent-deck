package ui

import (
	"context"
	"os"
	"strings"

	agentdeck "github.com/asheshgoplani/agent-deck"
	"github.com/asheshgoplani/agent-deck/internal/reportloop"
	"github.com/asheshgoplani/agent-deck/internal/update"
)

// headerVersionBadgeText is the header's right-aligned version: "v1.16.41",
// plus " · update 1.16.42" when the cached update check knows a newer
// release. A quiet mark, not a banner; the yellow banner keeps its own
// rules (nudge, installed, orphaned).
func headerVersionBadgeText(version string, info *update.UpdateInfo) string {
	text := "v" + strings.TrimPrefix(version, "v")
	if info != nil && info.Available && !update.IsDevBuild(version) {
		if latest := strings.TrimPrefix(strings.TrimSpace(info.LatestVersion), "v"); latest != "" {
			text += " · update " + latest
		}
	}
	return text
}

// changelogWithEmbeddedFallback wraps the What's new changelog fetch: when
// it fails (offline, GitHub down), the CHANGELOG.md embedded in the binary
// is used, which always has the running release's notes.
func changelogWithEmbeddedFallback(fetch func(context.Context) (string, error), embedded string) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		text, err := fetch(ctx)
		if err != nil && strings.TrimSpace(embedded) != "" {
			return embedded, nil
		}
		return text, err
	}
}

// defaultWhatsNewFetch is the dialog's changelog source: the network fetch
// with the embedded changelog as fallback. An operator-set
// AGENTDECK_CHANGELOG_URL is used as is, so its failures stay visible.
func defaultWhatsNewFetch() func(context.Context) (string, error) {
	if strings.TrimSpace(os.Getenv(reportloop.ChangelogEnv)) != "" {
		return reportloop.FetchChangelog
	}
	return changelogWithEmbeddedFallback(reportloop.FetchChangelog, agentdeck.Changelog)
}
