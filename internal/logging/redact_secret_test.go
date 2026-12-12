package logging

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A registered secret (the generated web owner token) is replaced in every
// record before it reaches debug.log or the ring buffer, whichever component
// logs it and whether it was registered before or after Init.
func TestRedactSecret_DebugLogAndRingBuffer(t *testing.T) {
	const early = "a1b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0e1f2"
	const late = "f0e1d2c3b4a5f6e7d8c9b0a1f2e3d4c5b6a7f8e9d0c1b2a3f4e5d6c7b8a9f0e1"
	RedactSecret(early)
	Shutdown()
	dir := t.TempDir()
	Init(Config{LogDir: dir, Level: "debug", Debug: true})
	defer Shutdown()
	RedactSecret(late)
	RedactSecret("short") // too short to be a secret worth hiding: ignored

	ForComponent(CompUI).Error("ui_error", "err", "open /?token="+early+"; and "+late)
	ForComponent(CompWeb).Info("plain", "word", "short")

	dump := filepath.Join(t.TempDir(), "ring.log")
	if err := DumpRingBuffer(dump); err != nil {
		t.Fatal(err)
	}
	Shutdown()
	for _, p := range []string{filepath.Join(dir, "debug.log"), dump} {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		s := string(data)
		if strings.Contains(s, early) || strings.Contains(s, late) {
			t.Fatalf("%s holds a registered secret: %s", filepath.Base(p), s)
		}
		if !strings.Contains(s, "/?token=<redacted>; and <redacted>") || !strings.Contains(s, `"word":"short"`) {
			t.Fatalf("%s = %s, want both secrets redacted and short values kept", filepath.Base(p), s)
		}
	}
}
