package crashreport

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/getsentry/sentry-go"
)

func TestScrubEventWindowsPathPrivacy(t *testing.T) {
	const username = "syntheticreviewuser"
	paths := []string{
		`C:/Users/syntheticreviewuser/Documents/x.go`,
		`c:\Users\syntheticreviewuser\Documents\x.go`,
		`Z:\Users\syntheticreviewuser\OneDrive\Documents\x.go`,
		`\\server\share\Users\syntheticreviewuser\x.go`,
		`//server/share/Users/syntheticreviewuser/x.go`,
		`\\?\C:\Users\syntheticreviewuser\x.go`,
		`\\.\C:\Users\syntheticreviewuser\x.go`,
		`C:\Users/syntheticreviewuser\Documents/x.go`,
		`/mnt/c/Users/syntheticreviewuser/Documents/x.go`,
	}
	for i, p := range paths {
		for j, name := range []string{p, `"` + p + `"`} {
			t.Run(fmt.Sprintf("path-%d-form-%d", i+1, j+1), func(t *testing.T) {
				frame := sentry.Frame{Filename: name, Module: modulePrefix + "internal/session"}
				event := &sentry.Event{
					Message: "file error " + name,
					Exception: []sentry.Exception{{
						Value:      name,
						Stacktrace: &sentry.Stacktrace{Frames: []sentry.Frame{frame}},
					}},
				}
				encoded, err := json.Marshal(scrubEvent(event, Config{}))
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(encoded), username) {
					t.Error("synthetic path identity persisted in sanitized event")
				}
				textOnly := scrubEvent(&sentry.Event{
					Message:   name,
					Exception: []sentry.Exception{{Value: name}},
				}, Config{})
				for _, text := range []string{textOnly.Message, textOnly.Exception[0].Value} {
					if !strings.HasPrefix(text, MessageHashPrefix) || strings.Contains(text, username) {
						t.Error("free text was not reduced to hashes")
					}
				}
			})
		}
	}
}
