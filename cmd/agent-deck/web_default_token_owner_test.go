package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A token file another user owns is refused: that user put the token there
// and knows it, even when the file is 0600. A test cannot chown a file to
// another user without root, so it makes agent-deck believe it runs as
// another uid instead.
func TestWebDefaultToken_RefusesFileOwnedByAnotherUser(t *testing.T) {
	withTempHomeAndConfig(t, "")
	path := webTokenFileForTest(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	const good = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	if err := os.WriteFile(path, []byte(good+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	prev := webTokenOwnerUID
	webTokenOwnerUID = func() int { return os.Geteuid() + 1 }
	t.Cleanup(func() { webTokenOwnerUID = prev })

	_, err := buildWebServer("test-profile", []string{"--listen", "127.0.0.1:0"}, emptyMenuData{}, noopMutator{})
	if err == nil || !strings.Contains(err.Error(), "owned by another user") || !strings.Contains(err.Error(), path) {
		t.Fatalf("err = %v, want a refusal naming %s as owned by another user", err, path)
	}
	if strings.Contains(err.Error(), good) {
		t.Fatal("refusal echoed the token")
	}
	if got := readWebTokenFileForTest(t, path); got != good {
		t.Fatal("the refused file was changed; it must be left alone")
	}

	// The same file is used once it is the user's own.
	webTokenOwnerUID = prev
	token, err := loadOrCreateWebTokenAt(path)
	if err != nil || token != good {
		t.Fatalf("own file: token %d chars, err %v; want the file's token", len(token), err)
	}
}
