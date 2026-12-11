package ui

import (
	"strings"
	"testing"
)

func TestSystemThemeSwitch_RestylesOpenEditSessionDialog(t *testing.T) {
	withThemeOverrides(t, ThemeDark, nil)
	t.Setenv("COLORFGBG", "15;0")
	home := NewHome()
	home.editSessionDialog.SetSize(120, 40)
	home.editSessionDialog.Show(sampleInstance())

	home.Update(systemThemeMsg{dark: false})

	view := home.editSessionDialog.View()
	if !strings.Contains(view, "5m") {
		t.Fatalf("edit session dialog does not show the wait timer placeholder:\n%s", view)
	}
	want := fgSeq(t, string(lightColors.TextDim))
	old := fgSeq(t, string(darkColors.TextDim))
	if strings.Contains(view, old) {
		t.Errorf("open edit session dialog still renders the dark text_dim %s after a live switch to light:\n%q", darkColors.TextDim, view)
	}
	if !strings.Contains(view, want) {
		t.Errorf("open edit session dialog placeholder not in the light text_dim %s after a live switch:\n%q", lightColors.TextDim, view)
	}
}
