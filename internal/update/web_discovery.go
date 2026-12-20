package update

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"sort"
	"strings"
	"time"
)

// Non-API version discovery and release resolution (#3729).
//
// The GitHub REST API enforces a 60/hour anonymous rate limit per IP. On a
// shared host without GITHUB_TOKEN or a logged-in gh CLI, multiple processes
// exhaust that budget and miss release nudges.
//
// GitHub's web endpoints do not count against the REST API budget:
//   - GET https://github.com/<repo>/releases/latest -> 302 Location: .../releases/tag/vX.Y.Z
//   - GET https://github.com/<repo>/releases/download/vX.Y.Z/checksums.txt
//
// We resolve the latest tag via the redirect first and build the release asset
// list from checksums.txt (which goreleaser publishes with every release and
// which DownloadVerifiedBinaryContext verifies every archive against). The
// REST API is only consulted for optional details (ReleasesBehind) or as a
// fallback (e.g., mid-publish window before checksums.txt lands).

const (
	defaultAPIBaseURL    = "https://api.github.com"
	defaultWebBaseURL    = "https://github.com"
	webBaseURLEnv        = "AGENTDECK_GITHUB_WEB_BASE_URL"
	maxReleaseTagLen     = 64
	maxReleaseAssetLen   = 128
	maxWebChecksumsBytes = 1 << 20
	webDiscoveryTimeout  = 10 * time.Second
	releaseTagAlphabet   = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz.-_"
)

var errWebChecksumsNotFound = errors.New("release checksums.txt not found")

// effectiveWebBaseURL returns the base URL for non-API GitHub web discovery.
// In production (default apiBaseURL) it returns https://github.com. When a
// test or sandbox overrides apiBaseURL without setting AGENTDECK_GITHUB_WEB_BASE_URL,
// it returns "" so fake-API tests stay isolated from live github.com.
func effectiveWebBaseURL() string {
	if v := strings.TrimSpace(os.Getenv(webBaseURLEnv)); v != "" {
		return strings.TrimRight(v, "/")
	}
	if strings.TrimRight(apiBaseURL, "/") == defaultAPIBaseURL {
		return defaultWebBaseURL
	}
	return ""
}

// isValidReleaseTag strictly validates a release tag extracted from a redirect
// or supplied to web URL construction. It accepts semver tags like "v1.17.0"
// or "v1.17.0-rc.1" and rejects path traversal, query/fragment injection,
// whitespace, and unexpected characters.
func isValidReleaseTag(tag string) bool {
	if len(tag) < 4 || len(tag) > maxReleaseTagLen {
		return false
	}
	if tag[0] != 'v' || tag[1] < '0' || tag[1] > '9' {
		return false
	}
	if strings.Contains(tag, "..") {
		return false
	}
	for i := 0; i < len(tag); i++ {
		c := tag[i]
		isDigit := c >= '0' && c <= '9'
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		if !isDigit && !isAlpha && c != '.' && c != '-' && c != '_' {
			return false
		}
	}
	last := tag[len(tag)-1]
	if last == '.' || last == '-' {
		return false
	}
	core, pre, hasPre := strings.Cut(tag[1:], "-")
	parts := strings.Split(core, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return false
	}
	for _, p := range parts {
		if !isNumericIdentifier(p) {
			return false
		}
	}
	if hasPre && pre == "" {
		return false
	}
	return true
}

// canonicalizeReleaseTag validates tag with isValidReleaseTag and returns an
// untainted copy reconstructed solely from releaseTagAlphabet.
func canonicalizeReleaseTag(tag string) (string, bool) {
	if !isValidReleaseTag(tag) {
		return "", false
	}
	out := make([]byte, len(tag))
	for i := 0; i < len(tag); i++ {
		idx := strings.IndexByte(releaseTagAlphabet, tag[i])
		if idx < 0 {
			return "", false
		}
		out[i] = releaseTagAlphabet[idx]
	}
	return string(out), true
}

