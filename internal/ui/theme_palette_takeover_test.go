package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/charmbracelet/lipgloss"
)

// withThemeOverrides applies overrides on top of the built-in palette for
// theme, the way InitTheme does, and restores the dark palette afterwards.
func withThemeOverrides(t *testing.T, theme Theme, overrides map[string]string) {
	t.Helper()
	forceTrueColorProfile()
	themeMu.Lock()
	setPalette(theme)
	applyColorOverrides(overrides)
	initStyles()
	themeMu.Unlock()
	t.Cleanup(func() {
		themeMu.Lock()
		defer themeMu.Unlock()
		setPalette(ThemeDark)
		initStyles()
	})
}

// fgSeq and bgSeq are the SGR fragments the active color profile emits for
// hex, which may round a channel by one, so tests compare what lipgloss writes.
func fgSeq(t *testing.T, hex string) string {
	t.Helper()
	if !isHexColor(hex) {
		t.Fatalf("bad hex %q", hex)
	}
	return lipgloss.ColorProfile().Color(hex).Sequence(false)
}

func bgSeq(t *testing.T, hex string) string {
	t.Helper()
	if !isHexColor(hex) {
		t.Fatalf("bad hex %q", hex)
	}
	return lipgloss.ColorProfile().Color(hex).Sequence(true)
}

func TestThemeOverride_DropdownBgDerivesFromSurface(t *testing.T) {
	withThemeOverrides(t, ThemeDark, nil)
	if got := dropdownMenuBg(); got != "#292e42" {
		t.Fatalf("built-in dark dropdown bg = %q, want #292e42", got)
	}

	withThemeOverrides(t, ThemeDark, map[string]string{"surface": "#3c3836", "text": "#ebdbb2"})
	want := mixHex("#3c3836", "#ebdbb2", dropdownStep)
	if got := dropdownMenuBg(); got != want {
		t.Fatalf("dropdown bg = %q, want %q derived from the overridden surface", got, want)
	}
	if want == "#3c3836" || want == "#292e42" {
		t.Fatalf("derived dropdown bg %q should differ from both surface and the built-in value", want)
	}
	out := lipgloss.NewStyle().Background(dropdownMenuBg()).Render("x")
	if !strings.Contains(out, bgSeq(t, string(want))) {
		t.Fatalf("rendered dropdown %q lacks background %s", out, want)
	}
}

func TestThemeOverride_DropdownBgLightPalette(t *testing.T) {
	withThemeOverrides(t, ThemeLight, map[string]string{"surface": "#f2e5bc", "text": "#3c3836"})
	got := dropdownMenuBg()
	sr, _, _, _ := hexRGB("#f2e5bc")
	gr, _, _, _ := hexRGB(string(got))
	if gr >= sr {
		t.Fatalf("light dropdown bg %q should be a step darker than surface #f2e5bc", got)
	}
}

func TestThemeOverride_InputPlaceholderUsesTextDim(t *testing.T) {
	withThemeOverrides(t, ThemeDark, map[string]string{"text_dim": "#a89984"})
	ti := newTextInput()
	ti.Placeholder = "name"
	ti.Blur()
	if out := ti.View(); !strings.Contains(out, fgSeq(t, "#a89984")) {
		t.Fatalf("text input placeholder %q not in text_dim #a89984", out)
	}
	ta := newTextarea()
	ta.Placeholder = "prompt"
	if out := ta.View(); !strings.Contains(out, fgSeq(t, "#a89984")) {
		t.Fatalf("textarea placeholder %q not in text_dim #a89984", out)
	}
}

