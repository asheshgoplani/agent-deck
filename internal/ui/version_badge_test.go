package ui

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/update"
)

func TestHeaderVersionBadgeText(t *testing.T) {
	cases := []struct {
		name string
		info *update.UpdateInfo
		want string
	}{
		{"no cache", nil, "v1.16.41"},
		{"current", &update.UpdateInfo{LatestVersion: "1.16.41"}, "v1.16.41"},
		{"newer", &update.UpdateInfo{LatestVersion: "1.16.42", Available: true}, "v1.16.41 · update 1.16.42"},
		{"newer with v", &update.UpdateInfo{LatestVersion: "v1.16.42", Available: true}, "v1.16.41 · update 1.16.42"},
	}
	for _, c := range cases {
		if got := headerVersionBadgeText("1.16.41", c.info); got != c.want {
			t.Errorf("%s: headerVersionBadgeText = %q, want %q", c.name, got, c.want)
		}
	}
	// A `make` build (git describe, dirty) is a local build: no update mark.
	dev := &update.UpdateInfo{LatestVersion: "1.16.41", Available: true}
	if got := headerVersionBadgeText("1.16.41-5-gabc1234-dirty", dev); got != "v1.16.41-5-gabc1234-dirty" {
		t.Errorf("dev build: headerVersionBadgeText = %q, want no update mark", got)
	}
}

// The main screen's header shows the version, and a calm "update X" next
// to it when the cached update check knows a newer release.
func TestHomeHeaderShowsVersionAndUpdate(t *testing.T) {
	prev := Version
	t.Cleanup(func() { Version = prev })
	Version = "1.16.41"
	items := []session.Item{{Type: session.ItemTypeGroup, Path: "work", Level: 0, Group: &session.Group{Name: "work", Path: "work"}}}
	h := newTestHomeWithItems(160, 30, items)

	header := strings.SplitN(ansi.Strip(h.View()), "\n", 2)[0]
	if !strings.Contains(header, "v1.16.41") || strings.Contains(header, "update") {
		t.Fatalf("header without update = %q", header)
	}

	h.updateInfo = &update.UpdateInfo{CurrentVersion: "1.16.41", LatestVersion: "1.16.42", Available: true}
	header = strings.SplitN(ansi.Strip(h.View()), "\n", 2)[0]
	if !strings.Contains(header, "v1.16.41 · update 1.16.42") {
		t.Fatalf("header with update = %q, want it to contain %q", header, "v1.16.41 · update 1.16.42")
	}
}

// When the network changelog fetch fails, the What's new dialog uses the
// CHANGELOG.md embedded in the binary.
func TestWhatsNewChangelogFallsBackToEmbedded(t *testing.T) {
	failing := func(context.Context) (string, error) { return "", errors.New("offline") }
	got, err := changelogWithEmbeddedFallback(failing, "# Changelog\n\n## [1.0.0] - 2026-01-01\n")(context.Background())
	if err != nil || !strings.Contains(got, "## [1.0.0]") {
		t.Fatalf("fallback = %q, %v; want the embedded changelog", got, err)
	}
	ok := func(context.Context) (string, error) { return "network", nil }
	if got, _ := changelogWithEmbeddedFallback(ok, "embedded")(context.Background()); got != "network" {
		t.Fatalf("network answer replaced: %q", got)
	}
	if _, err := changelogWithEmbeddedFallback(failing, "")(context.Background()); err == nil {
		t.Fatal("empty embedded changelog must keep the fetch error")
	}
}
