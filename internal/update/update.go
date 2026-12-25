// Package update provides version checking and self-update functionality.
package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
	"github.com/asheshgoplani/agent-deck/internal/optiming"
)

const (
	// GitHubRepo is the repository to check for updates
	GitHubRepo = "asheshgoplani/agent-deck"

	// CacheFileName stores the last update check result
	CacheFileName = "update-cache.json"

	// DefaultCheckInterval is the default check interval (1 hour)
	// Can be overridden via config.toml [updates] check_interval_hours
	DefaultCheckInterval = 1 * time.Hour
)

// checkInterval stores the configurable interval (set via
// SetCheckIntervalDuration)
var checkInterval = DefaultCheckInterval

// Tests in this package may set apiBaseURL directly for loopback fixtures.
// An invalid sandbox override must never fall back to live web or REST calls.
var apiBaseURL = configuredAPIBase(os.Getenv("AGENTDECK_GITHUB_API_BASE_URL"))

func configuredAPIBase(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return defaultAPIBaseURL
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		strings.ContainsAny(raw, "?# \\") || strings.HasSuffix(u.Host, ":") {
		return ""
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return ""
		}
	}
	return strings.TrimRight(u.String(), "/")
}

// detectHomebrewManagedInstall is a test seam for self-update install paths.
var detectHomebrewManagedInstall = DetectHomebrewManagedInstall

// bridgeScriptInstaller refreshes the conductor bridge script. It is injected
// by the CLI layer so this package stays independent of internal/session.
var bridgeScriptInstaller func() error

// conductorDirResolver resolves the base conductor directory, honoring the
// [conductor].dir config override. It is injected by the CLI layer (same
// pattern as bridgeScriptInstaller) so this package stays independent of
// internal/session and avoids an import cycle. When nil (non-CLI callers),
// UpdateBridgePy falls back to the default XDG/legacy resolution.
var conductorDirResolver func() (string, error)

// SetCheckIntervalDuration sets the update check interval directly. Used to
// wire [updates].check_interval (a duration string, default 90s) so the
// near-event-driven poll cadence isn't limited to whole hours.
func SetCheckIntervalDuration(d time.Duration) {
	if d > 0 {
		checkInterval = d
	}
}

// cacheFreshMarginMax caps the margin cacheFreshFor takes off the interval.
const cacheFreshMarginMax = 10 * time.Second

// cacheFreshFor is how long a saved check answers CheckForUpdate without a
// poll: the check interval less a small margin (10%, at most 10s).
//
// A headless poller (notify-daemon, `web --no-tui`) ticks every check
// interval, and the cache it saved on the previous tick is stamped after
// that tick's network round trip. Compared against the full interval, the
// next tick finds the cache younger than the interval by that lag, serves
// it, and only every second tick reaches GitHub: a new release was noticed
// up to twice check_interval (default 90s, so 3 min) after publishing. The
// margin absorbs the lag so every tick polls, as check_interval documents.
// REST fallbacks use conditional requests, and a cache another process
// saved moments ago is still shared.
func cacheFreshFor(interval time.Duration) time.Duration {
	margin := interval / 10
	if margin > cacheFreshMarginMax {
		margin = cacheFreshMarginMax
	}
	return interval - margin
}

// SetBridgeScriptInstaller configures the bridge.py installer used after updates.
func SetBridgeScriptInstaller(installer func() error) {
	bridgeScriptInstaller = installer
}

// SetConductorDirResolver configures the resolver used to locate the base
// conductor directory (honoring the [conductor].dir override) after updates.
func SetConductorDirResolver(resolver func() (string, error)) {
	conductorDirResolver = resolver
}

// Release represents a GitHub release
type Release struct {
	TagName     string    `json:"tag_name"`
	Name        string    `json:"name"`
	PublishedAt time.Time `json:"published_at"`
	HTMLURL     string    `json:"html_url"`
	Assets      []Asset   `json:"assets"`
	// Draft and Prerelease let the publish-window fallback mirror GitHub's
	// /releases/latest semantics when it walks the full release listing, which
	// (unlike /releases/latest) includes drafts and pre-releases. See
	// SelectInstallableRelease.
	Draft      bool `json:"draft"`
	Prerelease bool `json:"prerelease"`
}

// Asset represents a release asset (binary download)
type Asset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
}

// UpdateCache stores the last check result
type UpdateCache struct {
	CheckedAt      time.Time `json:"checked_at"`
	LatestVersion  string    `json:"latest_version"`
	CurrentVersion string    `json:"current_version"`
	DownloadURL    string    `json:"download_url"`
	ReleaseURL     string    `json:"release_url"`
	ReleasesBehind int       `json:"releases_behind,omitempty"`
	// ETag is the GitHub response's ETag for /releases/latest, sent back as
	// If-None-Match on the next poll. GitHub answers an unchanged resource
	// with 304 Not Modified, which does not count against the caller's API
	// rate limit, so polling every check_interval (default 90s) stays cheap
	// between releases.
	ETag string `json:"etag,omitempty"`
	// ReleasesETag and RecentTags are the ETag and tag names of the last
	// /releases listing, so recounting ReleasesBehind after an upgrade
	// revalidates the listing (304, free) instead of re-fetching it.
	ReleasesETag string   `json:"releases_etag,omitempty"`
	RecentTags   []string `json:"recent_tags,omitempty"`
	// RecheckAt is set when a poll was refused for the rate limit: when
	// GitHub said the budget comes back. Until then only web discovery
	// and cached answers are available. At reset we refresh the API
	// details even if a web check just refreshed CheckedAt.
	RecheckAt time.Time `json:"recheck_at,omitempty"`
}

// UpdateInfo contains information about an available update
type UpdateInfo struct {
	Available      bool
	CurrentVersion string
	LatestVersion  string
	DownloadURL    string
	ReleaseURL     string
	// ReleasesBehind is the number of published releases newer than the
	// current version, capped at recentReleasesLimit. Populated when the
	// full /releases listing is fetched alongside /releases/latest.
	ReleasesBehind int
	// PublishingVersion is set when the newest release on GitHub has no
	// installable binary for this platform yet — i.e. the release is mid-publish
	// (#1759). When the API has an installable fallback, LatestVersion and
	// DownloadURL identify it. With only a web tag, Available is false and
	// DownloadURL is empty. Callers should mention
	// StillPublishingHint so the user knows a newer version is imminent.
	// Empty in the normal case.
	PublishingVersion string
}

// NudgeThreshold is the minimum "releases behind" count that triggers the
// startup nudge. Users with fewer releases to catch up on see the usual
// (quieter) update banner, not the nudge.
const NudgeThreshold = 5

// SkipUpdateCheckEnv is the env var that fully disables update checking.
// Set AGENTDECK_SKIP_UPDATE_CHECK=1 in CI, in automation, or for users on
// locked-down networks.
const SkipUpdateCheckEnv = "AGENTDECK_SKIP_UPDATE_CHECK"

// recentReleasesLimit is how many recent releases we ask GitHub for when
// counting how far behind the user is. We only need to know "more than
// NudgeThreshold", so a single page is plenty.
const recentReleasesLimit = 30

