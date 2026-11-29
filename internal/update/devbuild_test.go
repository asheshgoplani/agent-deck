package update

import "testing"

// TestIsDevBuild: a local build's version (Go pseudo version, git describe
// name from `make`, a dirty tree) is not a release: it is never offered an
// update by the version badge, version --json or the web API.
func TestIsDevBuild(t *testing.T) {
	dev := []string{
		"dev", "", "development build",
		"1.16.42-0.20261129094136-b0321b21547d+dirty",
		"v1.16.42-0.20261129094136-b0321b21547d",
		"0.0.0-20261129094136-abcdef123456",
		"1.16.41-5-gabc1234-dirty",
		"1.16.41-12-g0123abcd",
		"1.16.41+dirty",
		"1.16.41-dirty",
	}
	for _, v := range dev {
		if !IsDevBuild(v) {
			t.Errorf("IsDevBuild(%q) = false, want true", v)
		}
	}
	for _, v := range []string{"1.16.41", "v1.16.41", "1.17.0-rc1", "1.16.41+local.20261129.abc1234"} {
		if IsDevBuild(v) {
			t.Errorf("IsDevBuild(%q) = true, want false (a release or a +local release build)", v)
		}
	}
}
