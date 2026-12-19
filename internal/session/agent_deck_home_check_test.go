//go:build unix

package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
)

// An unsafe AGENT_DECK_HOME is an error for the config loader, not a silent
// fall back to defaults; and state never moves to a temp dir instead.
func TestAgentDeckHome_LoadUserConfigRefusesUnsafeHome(t *testing.T) {
	deck := setupAgentDeckHome(t)
	if err := os.MkdirAll(deck, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(deck, 0o777); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(deck, 0o700) })

	if _, err := LoadUserConfig(); err == nil || !strings.Contains(err.Error(), "world-writable") {
		t.Fatalf("LoadUserConfig() error = %v; want the unsafe-home refusal", err)
	}
	// Not cached: once the home is fixed, the next load succeeds.
	if err := os.Chmod(deck, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadUserConfig(); err != nil {
		t.Fatalf("LoadUserConfig() after fixing the home: %v", err)
	}
}

func TestAgentDeckHome_LoadUserConfigRefusesUnsafeConfigFile(t *testing.T) {
	deck := setupAgentDeckHome(t)
	if err := os.MkdirAll(deck, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(deck, UserConfigFileName)
	if err := os.WriteFile(cfg, []byte("default_tool = \"planted\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(cfg, 0o666); err != nil {
		t.Fatal(err)
	}
	got, err := LoadUserConfig()
	if err == nil || !strings.Contains(err.Error(), "world-writable") {
		t.Fatalf("LoadUserConfig() error = %v; want the unsafe config.toml refusal", err)
	}
	if got != nil && got.DefaultTool == "planted" {
		t.Fatal("LoadUserConfig() applied a world-writable config.toml")
	}

	// A safe config.toml is read through the checked home.
	if err := os.Chmod(cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	ClearUserConfigCache()
	got, err = LoadUserConfig()
	if err != nil || got.DefaultTool != "planted" {
		t.Fatalf("LoadUserConfig() = %+v, %v; want default_tool from the home's config.toml", got, err)
	}
}

func TestAgentDeckHome_NoTempFallbackForUnsafeHome(t *testing.T) {
	deck := setupAgentDeckHome(t)
	if err := os.MkdirAll(deck, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(deck, 0o777); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(deck, 0o700) })
	tempBase, _ := agentpaths.SecureTempDir(".agent-deck")

	for name, dir := range map[string]string{
		"GetHooksDir":       GetHooksDir(),
		"tempAgentDeckPath": tempAgentDeckPath("runtime", "probe"),
	} {
		if strings.HasPrefix(dir, tempBase) || strings.HasPrefix(dir, deck) {
			t.Errorf("%s() = %q under an unsafe home; want no usable fallback", name, dir)
		}
		if err := os.MkdirAll(dir, 0o700); err == nil {
			t.Errorf("%s() = %q is writable; want an unusable path", name, dir)
		}
	}
}