// isUpdateCheckSkipped reports whether AGENTDECK_SKIP_UPDATE_CHECK is set to
// a truthy value.
func isUpdateCheckSkipped() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(SkipUpdateCheckEnv))) {
	case "", "0", "false", "no", "off":
		return false
	}
	return true
}

// getCacheDir returns the cache directory path
func getCacheDir() (string, error) {
	return agentpaths.CacheDir()
}

// loadCache loads the update cache from disk
func loadCache() (*UpdateCache, error) {
	cacheDir, err := getCacheDir()
	if err != nil {
		return nil, err
	}

	cachePath := filepath.Join(cacheDir, CacheFileName)
	data, err := os.ReadFile(cachePath)
	if err != nil {
		return nil, err
	}

	var cache UpdateCache
	if err := json.Unmarshal(data, &cache); err != nil {
		return nil, err
	}

	return &cache, nil
}

// saveCache saves the update cache to disk
func saveCache(cache *UpdateCache) error {
	unlock := lockCacheWrites()
	defer unlock()
	// Another process may have recorded a refusal during web discovery.
	if disk, err := loadCache(); err == nil && rateLimitPending(disk, timeNow()) && disk.RecheckAt.After(cache.RecheckAt) {
		merged := *cache
		merged.RecheckAt = disk.RecheckAt
		return saveCacheLocked(&merged)
	}
	return saveCacheLocked(cache)
}

// cacheLockFileName serializes writers of the update cache across
// processes, so a rate-limit mark (a read-modify-write) cannot overwrite an
// answer another process saves in between.
const cacheLockFileName = "update-cache.lock"

// cacheLockWait bounds how long a cache writer waits for the lock before it
// writes without it: the cache is best-effort and a stuck holder must not
// block an update check.
const cacheLockWait = 2 * time.Second

// lockCacheWrites takes the cache write lock (an flock on Unix; a no-op on
// Windows), waiting at most cacheLockWait. The returned func releases it.
// When the lock cannot be taken it returns a no-op and the caller writes
// unlocked, as before the lock existed.
func lockCacheWrites() func() {
	cacheDir, err := getCacheDir()
	if err != nil {
		return func() {}
	}
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		return func() {}
	}
	f, err := os.OpenFile(filepath.Join(cacheDir, cacheLockFileName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return func() {}
	}
	deadline := time.Now().Add(cacheLockWait)
	for {
		ok, lockErr := flockExclusiveNB(f)
		if ok && lockErr == nil {
			return func() { flockRelease(f); _ = f.Close() }
		}
		if lockErr != nil || time.Now().After(deadline) {
			_ = f.Close()
			return func() {}
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// saveCacheLocked writes the cache; the caller holds lockCacheWrites.
func saveCacheLocked(cache *UpdateCache) error {
	cacheDir, err := getCacheDir()
	if err != nil {
		return err
	}

	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		return err
	}

	data, err := json.MarshalIndent(cache, "", "  ")
	if err != nil {
		return err
	}

	// Temp file + rename: a reader in another process (readers take no
	// lock) sees the old cache or the new one, never a torn write.
	cachePath := filepath.Join(cacheDir, CacheFileName)
	return atomicfile.WriteFile(cachePath, data, 0644)
}

// resolveGitHubToken returns a GitHub token from (in order) GITHUB_TOKEN,
// GH_TOKEN, or `gh auth token --hostname github.com`. Returns "" if none
// are available. The gh lookup is pinned to github.com because that is the
// only host we talk to: without the flag gh returns the token for its
// "default" host, which on a GitHub Enterprise-only machine is the
// enterprise credential. Any failure invoking `gh` (including "no token
// for github.com") is treated as "no token" so we fall back to anonymous
// requests.
//
// When none of those yields a token, the fallback set with
// SetGitHubTokenFallback (the CLI wires a GITHUB_TOKEN or GH_TOKEN the
// user already stored with `agent-deck secret set`) is asked last. A
// background service (the notify daemon, a controller's nudge over ssh)
// often has no GITHUB_TOKEN and no usable gh login even where the user's
// shell does. A token is never required: without one the request goes out
// anonymously.
func resolveGitHubToken() string {
	if t := strings.TrimSpace(os.Getenv("GITHUB_TOKEN")); t != "" {
		return t
	}
	if t := strings.TrimSpace(os.Getenv("GH_TOKEN")); t != "" {
		return t
	}
	if _, err := exec.LookPath("gh"); err == nil {
		if out, err := exec.Command("gh", "auth", "token", "--hostname", "github.com").Output(); err == nil {
			if t := strings.TrimSpace(string(out)); t != "" {
				return t
			}
		}
	}
	if githubTokenFallback != nil {
		return strings.TrimSpace(githubTokenFallback())
	}
	return ""
}

// githubTokenFallback is the last token source resolveGitHubToken asks; see
// SetGitHubTokenFallback.
var githubTokenFallback func() string

// SetGitHubTokenFallback sets a token source resolveGitHubToken asks after
// the environment and gh. It must return "" when it has no token and must
// never print or log the value.
func SetGitHubTokenFallback(f func() string) {
	githubTokenFallback = f
}

// dropTokenOffGitHub is the API client's redirect policy: Go's default
// (at most 10 redirects) plus no Authorization header on a hop to a URL
// tokenAllowedFor refuses. Go itself keeps the header on a redirect to the
// same host name (any port) or a subdomain of it, which is wider than
// "only https://api.github.com".
func dropTokenOffGitHub(req *http.Request, via []*http.Request) error {
	if len(via) > 0 && via[0].URL.Scheme == "https" && req.URL.Scheme != "https" {
		return errors.New("refusing non-HTTPS GitHub API redirect")
	}
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if !tokenAllowedFor(req.URL) {
		req.Header.Del("Authorization")
	}
	return nil
}

// githubTokenHost is the only host a GitHub token is ever sent to.
const githubTokenHost = "api.github.com" //nolint:gosec // G101: a host name, not a credential

// tokenAllowedFor reports whether a GitHub token may be attached to a
// request for u: only https://api.github.com. AGENTDECK_GITHUB_API_BASE_URL
// can point the update check at another server (a fake release server in a
// sandbox), and that server must never receive the user's token. A test
// seam so fake-server tests can opt their httptest server in.
var tokenAllowedFor = func(u *url.URL) bool {
	return u.Scheme == "https" && strings.EqualFold(u.Hostname(), githubTokenHost) && (u.Port() == "" || u.Port() == "443")
}

// githubAPIGet performs an authenticated GET against the GitHub API when a
// token is available. On a 403 response from an unauthenticated request it
// returns a friendlier rate-limit error pointing the user at authentication.
func githubAPIGet(url string) (*http.Response, bool, error) {
	return githubAPIGetConditional(url, "")
}

// githubAPIGetConditional is githubAPIGet with an optional If-None-Match
// sent when etag is non-empty, so an unchanged release answers 304 Not
// Modified instead of re-sending (and re-billing the rate limit for) the
// full body.
//
// A rate-limited answer (403/429, see rateLimitFromResponse) whose wait is
// short is retried in place (inlineRateLimitWait); otherwise it comes back
// as a *RateLimitError with the reset time, and resp is nil.
func githubAPIGetConditional(rawURL, etag string) (*http.Response, bool, error) {
	if apiBaseURL == "" {
		return nil, false, errors.New("AGENTDECK_GITHUB_API_BASE_URL must be a valid HTTPS base URL")
	}
	token := ""
	authed := false
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequest(http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, false, err
		}
		if attempt == 0 && tokenAllowedFor(req.URL) {
			token = resolveGitHubToken()
			authed = token != ""
		}
		if authed {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}

		// Check after any slow token lookup, immediately before sending.
		// This guards direct tag fetches, optional listings and inline retries.
		if c, err := loadCache(); err == nil && rateLimitPending(c, timeNow()) {
			return nil, false, &RateLimitError{Status: http.StatusForbidden, ResetAt: c.RecheckAt, held: true}
		}
		client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: dropTokenOffGitHub}
		resp, err := client.Do(req)
		if err != nil {
			return nil, authed, err
		}
		rl, limited := rateLimitFromResponse(resp, authed, timeNow())
		if !limited {
			return resp, authed, nil
		}
		resp.Body.Close()
		now := timeNow()
		wait, retry := inlineRateLimitWait(rl, attempt, now)
		if retry {
			// Share the actual inline deadline, including its slack or the
			// backoff for a missing reset. The next iteration rechecks for
			// any longer hold published while this request slept.
			deadline := now.Add(wait)
			recordRateLimitReset(deadline)
			if rateLimitSleep(context.Background(), deadline.Sub(timeNow())) == nil {
				continue
			}
		}
		recordRateLimitReset(recheckAtFor(rl))
		return nil, authed, rl
	}
}

