package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writePromptSession writes a one-prompt Claude transcript under the
// personal profile and returns its native id.
func writePromptSession(t *testing.T, home, native, prompt string) {
	t.Helper()
	dir := filepath.Join(home, ".claude", "projects", "-Users-x-proj")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	rec, err := json.Marshal(map[string]any{
		"uuid": "11111111-1111-4111-8111-111111111111", "parentUuid": "", "sessionId": native,
		"cwd": "/Users/x/proj", "type": "user", "timestamp": "2026-09-01T10:00:00.000Z",
		"version": "2.1.0", "userType": "external", "entrypoint": "cli",
		"message": map[string]any{"role": "user", "content": prompt},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, native+".jsonl"), append(rec, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

// previews collects every "preview" string of a JSON document: the card
// preview is what remote recall forwards (snippets are message text).
func previews(t *testing.T, doc string) []string {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(doc), &v); err != nil {
		t.Fatalf("json: %v\n%s", err, doc)
	}
	var out []string
	var walk func(any)
	walk = func(x any) {
		switch x := x.(type) {
		case map[string]any:
			for k, e := range x {
				if s, ok := e.(string); ok && k == "preview" {
					out = append(out, s)
				}
				walk(e)
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(v)
	return out
}

// hasPiece reports whether out holds any n-byte substring of secret.
func hasPiece(out, secret string, n int) bool {
	for i := 0; i+n <= len(secret); i++ {
		if strings.Contains(out, secret[i:i+n]) {
			return true
		}
	}
	return false
}

const previewSecret = "Zq8Lw3Rt5Yp7Hn2Kd9Fb4Gc6Xv1Mj0SaPeUoIiT" // 40 chars, scrubbed as base64-ish

func TestRecall_PreviewIsScrubbedAtIngest(t *testing.T) {
	pad := strings.Repeat("a ", 85) // 170 bytes
	cases := map[string]string{
		"crosses byte 200":        "zebraquartz " + pad[:158] + previewSecret,
		"escape before secret":    "zebraquartz \x1b[ " + previewSecret + " tail",
		"escape CSI 0 before":     "zebraquartz \x1b[0 " + previewSecret,
		"zero-width before":       "zebraquartz \u200b" + previewSecret,
		"zero-width inside":       "zebraquartz " + previewSecret[:20] + "\u200b" + previewSecret[20:],
		"escape then cross":       "zebraquartz " + pad[:150] + "\x1b[ " + previewSecret,
		"bel before and crossing": "zebraquartz " + pad[:150] + "\a" + previewSecret,
	}
	for name, prompt := range cases {
		t.Run(name, func(t *testing.T) {
			home, _ := recallHome(t, 1)
			native := "aaaaaaaa-bbbb-4ccc-8ddd-000000000001"
			writePromptSession(t, home, native, prompt)
			if _, stderr, code := runAgentDeck(t, home, "recall", "backfill", "--json"); code != 0 {
				t.Fatalf("backfill: %s", stderr)
			}
			search, stderr, code := runAgentDeck(t, home, "recall", "search", "zebraquartz", "--json")
			if code != 0 {
				t.Fatalf("search: %s", stderr)
			}
			show, stderr, code := runAgentDeck(t, home, "recall", "show", native, "--tier", "card", "--json")
			if code != 0 {
				t.Fatalf("show: %s", stderr)
			}
			sess, stderr, code := runAgentDeck(t, home, "recall", "sessions", "--json")
			if code != 0 {
				t.Fatalf("sessions: %s", stderr)
			}
			seen := 0
			for what, out := range map[string]string{"search": search, "show": show, "sessions": sess} {
				for _, p := range previews(t, out) {
					if strings.HasPrefix(p, "zebraquartz") || strings.Contains(p, "withheld") {
						seen++
					}
					if hasPiece(p, previewSecret, 8) {
						t.Errorf("%s preview holds a >= 8 byte piece of the secret: %q", what, p)
					}
				}
			}
			if seen == 0 {
				t.Fatalf("no preview of the test session in the output (vacuous):\n%s\n%s", show, sess)
			}
		})
	}
}
