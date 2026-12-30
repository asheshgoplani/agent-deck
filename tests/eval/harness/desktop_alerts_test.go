package harness

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

func TestDesktopAlertSettings(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	dir := filepath.Join(home, ".config", "agent-deck")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	config := "[notifications]\ndesktop = true\ndesktop_children = false\nbanner = false\nread_terminal = [\"viewer\", \"-e\"]\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	settings := session.GetNotificationsSettings()
	if !settings.GetDesktopEnabled() {
		t.Fatal("fixture did not enable desktop notifications")
	}
	// Observe the effective settings through their public TOML representation.
	var out bytes.Buffer
	if err := toml.NewEncoder(&out).Encode(settings); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Children *bool    `toml:"desktop_children"`
		Banner   *bool    `toml:"banner"`
		Terminal []string `toml:"read_terminal"`
	}
	if _, err := toml.Decode(out.String(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Children == nil || *got.Children || got.Banner == nil || *got.Banner {
		t.Error("desktop settings lost explicit child and banner exclusions")
	}
	if len(got.Terminal) != 2 || got.Terminal[0] != "viewer" || got.Terminal[1] != "-e" {
		t.Error("desktop settings lost the Read terminal arguments")
	}
}