// statusError is the error for a non-OK GitHub answer that is not a rate
// limit (those come back from githubAPIGetConditional as *RateLimitError).
// An anonymous 403 without rate-limit signals still says how to
// authenticate.
func statusError(status int, authed bool) error {
	if status == http.StatusForbidden && !authed {
		return fmt.Errorf("GitHub API returned status 403 to an anonymous request. Set GITHUB_TOKEN or install/login with the gh CLI to authenticate")
	}
	return fmt.Errorf("GitHub API returned status %d", status)
}

// fetchRecentReleasesConditional fetches the most recent `limit` releases from
// GitHub (newest first; CheckForUpdate uses them to compute ReleasesBehind)
// with If-None-Match: on a 304 (notModified) releases is nil and the caller
// keeps its cached listing; newETag is the answer's ETag either way.
func fetchRecentReleasesConditional(limit int, etag string) (releases []Release, newETag string, notModified bool, err error) {
	if limit <= 0 {
		limit = recentReleasesLimit
	}
	url := fmt.Sprintf("%s/repos/%s/releases?per_page=%d", apiBaseURL, GitHubRepo, limit)

	resp, authed, err := githubAPIGetConditional(url, etag)
	if err != nil {
		return nil, "", false, fmt.Errorf("failed to list releases: %w", err)
	}
	defer resp.Body.Close()
	newETag = resp.Header.Get("ETag")

	if resp.StatusCode == http.StatusNotModified {
		return nil, newETag, true, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, newETag, false, statusError(resp.StatusCode, authed)
	}

	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&releases); err != nil {
		return nil, newETag, false, fmt.Errorf("failed to parse release list: %w", err)
	}
	return releases, newETag, false, nil
}

// releaseTags is the tag names of releases, as UpdateCache.RecentTags keeps them.
func releaseTags(releases []Release) []string {
	tags := make([]string, 0, len(releases))
	for _, r := range releases {
		tags = append(tags, r.TagName)
	}
	return tags
}

// countTagsBehind is CountReleasesBehind over cached tag names.
func countTagsBehind(currentVersion string, tags []string) int {
	behind := 0
	for _, t := range tags {
		if ReleaseSupersedes(t, currentVersion) {
			behind++
		}
	}
	return behind
}

// CountReleasesBehind returns how many entries in `releases` are strictly
// newer than `currentVersion`. The "v" prefix is tolerated on both sides.
// If `currentVersion` is ahead of every release (or matches the newest),
// the result is 0 — never negative.
func CountReleasesBehind(currentVersion string, releases []Release) int {
	behind := 0
	for _, r := range releases {
		if ReleaseSupersedes(r.TagName, currentVersion) {
			behind++
		}
	}
	return behind
}

// CachedUpdateInfo returns the update info from the on-disk cache without
// touching the network. Used by `agent-deck --version` to annotate the
// banner instantly (never blocks on a GitHub call). Returns (nil, nil) if
// there is no cache yet; err only on corruption.
func CachedUpdateInfo(currentVersion string) (*UpdateInfo, error) {
	if isUpdateCheckSkipped() {
		return nil, nil
	}
	cache, err := loadCache()
	if err != nil {
		// File-not-exist is a normal "no cache yet", not an error.
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if cache == nil || cache.LatestVersion == "" {
		return nil, nil
	}
	info := &UpdateInfo{CurrentVersion: currentVersion}
	applyCacheToInfo(info, cache, currentVersion)
	return info, nil
}

// ShouldNudge decides whether the startup nudge should render. Returns
// true only when there is a real update available AND the user is more
// than NudgeThreshold releases behind AND AGENTDECK_SKIP_UPDATE_CHECK is
// not set. Nil info is safe — returns false.
func ShouldNudge(info *UpdateInfo) bool {
	if info == nil || !info.Available {
		return false
	}
	if isUpdateCheckSkipped() {
		return false
	}
	return info.ReleasesBehind > NudgeThreshold
}

// fetchLatestRelease fetches the latest release from GitHub
func fetchLatestRelease() (*Release, error) {
	release, _, _, err := fetchLatestReleaseConditional("")
	return release, err
}

// fetchLatestReleaseConditional fetches the latest release from GitHub,
// sending If-None-Match: etag when etag is non-empty. notModified is true
// on a 304 (release is unchanged; release is nil), in which case the caller
// should keep using its cached copy. newETag is the response's ETag, to
// remember for the next call regardless of whether it was a 200 or a 304.
func fetchLatestReleaseConditional(etag string) (release *Release, newETag string, notModified bool, err error) {
	done := optiming.StartResult("update.check")
	defer func() { done(err != nil) }()
	url := fmt.Sprintf("%s/repos/%s/releases/latest", apiBaseURL, GitHubRepo)

	resp, authed, err := githubAPIGetConditional(url, etag)
	if err != nil {
		if _, ok := AsRateLimit(err); ok {
			return nil, "", false, err
		}
		return nil, "", false, fmt.Errorf("failed to fetch release: %w", err)
	}
	defer resp.Body.Close()
	newETag = resp.Header.Get("ETag")

	if resp.StatusCode == http.StatusNotModified {
		return nil, newETag, true, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, newETag, false, statusError(resp.StatusCode, authed)
	}

	var r Release
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&r); err != nil {
		return nil, newETag, false, fmt.Errorf("failed to parse release: %w", err)
	}

	return &r, newETag, false, nil
}

