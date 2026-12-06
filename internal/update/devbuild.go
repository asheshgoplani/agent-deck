package update

import (
	"regexp"
	"strings"
)

// devBuildRe matches the version a local build carries: a Go pseudo version
// from the VCS stamp ("…-0.20261129094136-b0321b21547d") or a git describe
// name from `make` ("1.16.41-5-gabc1234").
var devBuildRe = regexp.MustCompile(`(^|[.\-])\d{14}-[0-9a-f]{12}|-\d+-g[0-9a-f]{4,}`)

// releaseLikeRe is a version CompareVersions can order meaningfully.
var releaseLikeRe = regexp.MustCompile(`^v?\d+\.\d+\.\d+([.\-+][0-9A-Za-z.\-+]*)?$`)

// IsDevBuild reports whether v is a local build rather than a release:
// "dev", empty or free text, a Go pseudo version, a git describe name, or a
// dirty tree. Such a build is never offered an update and never marked
// outdated. A "+local" release build (IsLocalBuild) is not a dev build.
func IsDevBuild(v string) bool {
	v = strings.TrimSpace(v)
	if !releaseLikeRe.MatchString(v) {
		return true
	}
	return devBuildRe.MatchString(v) || strings.Contains(v, "+dirty") || strings.HasSuffix(v, "-dirty")
}
