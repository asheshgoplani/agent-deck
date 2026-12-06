package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// windowsInstallGuidance is the one sentence fragment every install entry point
// uses to tell Windows readers where to run the installer. install.sh is a bash
// script: it has to run inside a WSL distribution, never in PowerShell or
// Command Prompt (#3407).
const windowsInstallGuidance = "inside WSL, not in PowerShell or Command Prompt"

const wslInstallURL = "https://learn.microsoft.com/en-us/windows/wsl/install"

const curlInstallCommand = "curl -fsSL https://raw.githubusercontent.com/asheshgoplani/agent-deck/main/install.sh | bash"

// TestWindowsInstallGuidanceInSync fails when an install entry point (README,
// install guide, FAQ, llms-full.txt, agent-deck.com and the legacy site page)
// names Windows but does not say to run the installer inside WSL. In the
// Markdown install sections the guidance must come before the curl command, so
// a reader copying the command sees it first.
func TestWindowsInstallGuidanceInSync(t *testing.T) {
	t.Parallel()

	cases := []struct {
		rel string
		// wantCount is how many times the guidance must appear: llms-full.txt
		// carries copies of both the install guide and the FAQ.
		wantCount int
		// beforeCurl requires every curl install command to follow an
		// occurrence of the guidance.
		beforeCurl bool
	}{
		{rel: "README.md", wantCount: 1, beforeCurl: true},
		{rel: "docs/guide/install.md", wantCount: 1, beforeCurl: true},
		{rel: "docs/guide/faq.md", wantCount: 1},
		{rel: "llms-full.txt", wantCount: 2, beforeCurl: true},
		{rel: "website/layouts/index.html", wantCount: 1},
		{rel: "site/index.html", wantCount: 1},
	}
	for _, tc := range cases {
		t.Run(tc.rel, func(t *testing.T) {
			t.Parallel()
			text := readAcceptanceFixture(t, "..", "..", filepath.FromSlash(tc.rel))
			if got := strings.Count(text, windowsInstallGuidance); got < tc.wantCount {
				t.Fatalf("%s: Windows install guidance %q appears %d times, want at least %d", tc.rel, windowsInstallGuidance, got, tc.wantCount)
			}
			if !strings.Contains(text, wslInstallURL) {
				t.Errorf("%s: does not link the WSL install page %s", tc.rel, wslInstallURL)
			}
			if !tc.beforeCurl {
				return
			}
			first := strings.Index(text, windowsInstallGuidance)
			rest := text
			offset := 0
			for {
				i := strings.Index(rest, curlInstallCommand)
				if i < 0 {
					break
				}
				if offset+i < first {
					t.Errorf("%s: curl install command at byte %d comes before the Windows guidance at byte %d", tc.rel, offset+i, first)
				}
				offset += i + len(curlInstallCommand)
				rest = rest[i+len(curlInstallCommand):]
			}
		})
	}
}