// getAssetURL returns the download URL for the current platform
func getAssetURL(release *Release) string {
	return GetAssetURLForPlatform(release, runtime.GOOS, runtime.GOARCH)
}

// GetAssetURLForPlatform returns the download URL for a specific OS/arch combination.
func GetAssetURLForPlatform(release *Release, goos, goarch string) string {
	// Construct expected asset name: agent-deck_X.Y.Z_os_arch.tar.gz
	version := strings.TrimPrefix(release.TagName, "v")
	expectedName := fmt.Sprintf("agent-deck_%s_%s_%s.tar.gz", version, goos, goarch)

	for _, asset := range release.Assets {
		if asset.Name == expectedName {
			return asset.BrowserDownloadURL
		}
	}

	return ""
}

// FetchLatestRelease fetches the latest release from GitHub (exported for remote update).
// When non-API web discovery is available, resolves via releases/latest redirect
// and checksums.txt first so anonymous REST API rate limits do not block updates.
func FetchLatestRelease() (*Release, error) {
	if webDiscoveryEnabled() {
		if tag, err := fetchLatestTagViaRedirect(); err == nil {
			if rel, err := fetchReleaseFromWebChecksums(tag); err == nil && HasPlatformAsset(rel, runtime.GOOS, runtime.GOARCH) {
				return rel, nil
			}
		}
	}
	return fetchLatestRelease()
}

// NormalizeReleaseTag ensures a version string is prefixed with "v" so it matches
// GitHub release tags (e.g., "1.7.4" -> "v1.7.4", "v1.7.4" -> "v1.7.4").
func NormalizeReleaseTag(version string) string {
	trimmed := strings.TrimLeft(strings.TrimSpace(version), "vV")
	if trimmed == "" {
		return ""
	}
	return "v" + trimmed
}

// FetchReleaseByTag fetches a specific release from GitHub by its tag.
// The tag may be supplied with or without the leading "v".
// When non-API web discovery is available, resolves via checksums.txt first
// so installs still succeed when the GitHub REST API is rate-limited (403).
func FetchReleaseByTag(tag string) (*Release, error) {
	normalized := NormalizeReleaseTag(tag)
	if normalized == "" {
		return nil, fmt.Errorf("empty release tag")
	}
	if !isValidReleaseTag(normalized) {
		return nil, fmt.Errorf("invalid release tag %q", tag)
	}

	if webDiscoveryEnabled() {
		if rel, err := fetchReleaseFromWebChecksums(normalized); err == nil {
			return rel, nil
		}
	}

	reqURL := fmt.Sprintf("%s/repos/%s/releases/tags/%s", apiBaseURL, GitHubRepo, url.PathEscape(normalized))

	resp, authed, err := githubAPIGet(reqURL)
	if err != nil {
		if rl, ok := AsRateLimit(err); ok {
			rl.What = "release " + normalized
			return nil, rl
		}
		return nil, fmt.Errorf("failed to fetch release %s: %w", normalized, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("release %s not found on GitHub", normalized)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetching release %s: %w", normalized, statusError(resp.StatusCode, authed))
	}

	var release Release
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&release); err != nil {
		return nil, fmt.Errorf("failed to parse release %s: %w", normalized, err)
	}

	if NormalizeReleaseTag(release.TagName) != normalized {
		return nil, errors.New("unexpected release tag")
	}
	return &release, nil
}

// CompareVersions compares two semantic versions
// Returns: -1 if v1 < v2, 0 if v1 == v2, 1 if v1 > v2
//
// A pre-release ("1.16.4-switch-preview.abc") sorts BELOW its release
// ("1.16.4"), as semver orders them: a preview controller is older than the
// release it previews, so it never judges a remote on that release as
// behind, and it never keeps a remote from moving to it (#2164). Two
// pre-releases of the same core compare by their suffix.
func CompareVersions(v1, v2 string) int {
	// Remove 'v' prefix if present
	v1 = strings.TrimPrefix(v1, "v")
	v2 = strings.TrimPrefix(v2, "v")

	core1, pre1 := splitPreRelease(v1)
	core2, pre2 := splitPreRelease(v2)

	parts1 := strings.Split(core1, ".")
	parts2 := strings.Split(core2, ".")

	// Pad with zeros
	for len(parts1) < 3 {
		parts1 = append(parts1, "0")
	}
	for len(parts2) < 3 {
		parts2 = append(parts2, "0")
	}

	for i := 0; i < 3; i++ {
		var n1, n2 int
		_, _ = fmt.Sscanf(parts1[i], "%d", &n1)
		_, _ = fmt.Sscanf(parts2[i], "%d", &n2)

		if n1 < n2 {
			return -1
		}
		if n1 > n2 {
			return 1
		}
	}

	switch {
	case pre1 == pre2:
		return 0
	case pre1 == "":
		return 1 // release > pre-release of the same core
	case pre2 == "":
		return -1
	}
	return comparePreRelease(pre1, pre2)
}

// splitPreRelease separates "1.2.3-rc.1+build" into its numeric core "1.2.3"
// and pre-release tag "rc.1". Build metadata after "+" is ignored either way.
func splitPreRelease(v string) (core, pre string) {
	v, _, _ = strings.Cut(v, "+")
	core, pre, _ = strings.Cut(v, "-")
	return core, pre
}

// ReleaseSupersedes reports whether installing release over current is an
// upgrade. It is CompareVersions(release, current) > 0, plus one case
// precedence alone misses: a local build ("1.16.29+local.20261018.abc") is
// replaced by the published release of the same version (#2710).
// CompareVersions ignores build metadata, so on its own it calls the two
// equal and the local build would never be offered its own release. Other
// build metadata, and a release tag that itself carries "+", stay equal.
func ReleaseSupersedes(release, current string) bool {
	switch CompareVersions(release, current) {
	case 1:
		return true
	case 0:
		return IsLocalBuild(current) && !strings.Contains(release, "+")
	}
	return false
}

// IsLocalBuild reports whether v carries the "+local" build metadata that
// tools/dist-local stamps on unpublished builds.
func IsLocalBuild(v string) bool {
	_, build, ok := strings.Cut(strings.TrimSpace(v), "+")
	return ok && (build == "local" || strings.HasPrefix(build, "local."))
}

// comparePreRelease orders two pre-release tags the way semver 2.0 §11
// does: dot-separated identifiers compared left to right, numeric ones as
// numbers (so rc.2 < rc.10), numeric below alphanumeric, and a tag that is
// a prefix of the other sorts first (rc.1 < rc.1.1).
func comparePreRelease(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) && i < len(bs); i++ {
		aNum, bNum := isNumericIdentifier(as[i]), isNumericIdentifier(bs[i])
		switch {
		case aNum && bNum:
			if c := compareNumericIdentifiers(as[i], bs[i]); c != 0 {
				return c
			}
		case aNum:
			return -1
		case bNum:
			return 1
		default:
			if c := strings.Compare(as[i], bs[i]); c != 0 {
				return c
			}
		}
	}
	switch {
	case len(as) < len(bs):
		return -1
	case len(as) > len(bs):
		return 1
	}
	return 0
}

