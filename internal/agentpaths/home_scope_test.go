package agentpaths

import (
	"strings"
	"testing"
)

func TestHomeDigest_Is64BitsHex(t *testing.T) {
	d := HomeDigest("/srv/deck")
	if len(d) != 16 || strings.Trim(d, "0123456789abcdef") != "" {
		t.Fatalf("HomeDigest = %q, want 16 lowercase hex chars", d)
	}
	if HomeDigest("/srv/deck2") == d {
		t.Fatal("distinct homes share a digest")
	}
}

func TestHomeSocketName(t *testing.T) {
	t.Setenv(HomeEnv, "")
	if name, ok := HomeSocketName(); ok || name != "" {
		t.Fatalf("unset: HomeSocketName = %q, %v", name, ok)
	}
	t.Setenv(HomeEnv, "rel/deck")
	if _, ok := HomeSocketName(); ok {
		t.Fatal("relative value must be ignored")
	}
	t.Setenv(HomeEnv, "/srv/deck/")
	name, ok := HomeSocketName()
	if !ok || name != HomeSocketPrefix+HomeDigest("/srv/deck") {
		t.Fatalf("HomeSocketName = %q, %v", name, ok)
	}
}

func TestDefaultDeckOnly(t *testing.T) {
	t.Setenv(HomeEnv, "")
	if err := DefaultDeckOnly("conductor setup"); err != nil {
		t.Fatalf("unset: %v", err)
	}
	t.Setenv(HomeEnv, "/srv/deck")
	err := DefaultDeckOnly("conductor setup")
	if err == nil || !strings.Contains(err.Error(), "conductor setup") || !strings.Contains(err.Error(), HomeEnv) {
		t.Fatalf("set: err = %v", err)
	}
}

func TestDisplayPath_EscapesControlChars(t *testing.T) {
	if got := DisplayPath("/srv/deck home"); got != "/srv/deck home" {
		t.Fatalf("printable path changed: %q", got)
	}
	got := DisplayPath("/srv/a\nb\x1b[2J")
	if strings.ContainsAny(got, "\n\x1b") {
		t.Fatalf("control chars kept: %q", got)
	}
}
