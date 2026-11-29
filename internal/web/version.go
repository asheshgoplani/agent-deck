package web

import (
	"regexp"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/update"
)

// buildInfo is the release version and build date cmd/agent-deck stamps in
// with SetBuildInfo (main.Version, main.BuildDate). debug.ReadBuildInfo
// alone reports "(devel)" or a pseudo version for an ldflags build, so the
// web UI and the apps could never show the real release.
var buildInfo struct {
	sync.RWMutex
	version, date string
}

// SetBuildInfo records the running binary's release version and build date
// for /api/settings, /healthz and /api/whats-new. A leading "v" is dropped;
// the date may be "YYYY-MM-DD" or RFC 3339 and is reported as a date. Empty
// values fall back to the Go build info.
func SetBuildInfo(version, date string) {
	buildInfo.Lock()
	defer buildInfo.Unlock()
	buildInfo.version = strings.TrimSpace(version)
	buildInfo.date = strings.TrimSpace(date)
}

// buildVersion is the release version without a leading "v": the one
// SetBuildInfo recorded, else the module version from the build info, else
// "dev".
func buildVersion() string {
	buildInfo.RLock()
	v := buildInfo.version
	buildInfo.RUnlock()
	if v == "" {
		info, ok := debug.ReadBuildInfo()
		if !ok || info.Main.Version == "" || info.Main.Version == "(devel)" {
			return "dev"
		}
		v = info.Main.Version
	}
	return strings.TrimPrefix(v, "v")
}

// buildDate is the build day as "YYYY-MM-DD": SetBuildInfo's date, else the
// vcs.time the Go toolchain stamped, else "".
func buildDate() string {
	buildInfo.RLock()
	d := buildInfo.date
	buildInfo.RUnlock()
	if d == "" {
		if info, ok := debug.ReadBuildInfo(); ok {
			for _, s := range info.Settings {
				if s.Key == "vcs.time" {
					d = s.Value
				}
			}
		}
	}
	return normalizeBuildDate(d)
}

func normalizeBuildDate(d string) string {
	d = strings.TrimSpace(d)
	if t, err := time.Parse(time.RFC3339, d); err == nil {
		return t.UTC().Format(time.DateOnly)
	}
	if len(d) >= 10 {
		if t, err := time.Parse(time.DateOnly, d[:10]); err == nil {
			return t.Format(time.DateOnly)
		}
	}
	return ""
}

// releaseVersionRe is a version CompareVersions can order meaningfully.
var releaseVersionRe = regexp.MustCompile(`^v?\d+\.\d+\.\d+([.\-+][0-9A-Za-z.\-+]*)?$`)

// isComparableVersion reports whether v is a real version, not "dev" or a
// "development build" string, which CompareVersions would read as 0.0.0.
func isComparableVersion(v string) bool {
	return releaseVersionRe.MatchString(strings.TrimSpace(v))
}

// latestFromCache reads the newest known release from the local update
// check cache (never the network) and whether it supersedes current.
func latestFromCache(load func(string) (*update.UpdateInfo, error), current string) (string, bool) {
	if load == nil {
		return "", false
	}
	info, err := load(current)
	if err != nil || info == nil {
		return "", false
	}
	latest := strings.TrimPrefix(strings.TrimSpace(info.LatestVersion), "v")
	if latest == "" || !isComparableVersion(latest) {
		return "", false
	}
	return latest, isComparableVersion(current) && update.ReleaseSupersedes(latest, current)
}
