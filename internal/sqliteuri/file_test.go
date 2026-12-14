package sqliteuri

import "testing"

func TestFile(t *testing.T) {
	for path, want := range map[string]string{
		"//tmp/x/state.db":      "file:/tmp/x/state.db",
		"/team?one/state.db":    "file:/team%3Fone/state.db",
		"/team#two/state.db":    "file:/team%23two/state.db",
		"team%20three/state.db": "file:team%2520three/state.db",
	} {
		if got := File(path); got != want {
			t.Errorf("File(%q) = %q, want %q", path, got, want)
		}
	}
}