// isNumericIdentifier reports whether id is one or more ASCII digits.
func isNumericIdentifier(id string) bool {
	if id == "" {
		return false
	}
	for _, c := range id {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// compareNumericIdentifiers orders two digit strings by value without
// converting them: leading zeros dropped, then longer is larger, then
// lexical. No integer width is involved, so an identifier past int64
// (a build counter, a timestamp) still sorts correctly.
func compareNumericIdentifiers(a, b string) int {
	a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
	switch {
	case len(a) < len(b):
		return -1
	case len(a) > len(b):
		return 1
	}
	return strings.Compare(a, b)
}

// applyCacheToInfo fills info from a cached (or just-confirmed-unchanged)
// release: used both when the cache is still fresh and when a conditional
// poll comes back 304 Not Modified. The cached ReleasesBehind is only used
// when the cache was written by this same version: after an upgrade it still
// counts how far the old binary was behind, so it is left at 0 (unknown).
func applyCacheToInfo(info *UpdateInfo, cache *UpdateCache, currentVersion string) {
	info.LatestVersion = cache.LatestVersion
	info.DownloadURL = cache.DownloadURL
	info.ReleaseURL = cache.ReleaseURL
	info.ReleasesBehind = 0
	if cacheWrittenBy(cache, currentVersion) {
		info.ReleasesBehind = cache.ReleasesBehind
	}
	info.Available = ReleaseSupersedes(cache.LatestVersion, currentVersion)
}

// A reset never suppresses web discovery. Once it expires, the first
// check must also refresh any missing API details, even for a recent tag.
func cacheIsFresh(cache *UpdateCache, now time.Time) bool {
	return cache.RecheckAt.IsZero() && now.Sub(cache.CheckedAt) < cacheFreshFor(checkInterval)
}

// maxRecheckHold caps how far ahead RecheckAt is set.
const maxRecheckHold = time.Hour

// recheckAtFor is the RecheckAt a rate-limit refusal sets: GitHub's reset
// plus slack, a minute ahead when GitHub gave none, and never more than
// maxRecheckHold ahead (the primary limit resets within the hour; a later
// time comes from a clock behind GitHub's or a bogus header).
func recheckAtFor(rl *RateLimitError) time.Time {
	if rl.held {
		return rl.ResetAt
	}
	now := timeNow()
	at := rl.ResetAt
	if at.IsZero() || !at.After(now) {
		at = now.Add(time.Minute)
	}
	at = at.Add(rateLimitResetSlack)
	if limit := now.Add(maxRecheckHold); at.After(limit) {
		at = limit
	}
	return at
}

// listRecheckAt is the RecheckAt for a cache saved after the /releases
// listing failed: the listing's rate-limit reset, so the next check after
// it polls again to recount ReleasesBehind and redo the publish-window
// fallback, or zero when the listing did not fail for the rate limit.
func listRecheckAt(listErr error) time.Time {
	if rl, ok := AsRateLimit(listErr); ok {
		return recheckAtFor(rl)
	}
	return time.Time{}
}

// rateLimitPending reports whether cache carries a rate-limit reset that
// has not come yet.
func rateLimitPending(cache *UpdateCache, now time.Time) bool {
	return !cache.RecheckAt.IsZero() && now.Before(cache.RecheckAt)
}

// Merge every REST refusal into the latest cache under the write lock.
// Even a web answer saved during this request must retain the API hold.
func recordRateLimitReset(at time.Time) {
	unlock := lockCacheWrites()
	defer unlock()
	cache, err := loadCache()
	if err != nil {
		cache = &UpdateCache{}
	}
	if at.After(cache.RecheckAt) {
		cache.RecheckAt = at
		_ = saveCacheLocked(cache)
	}
}

// cacheWrittenBy reports whether cache was last written by currentVersion.
func cacheWrittenBy(cache *UpdateCache, currentVersion string) bool {
	return strings.TrimPrefix(cache.CurrentVersion, "v") == strings.TrimPrefix(currentVersion, "v")
}

// A tag is enough to report the version, but cannot authorize an install.
func webTagOnly(current, tag string) *UpdateInfo {
	latest := strings.TrimPrefix(tag, "v")
	info := &UpdateInfo{CurrentVersion: current, LatestVersion: latest, ReleaseURL: webReleaseURL(tag)}
	if ReleaseSupersedes(latest, current) {
		info.PublishingVersion = latest
	}
	return info
}

// CheckForUpdate checks if a new version is available
// Uses cache to avoid hitting GitHub API too frequently
func CheckForUpdate(currentVersion string, forceCheck bool) (*UpdateInfo, error) {
	info := &UpdateInfo{
		Available:      false,
		CurrentVersion: currentVersion,
	}

	// Env kill switch — never hits the network, never reads cache.
	if isUpdateCheckSkipped() {
		return info, nil
	}

	cache, cacheErr := loadCache()
	haveCache := cacheErr == nil
	// REST reset time and web freshness are independent. Even a forced
	// check may only use the web while the API is on hold.
	if !forceCheck && haveCache && cacheIsFresh(cache, timeNow()) && cacheWrittenBy(cache, currentVersion) {
		applyCacheToInfo(info, cache, currentVersion)
		return info, nil
	}
	var webRes webDiscoveryResult
	if webDiscoveryEnabled() {
		webRes = checkForUpdateViaWeb(currentVersion, cache, haveCache)
		if webRes.info != nil {
			return webRes.info, nil
		}
	}
	if haveCache && rateLimitPending(cache, timeNow()) {
		if webRes.tag != "" {
			return webTagOnly(currentVersion, webRes.tag), nil
		}
		applyCacheToInfo(info, cache, currentVersion)
		if forceCheck && cache.LatestVersion == "" {
			return info, &RateLimitError{Status: http.StatusForbidden, ResetAt: cache.RecheckAt, held: true}
		}
		return info, nil
	}

	// Poll GitHub, conditionally: an unchanged release (304) does not spend
	// the rate limit, so the near-event-driven interval (default 90s) stays
	// cheap between releases (#update-pull-nudge).
	// A cached answer marked incomplete (RecheckAt: the last poll or its
	// listing was refused) is fetched in full, not revalidated: a 304 would
	// keep it without redoing the listing and the publish-window fallback.
	etag := ""
	if haveCache && cache.RecheckAt.IsZero() {
		etag = cache.ETag
	}
	release, newETag, notModified, err := fetchLatestReleaseConditional(etag)
	if err != nil {
		// If non-API redirect discovery already identified the latest tag
		// (e.g. checksums.txt was missing or mid-publish) and the REST API
		// fallback failed (403), degrade cleanly to the discovered version
		// rather than failing version discovery outright (#3729).
		if webRes.tag != "" {
			return webTagOnly(currentVersion, webRes.tag), nil
		}
		return info, err
	}
	if notModified {
		if !haveCache {
			// A 304 with no cache to fall back on cannot happen against a
			// real server (there is nothing to compare against without
			// sending an ETag), but stay defensive rather than panic on a
			// nil cache.
			return info, fmt.Errorf("GitHub reported no change but no cached release is on disk")
		}
		applyCacheToInfo(info, cache, currentVersion)
		refreshed := *cache
		var recountErr error
		// Recount when this binary is not the one that counted, or when the
		// last answer was incomplete (RecheckAt set: a refused poll or a
		// refused listing).
		recount := !cacheWrittenBy(cache, currentVersion) || !cache.RecheckAt.IsZero()
		if recount {
			// The release is unchanged but the count is not this binary's
			// or is missing; recount (0 on failure, like the 200 path).
			info.ReleasesBehind = 0
			listETag := ""
			if len(cache.RecentTags) > 0 {
				listETag = cache.ReleasesETag
			}
			recent, newListETag, listNotModified, recentErr := fetchRecentReleasesConditional(recentReleasesLimit, listETag)
			recountErr = recentErr
			switch {
			case recentErr != nil:
			case listNotModified:
				info.ReleasesBehind = countTagsBehind(currentVersion, cache.RecentTags)
			default:
				info.ReleasesBehind = CountReleasesBehind(currentVersion, recent)
				refreshed.RecentTags = releaseTags(recent)
			}
			if recentErr == nil && newListETag != "" {
				refreshed.ReleasesETag = newListETag
			}
			refreshed.ReleasesBehind = info.ReleasesBehind
		}
		refreshed.RecheckAt = time.Time{}
		if recount {
			refreshed.RecheckAt = listRecheckAt(recountErr)
		}
		refreshed.CheckedAt = time.Now()
		refreshed.CurrentVersion = currentVersion
		if newETag != "" {
			refreshed.ETag = newETag
		}
		_ = saveCache(&refreshed) // renew freshness; ignore save errors
		return info, nil
	}

	// Count how many releases the user is behind. A failure here is
	// non-fatal — we fall back to 0 behind (no nudge) but still report
	// Available so the standard banner renders. The same listing backs the
	// publish-window fallback below.
	releasesBehind := 0
	recent, listETag, _, recentErr := fetchRecentReleasesConditional(recentReleasesLimit, "")
	if recentErr == nil {
		releasesBehind = CountReleasesBehind(currentVersion, recent)
	}

	// Publish-window tolerance (#1759): GitHub reports the new tag as latest
	// before its assets finish uploading. Offering that release would hand every
	// downstream path an empty DownloadURL and a "no release binary available"
	// error, so instead fall back to the newest release we can actually install
	// and remember which version is still publishing.
	//
	// The fallback is only taken when a usable older release actually exists.
	// If nothing in the listing is installable we leave the result exactly as it
	// was before this change: that is not a publish window but an unsupported
	// platform (no goreleaser target for this GOOS/GOARCH), and flagging it on
	// every check would suppress caching forever and burn the anonymous API
	// rate limit.
	publishingVersion := ""
	if recentErr == nil && !HasPlatformAsset(release, runtime.GOOS, runtime.GOARCH) {
		if installable, _, selErr := SelectInstallableRelease(recent, runtime.GOOS, runtime.GOARCH); selErr == nil {
			publishingVersion = strings.TrimPrefix(release.TagName, "v")
			release = installable
		}
	}

	if webRes.tag != "" && !HasPlatformAsset(release, runtime.GOOS, runtime.GOARCH) {
		return webTagOnly(currentVersion, webRes.tag), nil
	}
	latestVersion := strings.TrimPrefix(release.TagName, "v")
	downloadURL := getAssetURL(release)

	info.LatestVersion = latestVersion
	info.DownloadURL = downloadURL
	info.ReleaseURL = release.HTMLURL
	info.ReleasesBehind = releasesBehind
	info.PublishingVersion = publishingVersion
	info.Available = ReleaseSupersedes(latestVersion, currentVersion)

	// Don't persist a mid-publish answer. Caching it would pin the user to the
	// older release for a full checkInterval (an hour by default) after the real
	// release finished publishing minutes later; re-checking on the next
	// invocation costs one API call and self-heals as soon as the assets land.
	if publishingVersion != "" {
		return info, nil
	}

	// Update cache
	cache = &UpdateCache{
		CheckedAt:      time.Now(),
		LatestVersion:  latestVersion,
		CurrentVersion: currentVersion,
		DownloadURL:    downloadURL,
		ReleaseURL:     release.HTMLURL,
		ReleasesBehind: releasesBehind,
		ETag:           newETag,
	}
	if recentErr == nil {
		cache.ReleasesETag = listETag
		cache.RecentTags = releaseTags(recent)
	}
	cache.RecheckAt = listRecheckAt(recentErr)
	_ = saveCache(cache) // Ignore cache save errors

	return info, nil
}

// PerformVerifiedUpdate downloads, verifies, extracts, and installs a release
// binary for the requested platform. It fails closed: checksum download,
// missing-entry, or hash mismatch errors occur before the installed binary is
// touched. When it replaces the binary it records the path and time on rec
// (nil records nothing), so the caller can log the flip it made.
func PerformVerifiedUpdate(release *Release, goos, goarch string, rec *FlipRecorder) error {
	return performVerifiedUpdate(release, goos, goarch, rec, installSelfUpdateBinary)
}

// ErrAlreadyInstalled means another installer has already installed this
// release or a newer one. No replacement or post-install work is needed.
var ErrAlreadyInstalled = errors.New("release already installed")

// PerformVerifiedUnattendedUpdate revalidates the target after download.
// Manual requests through PerformVerifiedUpdate may explicitly downgrade.
func PerformVerifiedUnattendedUpdate(release *Release, goos, goarch string, rec *FlipRecorder) error {
	return performVerifiedUpdate(release, goos, goarch, rec, func(path string, data []byte, rec *FlipRecorder) error {
		return installBinaryUnderLock(path, data, rec, release.TagName)
	})
}

func performVerifiedUpdate(release *Release, goos, goarch string, rec *FlipRecorder, install func(string, []byte, *FlipRecorder) error) (err error) {
	done := optiming.StartResult("update.install")
	defer func() { done(err != nil && !errors.Is(err, ErrAlreadyInstalled)) }()
	execPath, upgradeCmd, managed, err := detectHomebrewManagedInstall()
	if err != nil {
		return fmt.Errorf("failed to detect install type: %w", err)
	}
	if managed {
		return fmt.Errorf("homebrew-managed install detected at %s; use `%s`", execPath, upgradeCmd)
	}

	fmt.Printf("Downloading and verifying %s/%s release binary...\n", goos, goarch)
	binaryData, err := DownloadVerifiedBinaryContext(context.Background(), release, goos, goarch, terminalProgress())
	if err != nil {
		return fmt.Errorf("download/verify failed: %w", err)
	}

	return install(execPath, binaryData, rec)
}

// InstallPathNotWritableError says the running user cannot replace the
// binary at Path: a root-owned /usr/local/bin/agent-deck, typically. It is
// returned instead of a bare EACCES so the self-update, the controller-driven
// remote deploy and the unattended sweep all report the same remedy (#2164).
type InstallPathNotWritableError struct {
	Path string
	User string
}

func (e *InstallPathNotWritableError) Error() string {
	return fmt.Sprintf("install path %s is not writable by %s; move the binary to ~/.local/bin and leave a symlink at %s, or run the update with sudo",
		e.Path, e.User, e.Path)
}

// currentUserName names the user for InstallPathNotWritableError.
func currentUserName() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	if name := os.Getenv("USER"); name != "" {
		return name
	}
	return fmt.Sprintf("uid %d", os.Getuid())
}

func installSelfUpdateBinary(execPath string, binaryData []byte, rec *FlipRecorder) error {
	return installBinaryUnderLock(execPath, binaryData, rec, "")
}

func installBinaryUnderLock(execPath string, binaryData []byte, rec *FlipRecorder, unattendedTag string) (err error) {
	unlock, err := acquireInstallLock(execPath)
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return &InstallPathNotWritableError{Path: execPath, User: currentUserName()}
		}
		return err
	}
	defer func() {
		if cerr := unlock(); cerr != nil {
			err = errors.Join(err, fmt.Errorf("failed to close install lock: %w", cerr))
		}
	}()

	// Different cache directories can point to the same executable.
	// Keep the final probe and rename under the same directory lock.
	if unattendedTag != "" {
		installed, err := ProbeBinaryVersion(execPath)
		if err != nil {
			return fmt.Errorf("checking installed version under install lock: %w", err)
		}
		if !ReleaseSupersedes(unattendedTag, installed) {
			return ErrAlreadyInstalled
		}
	}

	// Stage the new binary under a name unique to this process, then rename
	// it over the target. rename(2) replaces atomically, so the binary is
	// never missing and never half written.
	tmp, err := os.CreateTemp(filepath.Dir(execPath), filepath.Base(execPath)+".new-*")
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return &InstallPathNotWritableError{Path: execPath, User: currentUserName()}
		}
		return fmt.Errorf("failed to write new binary: %w", err)
	}
	newBinaryPath := tmp.Name()
	_, werr := tmp.Write(binaryData)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(newBinaryPath, 0o755)
	}
	if werr != nil {
		os.Remove(newBinaryPath)
		return fmt.Errorf("failed to write new binary: %w", werr)
	}

	if err := os.Rename(newBinaryPath, execPath); err != nil {
		os.Remove(newBinaryPath)
		if errors.Is(err, fs.ErrPermission) {
			return &InstallPathNotWritableError{Path: execPath, User: currentUserName()}
		}
		return fmt.Errorf("failed to install new binary: %w", err)
	}
	rec.Record(execPath, time.Now())

	// Invalidate update cache so the banner dismisses in any running TUI
	InvalidateCache()

	fmt.Println("✓ Update complete!")
	return nil
}

