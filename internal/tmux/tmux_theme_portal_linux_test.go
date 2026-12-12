//go:build linux

package tmux

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/asheshgoplani/agent-deck/internal/darkmode/darkmodetest"
)

// With theme = "system" and no COLORFGBG, a Linux desktop that prefers light
// (portal color-scheme 2) must resolve to light.
func TestResolvedAgentDeckTheme_SystemReadsLinuxPortal(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("COLORFGBG", "")
	writeThemeConfig(t, home, "system")

	darkmodetest.Start(t, 2, true)
	assert.Equal(t, "light", resolvedAgentDeckTheme())
}
