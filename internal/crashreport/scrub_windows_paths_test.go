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

func TestFrameFileFailClosedMatrix(t *testing.T) {
	const username = "syntheticreviewuser"
	rawPaths := []string{
		`C:\Users\syntheticreviewuser\x.go`,
		`c:/Users/syntheticreviewuser/Documents/x.go`,
		`\\server\share\Users\syntheticreviewuser\x.go`,
		`file:///C:/Users/syntheticreviewuser/x.go`,
		`file://localhost/Users/syntheticreviewuser/x.go`,
		`file:///C:/Users/syntheticreviewuser/x.go?u=syntheticreviewuser`,
		`Users/syntheticreviewuser/Documents/x.go`,
		`internal/syntheticreviewuser/x.go`,
		`github.com/asheshgoplani/agent-deck/Users/syntheticreviewuser/x.go`,
		`github.com/asheshgoplani/agent-deck/internal/session/../../Users/syntheticreviewuser/x.go`,
		`github.com/asheshgoplani/agent-deck/internal/session/x.go C:\Users\syntheticreviewuser\x.go`,
		`C:\Users\syntheticreviewuser`,
		`C:syntheticreviewuser`,
	}
	wrappers := []func(string) string{
		func(p string) string { return p },
		func(p string) string { return `"` + p + `"` },
		func(p string) string { return `" ` + p + ` "` },
		func(p string) string { return `""` + p + `""` },
		func(p string) string { return `"' ` + p + ` '"` },
		func(p string) string { return `"` + p },
		func(p string) string { return "error reading " + p },
		func(p string) string { return "open " + p + " failed for " + username },
	}
	modules := []string{
		"",
		"runtime",
		"github.com/asheshgoplani/agent-deck",
		"github.com/asheshgoplani/agent-deck/internal/session",
		"github.com/asheshgoplani/agent-deck-fork/internal/session",
		"github.com/asheshgoplani/agent-deck/Users/syntheticreviewuser",
	}

	for _, mod := range modules {
		for _, p := range rawPaths {
			for _, wrap := range wrappers {
				name := wrap(p)
				got := frameFile(sentry.Frame{Filename: name, Module: mod})
				if strings.Contains(strings.ToLower(got), username) {
					t.Errorf("frameFile(Filename=%q, Module=%q) = %q leaked username", name, mod, got)
				}
				gotAbs := frameFile(sentry.Frame{AbsPath: name, Module: mod})
				if strings.Contains(strings.ToLower(gotAbs), username) {
					t.Errorf("frameFile(AbsPath=%q, Module=%q) = %q leaked username", name, mod, gotAbs)
				}
			}
		}
	}

	// Legitimate repo-relative and wrapped module paths remain intact.
	validCases := []struct {
		frame sentry.Frame
		want  string
	}{
		{sentry.Frame{Filename: "internal/session/x.go", Module: "github.com/asheshgoplani/agent-deck/internal/session"}, "internal/session/x.go"},
		{sentry.Frame{Filename: "internal/session/x_test.go", Module: "github.com/asheshgoplani/agent-deck/internal/session_test"}, "internal/session/x_test.go"},
		{sentry.Frame{Filename: "cmd/agent-deck/main.go", Module: "github.com/asheshgoplani/agent-deck/cmd/agent-deck"}, "cmd/agent-deck/main.go"},
		{sentry.Frame{Filename: "main.go", Module: "github.com/asheshgoplani/agent-deck"}, "main.go"},
		{sentry.Frame{Filename: "internal/session/x.go", Module: "github.com/asheshgoplani/agent-deck"}, "x.go"},
		{sentry.Frame{AbsPath: "/Users/syntheticreviewuser/src/github.com/asheshgoplani/agent-deck/cmd/agent-deck/main.go", Module: "main"}, "cmd/agent-deck/main.go"},
		{sentry.Frame{Filename: `"  C:\Users\syntheticreviewuser\src\github.com\asheshgoplani\agent-deck\internal\session\x.go  "`, Module: "github.com/asheshgoplani/agent-deck/internal/session"}, "internal/session/x.go"},
		{sentry.Frame{Filename: `""C:\Users\syntheticreviewuser\x.go""`, Module: "github.com/asheshgoplani/agent-deck/internal/session"}, "x.go"},
		{sentry.Frame{Filename: `" C:\Users\syntheticreviewuser\x.go "`, Module: "github.com/asheshgoplani/agent-deck/internal/session"}, "x.go"},
		{sentry.Frame{Filename: `file:///C:/Users/syntheticreviewuser/x.go`, Module: "github.com/asheshgoplani/agent-deck/internal/session"}, "x.go"},
		{sentry.Frame{Filename: `error in C:\Users\syntheticreviewuser\x.go`, Module: "github.com/asheshgoplani/agent-deck/internal/session"}, "x.go"},
		{sentry.Frame{Filename: `error in C:\Users\syntheticreviewuser\x.go failed`, Module: "github.com/asheshgoplani/agent-deck/internal/session"}, PlaceholderPath},
		{sentry.Frame{Filename: "<autogenerated>", Module: "runtime"}, "<autogenerated>"},
	}
	for _, tc := range validCases {
		if got := frameFile(tc.frame); got != tc.want {
			t.Errorf("frameFile(%+v) = %q, want %q", tc.frame, got, tc.want)
		}
	}
}