// InvalidateCache clears the cached version so the next check
// fetches fresh data from GitHub. This should be called after a
// successful update to prevent stale "update available" banners, and when
// a release nudge arrives so the daemon's next tick does not keep serving
// a stale cached version.
func InvalidateCache() {
	unlock := lockCacheWrites()
	defer unlock()
	cacheDir, err := getCacheDir()
	if err != nil {
		return
	}
	if cache, err := loadCache(); err == nil && rateLimitPending(cache, timeNow()) {
		_ = saveCacheLocked(&UpdateCache{RecheckAt: cache.RecheckAt})
		return
	}
	cachePath := filepath.Join(cacheDir, CacheFileName)
	os.Remove(cachePath)
}

// HomebrewUpgradeHint returns the recommended Homebrew upgrade command when the
// binary path points into a known Homebrew Cellar location.
func HomebrewUpgradeHint(execPath string) (string, bool) {
	clean := filepath.Clean(execPath)
	// Homebrew-managed binaries resolve to Cellar paths. Self-overwriting these
	// can leave installs in a bad state; prefer brew-managed upgrades.
	knownCellars := []string{
		"/opt/homebrew/Cellar/agent-deck/",
		"/usr/local/Cellar/agent-deck/",
		"/home/linuxbrew/.linuxbrew/Cellar/agent-deck/",
	}
	for _, prefix := range knownCellars {
		if strings.HasPrefix(clean, prefix) {
			return "brew upgrade asheshgoplani/tap/agent-deck", true
		}
	}
	return "", false
}