// isValidReleaseAssetName validates an archive filename parsed from
// checksums.txt before embedding it in a download URL.
func isValidReleaseAssetName(name string) bool {
	if len(name) == 0 || len(name) > maxReleaseAssetLen {
		return false
	}
	if strings.Contains(name, "..") {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isDigit := c >= '0' && c <= '9'
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		if !isDigit && !isAlpha && c != '.' && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

func webReleaseURL(webBase, tag string) string {
	return fmt.Sprintf("%s/%s/releases/tag/%s", strings.TrimRight(webBase, "/"), GitHubRepo, tag)
}

func webDownloadURL(webBase, tag, assetName string) string {
	return fmt.Sprintf("%s/%s/releases/download/%s/%s", strings.TrimRight(webBase, "/"), GitHubRepo, tag, assetName)
}

func parseWebBaseURL(webBase string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(webBase, "/"))
	if err != nil {
		return nil, fmt.Errorf("invalid web base URL: %w", err)
	}
	if (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("invalid web base URL %q", webBase)
	}
	return u, nil
}

// parseReleaseTagFromRedirect strictly validates the Location header from
// <webBase>/<repo>/releases/latest and extracts the release tag.
// It refuses cross-host redirects, scheme downgrades, query/fragment injection,
// encoded path tricks, and malformed tags.
func parseReleaseTagFromRedirect(reqURL *url.URL, loc string, expectedBase *url.URL) (string, error) {
	loc = strings.TrimSpace(loc)
	if loc == "" {
		return "", errors.New("empty redirect Location")
	}
	target, err := reqURL.Parse(loc)
	if err != nil {
		return "", fmt.Errorf("invalid redirect Location: %w", err)
	}
	if target.Scheme != expectedBase.Scheme {
		return "", fmt.Errorf("redirect scheme mismatch: got %q, want %q", target.Scheme, expectedBase.Scheme)
	}
	if !strings.EqualFold(target.Host, expectedBase.Host) {
		return "", fmt.Errorf("refusing redirect to untrusted host %q", target.Host)
	}
	if target.RawQuery != "" || target.Fragment != "" || target.RawPath != "" {
		return "", fmt.Errorf("unexpected query, fragment, or encoded path in redirect Location")
	}
	prefix := strings.TrimRight(expectedBase.Path, "/") + "/" + GitHubRepo + "/releases/tag/"
	if !strings.HasPrefix(target.Path, prefix) {
		return "", fmt.Errorf("unexpected redirect path %q", target.Path)
	}
	tag := strings.TrimPrefix(target.Path, prefix)
	cleanTag, ok := canonicalizeReleaseTag(tag)
	if !ok {
		return "", fmt.Errorf("invalid release tag %q in redirect Location", tag)
	}
	return cleanTag, nil
}

// fetchLatestTagViaRedirect resolves the latest release tag via GitHub's
// non-API releases/latest redirect without following redirects or sending any
// credentials.
func fetchLatestTagViaRedirect(webBase string) (string, error) {
	expectedBase, err := parseWebBaseURL(webBase)
	if err != nil {
		return "", err
	}
	latestURL := fmt.Sprintf("%s/%s/releases/latest", strings.TrimRight(webBase, "/"), GitHubRepo)
	req, err := http.NewRequest(http.MethodGet, latestURL, nil)
	if err != nil {
		return "", err
	}
	client := &http.Client{
		Timeout: webDiscoveryTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	// #nosec G704 -- URL is built from fixed GitHubRepo and validated webBase.
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return parseReleaseTagFromRedirect(req.URL, resp.Header.Get("Location"), expectedBase)
	default:
		return "", fmt.Errorf("releases/latest returned status %d (expected redirect)", resp.StatusCode)
	}
}

// webDownloadRedirectAllowed reports whether a redirect target for a release
// asset download (e.g., checksums.txt) is trusted. Never allows scheme
// downgrade from https to http; in production allows only github.com and
// *.githubusercontent.com over HTTPS; in tests allows the configured test host.
func webDownloadRedirectAllowed(expectedBase, target *url.URL) bool {
	if target == nil || target.Host == "" {
		return false
	}
	if target.Scheme != "https" && target.Scheme != "http" {
		return false
	}
	if expectedBase.Scheme == "https" && target.Scheme != "https" {
		return false
	}
	if strings.EqualFold(target.Host, expectedBase.Host) {
		return true
	}
	if expectedBase.Scheme == "https" && strings.EqualFold(expectedBase.Hostname(), "github.com") {
		if target.Scheme != "https" {
			return false
		}
		if port := target.Port(); port != "" && port != "443" {
			return false
		}
		host := strings.ToLower(target.Hostname())
		if host == "github.com" {
			return true
		}
		if strings.HasSuffix(host, ".githubusercontent.com") && len(host) > len(".githubusercontent.com") {
			return true
		}
	}
	return false
}

// fetchReleaseFromWebChecksums constructs a Release for tag by downloading its
// checksums.txt from the non-API releases/download endpoint. Every asset listed
// in checksums.txt plus checksums.txt itself is populated with deterministic
// GitHub download URLs.
func fetchReleaseFromWebChecksums(webBase, tag string) (*Release, error) {
	normalized := NormalizeReleaseTag(tag)
	if !isValidReleaseTag(normalized) {
		return nil, fmt.Errorf("invalid release tag %q", tag)
	}
	expectedBase, err := parseWebBaseURL(webBase)
	if err != nil {
		return nil, err
	}
	checksumsURL := webDownloadURL(webBase, normalized, ChecksumsAssetName)
	req, err := http.NewRequest(http.MethodGet, checksumsURL, nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{
		Timeout: webDiscoveryTimeout,
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			r.Header.Del("Authorization")
			r.Header.Del("Cookie")
			if !webDownloadRedirectAllowed(expectedBase, r.URL) {
				return fmt.Errorf("refusing redirect to untrusted host %q", r.URL.Host)
			}
			return nil
		},
	}
	// #nosec G704 -- URL is built from validated webBase, GitHubRepo, and validated semver tag.
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%w for %s", errWebChecksumsNotFound, normalized)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("checksums.txt returned status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxWebChecksumsBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading checksums.txt: %w", err)
	}
	if len(data) > maxWebChecksumsBytes {
		return nil, fmt.Errorf("checksums.txt exceeds %d bytes", maxWebChecksumsBytes)
	}
	checksums := ParseChecksums(data)
	if len(checksums) == 0 {
		return nil, fmt.Errorf("checksums.txt for %s contained no entries", normalized)
	}
	names := make([]string, 0, len(checksums))
	for name := range checksums {
		if isValidReleaseAssetName(name) && name != ChecksumsAssetName {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	assets := make([]Asset, 0, len(names)+1)
	assets = append(assets, Asset{
		Name:               ChecksumsAssetName,
		BrowserDownloadURL: checksumsURL,
	})
	for _, name := range names {
		assets = append(assets, Asset{
			Name:               name,
			BrowserDownloadURL: webDownloadURL(webBase, normalized, name),
		})
	}
	return &Release{
		TagName: normalized,
		HTMLURL: webReleaseURL(webBase, normalized),
		Assets:  assets,
	}, nil
}

// webDiscoveryResult holds the outcome of attempting non-API version discovery.
type webDiscoveryResult struct {
	// info is populated when discovery produced a complete answer (handled=true).
	info    *UpdateInfo
	handled bool
	// tag is non-empty when the releases/latest redirect succeeded even if
	// checksums.txt was missing or lacked this platform's asset (e.g.
	// mid-publish window). If the REST API fallback then fails (403), the
	// caller can still report this tag.
	tag                 string
	checksumsNoPlatform bool
}

func checkForUpdateViaWeb(webBase, currentVersion string, cache *UpdateCache, haveCache bool) webDiscoveryResult {
	tag, err := fetchLatestTagViaRedirect(webBase)
	if err != nil {
		return webDiscoveryResult{}
	}
	latestVersion := strings.TrimPrefix(tag, "v")
	releaseURL := webReleaseURL(webBase, tag)

	// Fast path: the redirect tag matches our valid cache for this version.
	// Zero REST API calls needed between releases.
	if haveCache && cache.LatestVersion == latestVersion && cache.DownloadURL != "" && cacheWrittenBy(cache, currentVersion) && cache.RecheckAt.IsZero() {
		info := &UpdateInfo{CurrentVersion: currentVersion}
		applyCacheToInfo(info, cache, currentVersion)
		refreshed := *cache
		refreshed.CheckedAt = timeNow()
		_ = saveCache(&refreshed)
		return webDiscoveryResult{info: info, handled: true, tag: tag}
	}

	rel, checksumsErr := fetchReleaseFromWebChecksums(webBase, tag)
	if checksumsErr != nil {
		return webDiscoveryResult{tag: tag}
	}
	if !HasPlatformAsset(rel, runtime.GOOS, runtime.GOARCH) {
		return webDiscoveryResult{tag: tag, checksumsNoPlatform: true}
	}

	// Best-effort ReleasesBehind count via REST API only when an update is
	// available. Failures (including 403 rate limits) never fail discovery.
	releasesBehind := 0
	var listETag string
	var recentTags []string
	available := ReleaseSupersedes(latestVersion, currentVersion)
	if available {
		prevListETag := ""
		if haveCache && len(cache.RecentTags) > 0 {
			prevListETag = cache.ReleasesETag
		}
		recent, newListETag, listNotModified, recentErr := fetchRecentReleasesConditional(recentReleasesLimit, prevListETag)
		switch {
		case recentErr != nil:
		case listNotModified && haveCache:
			releasesBehind = countTagsBehind(currentVersion, cache.RecentTags)
			recentTags = cache.RecentTags
			listETag = newListETag
			if listETag == "" {
				listETag = prevListETag
			}
		case !listNotModified:
			releasesBehind = CountReleasesBehind(currentVersion, recent)
			recentTags = releaseTags(recent)
			listETag = newListETag
		}
	}

	downloadURL := getAssetURL(rel)
	info := &UpdateInfo{
		Available:      available,
		CurrentVersion: currentVersion,
		LatestVersion:  latestVersion,
		DownloadURL:    downloadURL,
		ReleaseURL:     releaseURL,
		ReleasesBehind: releasesBehind,
	}
	newCache := &UpdateCache{
		CheckedAt:      timeNow(),
		LatestVersion:  latestVersion,
		CurrentVersion: currentVersion,
		DownloadURL:    downloadURL,
		ReleaseURL:     releaseURL,
		ReleasesBehind: releasesBehind,
		ReleasesETag:   listETag,
		RecentTags:     recentTags,
	}
	_ = saveCache(newCache)
	return webDiscoveryResult{info: info, handled: true, tag: tag}
}