func TestThemeOverride_PagersFollowPalette(t *testing.T) {
	withThemeOverrides(t, ThemeDark, map[string]string{
		"bg": "#282828", "accent": "#83a598", "text": "#ebdbb2", "surface": "#3c3836", "text_dim": "#a89984",
	})
	sp := NewScrollbackPager()
	sp.visible = true
	sp.width, sp.height = 80, 10
	out := sp.View()
	for _, want := range []string{bgSeq(t, "#83a598"), bgSeq(t, "#3c3836")} {
		if !strings.Contains(out, want) {
			t.Errorf("scrollback pager missing %s (header on accent, footer on surface): %q", want, out)
		}
	}
	cp := NewContextPager()
	cp.visible = true
	cp.width, cp.height = 80, 10
	out = cp.View()
	for _, want := range []string{bgSeq(t, "#83a598"), bgSeq(t, "#3c3836")} {
		if !strings.Contains(out, want) {
			t.Errorf("context pager missing %s (header on accent, footer on surface): %q", want, out)
		}
	}
	for _, old := range []string{"48;5;24", "48;5;236"} {
		if strings.Contains(out, old) {
			t.Errorf("context pager still uses fixed 256-color background %s", old)
		}
	}
}

func TestThemeOverride_PluginDialogFollowsPalette(t *testing.T) {
	withThemeOverrides(t, ThemeDark, map[string]string{"purple": "#d3869b", "red": "#fb4934"})
	d := NewPluginDialog()
	d.visible = true
	d.width, d.height = 70, 20
	d.configError = "boom"
	out := d.View()
	if !strings.Contains(out, fgSeq(t, "#d3869b")) {
		t.Errorf("plugin dialog title/border not in purple #d3869b: %q", out)
	}
	if !strings.Contains(out, fgSeq(t, "#fb4934")) {
		t.Errorf("plugin dialog config error not in red #fb4934: %q", out)
	}
}

func TestThemeOverride_RemoteBadgesFollowPalette(t *testing.T) {
	withThemeOverrides(t, ThemeDark, map[string]string{"yellow": "#fabd2f"})
	out := renderRemoteVersionMarker(session.RemoteVersionState{Version: "1.15.0", Found: true}, "1.16.0", false)
	if !strings.Contains(out, fgSeq(t, "#fabd2f")) {
		t.Errorf("remote version marker %q not in yellow #fabd2f", out)
	}

	home := NewHome()
	home.width, home.height = 100, 30
	home.remoteLatency["dev"] = session.RemoteLatency{MS: 120, MeasuredAt: time.Now()}
	var b strings.Builder
	home.renderRemoteGroupItem(&b, session.Item{Type: session.ItemTypeRemoteGroup, RemoteName: "dev"}, false, 0)
	if got := b.String(); !strings.Contains(got, fgSeq(t, "#fabd2f")) {
		t.Errorf("remote group name and 120ms latency not in yellow #fabd2f: %q", got)
	}
}

func TestThemeOverride_BrandDots(t *testing.T) {
	withThemeOverrides(t, ThemeDark, map[string]string{
		"brand_running": "#b8bb26", "brand_waiting": "#fabd2f", "brand_idle": "#928374",
	})
	out := RenderBrandMark()
	for _, hex := range []string{"#b8bb26", "#fabd2f", "#928374"} {
		if !strings.Contains(out, fgSeq(t, hex)) {
			t.Errorf("brand mark %q missing %s", out, hex)
		}
	}
}

func TestThemeOverride_PaletteIsLightFollowsBg(t *testing.T) {
	withThemeOverrides(t, ThemeDark, nil)
	if paletteIsLight() {
		t.Fatal("built-in dark palette reported light")
	}
	withThemeOverrides(t, ThemeLight, nil)
	if !paletteIsLight() {
		t.Fatal("built-in light palette reported dark")
	}
	withThemeOverrides(t, ThemeDark, map[string]string{"bg": "#fbf1c7"})
	if !paletteIsLight() {
		t.Fatal("a light bg set through [theme_colors.dark] should count as light")
	}
	withThemeOverrides(t, ThemeLight, map[string]string{"bg": "#1d2021"})
	if paletteIsLight() {
		t.Fatal("a dark bg set through [theme_colors.light] should count as dark")
	}
}