// DetectHomebrewManagedInstall resolves the current executable path and reports
// whether it is managed by Homebrew.
func DetectHomebrewManagedInstall() (execPath string, upgradeCmd string, managed bool, err error) {
	execPath, err = os.Executable()
	if err != nil {
		return "", "", false, err
	}
	resolved, err := filepath.EvalSymlinks(execPath)
	if err != nil {
		// A concurrent install may have renamed the running binary to
		// <path>.old and removed it; the install target is <path>.
		base, ok := strings.CutSuffix(execPath, ".old")
		if !ok {
			return "", "", false, err
		}
		resolved, err = filepath.EvalSymlinks(base)
		if err != nil {
			return "", "", false, err
		}
	}
	execPath = resolved
	upgradeCmd, managed = HomebrewUpgradeHint(execPath)
	return execPath, upgradeCmd, managed, nil
}

// ChangelogEntry represents a single version's changelog
type ChangelogEntry struct {
	Version string
	Date    string
	Content string
}

// ChangelogEnv overrides where the changelog is read from: an http(s) URL
// or a local file path. Unset means the CHANGELOG.md on GitHub main.
const ChangelogEnv = "AGENTDECK_CHANGELOG_URL"

// FetchChangelog fetches the CHANGELOG.md from GitHub, or from the URL or
// file ChangelogEnv names.
func FetchChangelog() (string, error) {
	url := fmt.Sprintf("https://raw.githubusercontent.com/%s/main/CHANGELOG.md", GitHubRepo)
	if src := strings.TrimSpace(os.Getenv(ChangelogEnv)); src != "" {
		if !strings.HasPrefix(src, "http://") && !strings.HasPrefix(src, "https://") {
			data, err := os.ReadFile(strings.TrimPrefix(src, "file://")) // #nosec G304 -- operator-set override
			if err != nil {
				return "", fmt.Errorf("failed to read changelog: %w", err)
			}
			return string(data), nil
		}
		url = src
	}

	client := &http.Client{Timeout: 10 * time.Second}
	// #nosec G704 -- url is the fixed GitHub CHANGELOG URL, or the
	// AGENTDECK_CHANGELOG_URL the operator set (tests, the sandbox simulation).
	resp, err := client.Get(url)
	if err != nil {
		return "", fmt.Errorf("failed to fetch changelog: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("failed to fetch changelog: status %d", resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20)) // 1 MB max
	if err != nil {
		return "", fmt.Errorf("failed to read changelog: %w", err)
	}

	return string(data), nil
}

// ParseChangelog parses CHANGELOG.md and returns entries for versions
func ParseChangelog(content string) []ChangelogEntry {
	var entries []ChangelogEntry
	lines := strings.Split(content, "\n")

	var currentEntry *ChangelogEntry
	var contentBuilder strings.Builder

	for _, line := range lines {
		// Match version headers: ## [0.6.1] - 2025-12-24
		if strings.HasPrefix(line, "## [") {
			// Save previous entry
			if currentEntry != nil {
				currentEntry.Content = strings.TrimSpace(contentBuilder.String())
				entries = append(entries, *currentEntry)
			}

			// Parse new entry
			// Extract version and date from "## [0.6.1] - 2025-12-24"
			rest := strings.TrimPrefix(line, "## [")
			parts := strings.SplitN(rest, "]", 2)
			if len(parts) >= 1 {
				version := parts[0]
				date := ""
				if len(parts) >= 2 && strings.Contains(parts[1], " - ") {
					dateParts := strings.SplitN(parts[1], " - ", 2)
					if len(dateParts) >= 2 {
						date = strings.TrimSpace(dateParts[1])
					}
				}
				currentEntry = &ChangelogEntry{
					Version: version,
					Date:    date,
				}
				contentBuilder.Reset()
			}
		} else if currentEntry != nil {
			contentBuilder.WriteString(line)
			contentBuilder.WriteString("\n")
		}
	}

	// Save last entry
	if currentEntry != nil {
		currentEntry.Content = strings.TrimSpace(contentBuilder.String())
		entries = append(entries, *currentEntry)
	}

	return entries
}

// GetChangesBetweenVersions returns changelog entries between two versions (exclusive of current, inclusive of latest)
func GetChangesBetweenVersions(entries []ChangelogEntry, currentVersion, latestVersion string) []ChangelogEntry {
	var result []ChangelogEntry

	currentVersion = strings.TrimPrefix(currentVersion, "v")
	latestVersion = strings.TrimPrefix(latestVersion, "v")

	for _, entry := range entries {
		entryVersion := strings.TrimPrefix(entry.Version, "v")

		// Include if version is greater than current and less than or equal to latest
		if CompareVersions(entryVersion, currentVersion) > 0 &&
			CompareVersions(entryVersion, latestVersion) <= 0 {
			result = append(result, entry)
		}
	}

	return result
}

// FormatChangelogForDisplay formats changelog entries for terminal display
func FormatChangelogForDisplay(entries []ChangelogEntry) string {
	if len(entries) == 0 {
		return ""
	}

	var sb strings.Builder
	sb.WriteString("\n━━━ What's New ━━━\n")

	for _, entry := range entries {
		header := fmt.Sprintf("\n📦 v%s", entry.Version)
		if entry.Date != "" {
			header += fmt.Sprintf(" (%s)", entry.Date)
		}
		sb.WriteString(header)
		sb.WriteString("\n")

		// Process content - indent and clean up
		lines := strings.Split(entry.Content, "\n")
		for _, line := range lines {
			if strings.TrimSpace(line) == "" {
				continue
			}
			// Skip section headers that are just category names, but keep content
			if strings.HasPrefix(line, "### ") {
				section := strings.TrimPrefix(line, "### ")
				sb.WriteString(fmt.Sprintf("\n  [%s]\n", section))
			} else {
				// Bullets, nested content and plain text paragraphs are all
				// kept, indented one level.
				sb.WriteString(fmt.Sprintf("  %s\n", line))
			}
		}
	}

	sb.WriteString("\n━━━━━━━━━━━━━━━━━━\n")
	return sb.String()
}

// extractBinaryFromTarGzBytes extracts the agent-deck binary from an in-memory
// .tar.gz, used by the verified-download path so the archive bytes can be
// SHA-256'd before extraction (#1206).
func extractBinaryFromTarGzBytes(data []byte) ([]byte, error) {
	return extractBinaryFromTarGzReader(bytes.NewReader(data))
}

// extractBinaryFromTarGzReader extracts the agent-deck binary from a gzipped
// tar stream.
func extractBinaryFromTarGzReader(r io.Reader) ([]byte, error) {
	gzr, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	defer gzr.Close()

	tr := tar.NewReader(gzr)

	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}

		// Look for the agent-deck binary (may be at root or nested in a directory)
		if header.Typeflag == tar.TypeReg && filepath.Base(header.Name) == "agent-deck" {
			if header.Size > archiveTuning.MaxBytes {
				return nil, &SizeLimitError{Limit: archiveTuning.MaxBytes, Declared: header.Size}
			}
			data, err := io.ReadAll(tr)
			if err != nil {
				return nil, err
			}
			return data, nil
		}
	}

	return nil, fmt.Errorf("agent-deck binary not found in archive")
}

