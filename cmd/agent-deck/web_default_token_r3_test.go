package main

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/logging"
)

// OLD-W-1 review round 2 (R2B-1). The /?token= link escapes the token, so a
// hand-written web-default-token with URL-reserved characters reached the
// log in an escaped form the redaction did not know. Only the generated
// format is reused; anything else is replaced. --token-file is not affected.

var generatedWebTokenForTest = regexp.MustCompile(`^[0-9a-f]{64}$`)

// handWrittenReservedToken is strong enough for ExposedTokenStrong but is
// not what agent-deck generates, and url.QueryEscape changes it.
const handWrittenReservedToken = "Hand+Written/Token&With=Reserved%Chars?Q7z9#Lm4Np8Rt2Vx"

func TestWebDefaultToken_OnlyGeneratedFormatReused(t *testing.T) {
	withTempHomeAndConfig(t, "")
	path := webTokenFileForTest(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		handWrittenReservedToken,
		strings.Repeat("AB12CD34", 8),                                 // 64 hex, upper case
		strings.Repeat("0123456789abcdef", 4)[:63],                    // 63 hex
		strings.Repeat("0123456789abcdef", 4) + "a",                   // 65 hex
		"MixedCaseAlphaNumericTokenThatIsLongEnoughQ7z9Lm4Np8Rt2VxW3", // strong, not hex
	} {
		if err := os.WriteFile(path, []byte(bad+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := buildWebServer("test-profile", []string{"--listen", "127.0.0.1:0"}, emptyMenuData{}, noopMutator{}); err != nil {
			t.Fatalf("token file %q: %v", bad, err)
		}
		got := readWebTokenFileForTest(t, path)
		if !generatedWebTokenForTest.MatchString(got) {
			t.Fatalf("hand-written token %q was reused (file holds %d chars), want a new 64 lower-case hex token", bad, len(got))
		}
	}
	// A generated-format token is still reused.
	good := strings.Repeat("0123456789abcdef", 4)
	if err := os.WriteFile(path, []byte(good+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := buildWebServer("test-profile", []string{"--listen", "127.0.0.1:0"}, emptyMenuData{}, noopMutator{}); err != nil {
		t.Fatal(err)
	}
	if got := readWebTokenFileForTest(t, path); got != good {
		t.Fatal("a generated-format token was replaced; bookmarks would stop working")
	}
}

// The link in the log (escaped or not) never carries the token in use.
func TestWebDefaultToken_LinkNeverInLogInAnyForm(t *testing.T) {
	withTempHomeAndConfig(t, "")
	path := webTokenFileForTest(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(handWrittenReservedToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	logDir := t.TempDir()
	logging.Shutdown()
	logging.Init(logging.Config{LogDir: logDir, Debug: true, Level: "debug", Format: "json"})
	t.Cleanup(logging.Shutdown)

	if _, err := buildWebServer("test-profile", []string{"--listen", "127.0.0.1:8420"}, emptyMenuData{}, noopMutator{}); err != nil {
		t.Fatalf("buildWebServer: %v", err)
	}
	token := readWebTokenFileForTest(t, path)
	link := webOpenLink("127.0.0.1:8420", webStartup{generatedToken: token, tokenPath: path})
	logging.ForComponent(logging.CompUI).Error("ui_error", "err", "Web: open "+link+"; setup script failed")
	logging.Shutdown()

	data, err := os.ReadFile(filepath.Join(logDir, "debug.log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, form := range []string{token, url.QueryEscape(token)} {
		if strings.Contains(string(data), form) {
			t.Fatalf("debug.log recorded the token in use (as %q): %s", form, data)
		}
	}
	if !strings.Contains(string(data), "?token=<redacted>; setup script failed") {
		t.Fatalf("debug.log = %s, want the link with the token redacted", data)
	}
}