// UpdateBridgePy refreshes the installed bridge.py from the embedded runtime template.
// This keeps bridge behavior in sync with the currently running binary.
func UpdateBridgePy() error {
	// Resolve the conductor dir via the injected resolver so the existence
	// guard, the .backup, and the refresh all target the [conductor].dir
	// override when set. Fall back to the default XDG/legacy path only for
	// non-CLI callers that never injected a resolver.
	var conductorDir string
	var err error
	if conductorDirResolver != nil {
		conductorDir, err = conductorDirResolver()
	} else {
		conductorDir, err = agentpaths.EffectiveDataPath("conductor", "conductor")
	}
	if err != nil {
		return fmt.Errorf("failed to resolve conductor directory: %w", err)
	}
	bridgePath := filepath.Join(conductorDir, "bridge.py")

	// Check if conductor directory exists
	if _, err := os.Stat(conductorDir); os.IsNotExist(err) {
		// Conductor not installed, skip update
		return nil
	}

	// No-op guard MUST run before any side effect (Blocker 3 fix).
	//
	// The installer is injected by the CLI layer (initUpdateSettings) to keep
	// this package independent of internal/session. Non-CLI callers (watchers,
	// library consumers) won't have injected it. Rather than hard-failing and
	// aborting the surrounding update flow, gracefully no-op with a clear log.
	// This early return guarantees the advertised contract: when there is no
	// installer, the existing bridge.py AND its .backup are left untouched (we
	// neither print "Updating", nor read, nor overwrite bridge.py.backup).
	if bridgeScriptInstaller == nil {
		fmt.Println("⚠ bridge.py installer not configured (non-CLI caller); skipping bridge.py refresh.")
		return nil
	}

	fmt.Println("Updating bridge.py...")
	// Backup existing bridge.py if present
	if _, err := os.Stat(bridgePath); err == nil {
		content, readErr := os.ReadFile(bridgePath)
		if readErr != nil {
			return fmt.Errorf("failed to read existing bridge.py: %w", readErr)
		}
		backupPath := bridgePath + ".backup"
		if err := os.WriteFile(backupPath, content, 0644); err != nil {
			return fmt.Errorf("failed to backup bridge.py: %w", err)
		}
	}

	// Install latest bridge template from embedded runtime.
	if err := bridgeScriptInstaller(); err != nil {
		return fmt.Errorf("failed to install bridge.py: %w", err)
	}

	fmt.Println("✓ bridge.py updated!")
	return nil
}
