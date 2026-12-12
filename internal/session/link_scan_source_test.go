package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeLinkSourceFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// LinkScanSourceFor finds the native record of a local Gemini, Pi
// or OpenCode session from its stored identity, so the link scanner reads
// it; a session with no identity, a remote one or one whose record is
// missing or ambiguous has none.
func TestLinkScanSourceFor(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	project := filepath.Join(home, "project")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	geminiConfigDirOverride = filepath.Join(home, ".gemini")
	t.Cleanup(func() { geminiConfigDirOverride = "" })

	t.Run("gemini", func(t *testing.T) {
		const id = "4d8fcb4d-1111-2222-3333-444455556666"
		chats := GetGeminiSessionsDir(project)
		want := filepath.Join(chats, "session-2026-12-01T10-00-4d8fcb4d.json")
		writeLinkSourceFile(t, want, `{"sessionId":"`+id+`","projectHash":"x","messages":[]}`)
		// Same 8-character prefix, another session: never picked.
		writeLinkSourceFile(t, filepath.Join(chats, "session-2026-12-02T10-00-4d8fcb4d.json"),
			`{"sessionId":"4d8fcb4d-9999-9999-9999-999999999999","projectHash":"x","messages":[]}`)
		inst := &Instance{ID: "g1", Tool: "gemini", ProjectPath: project, GeminiSessionID: id}
		src, ok := LinkScanSourceFor(inst)
		if !ok || src.Tool != "gemini" || src.Path != want {
			t.Fatalf("LinkScanSourceFor(gemini) = %+v, %v; want %s", src, ok, want)
		}
		if _, ok := LinkScanSourceFor(&Instance{ID: "g2", Tool: "gemini", ProjectPath: project}); ok {
			t.Fatal("a Gemini session without a session id has a source")
		}
		remote := &Instance{ID: "g3", Tool: "gemini", ProjectPath: project, GeminiSessionID: id, SSHHost: "box"}
		if _, ok := LinkScanSourceFor(remote); ok {
			t.Fatal("a remote Gemini session has a local source")
		}
	})

	t.Run("gemini chat in another project dir", func(t *testing.T) {
		const id = "aaaabbbb-1111-2222-3333-444455556666"
		want := filepath.Join(home, ".gemini", "tmp", "otherhash", "chats", "session-2026-12-01T10-00-aaaabbbb.json")
		writeLinkSourceFile(t, want, `{"sessionId":"`+id+`","messages":[]}`)
		src, ok := LinkScanSourceFor(&Instance{ID: "g4", Tool: "gemini", ProjectPath: project, GeminiSessionID: id})
		if !ok || src.Path != want {
			t.Fatalf("LinkScanSourceFor(gemini, moved) = %+v, %v; want %s", src, ok, want)
		}
	})

	t.Run("pi", func(t *testing.T) {
		inst := &Instance{ID: "pi-links", Tool: "pi", ProjectPath: project}
		want := writePiSessionDoc(t, home, inst.ID, "2026-12-01T00-00-00-000Z_a.jsonl", "pi-a", project)
		src, ok := LinkScanSourceFor(inst)
		if !ok || src.Tool != "pi" || src.Path != want {
			t.Fatalf("LinkScanSourceFor(pi) = %+v, %v; want %s", src, ok, want)
		}
	})

	t.Run("hermes is not scanned", func(t *testing.T) {
		inst := &Instance{ID: "h1", Tool: "hermes", ProjectPath: project, HermesSessionID: "20261201_100000_abcdef"}
		writeLinkSourceFile(t, filepath.Join(home, ".hermes", "state.db"), "store")
		if src, ok := LinkScanSourceFor(inst); ok {
			t.Fatalf("LinkScanSourceFor(hermes) = %+v, want none", src)
		}
	})

	t.Run("opencode", func(t *testing.T) {
		storage := filepath.Join(home, ".local", "share", "opencode", "storage")
		want := filepath.Join(storage, "session", "proj1", "ses_A.json")
		writeLinkSourceFile(t, want, `{"id":"ses_A"}`)
		inst := &Instance{ID: "o1", Tool: "opencode", ProjectPath: project, OpenCodeSessionID: "ses_A"}
		src, ok := LinkScanSourceFor(inst)
		if !ok || src.Tool != "opencode" || src.Path != want {
			t.Fatalf("LinkScanSourceFor(opencode) = %+v, %v; want %s", src, ok, want)
		}
		for _, bad := range []string{"", "../ses_A", "ses_*"} {
			if _, ok := LinkScanSourceFor(&Instance{ID: "o2", Tool: "opencode", ProjectPath: project, OpenCodeSessionID: bad}); ok {
				t.Fatalf("OpenCode session id %q has a source", bad)
			}
		}
	})

	t.Run("claude and shell are not this resolver's", func(t *testing.T) {
		for _, tool := range []string{"claude", "codex", "shell"} {
			if _, ok := LinkScanSourceFor(&Instance{ID: "x", Tool: tool, ProjectPath: project}); ok {
				t.Fatalf("LinkScanSourceFor(%s) returned a source", tool)
			}
		}
	})
}

// Gemini: a session id is resolved only to a chat document that is a
// regular file reached without symlinks inside the Gemini tmp dir; the
// fallback outside the session's own project dir accepts the id only when
// one other project dir holds it; with several chat files of one id in a
// dir the newest is the one scanned (a documented limit).
func TestLinkScanSourceGeminiStrict(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	project := filepath.Join(home, "project")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	geminiConfigDirOverride = filepath.Join(home, ".gemini")
	t.Cleanup(func() { geminiConfigDirOverride = "" })
	tmp := filepath.Join(home, ".gemini", "tmp")
	doc := func(id string) string { return `{"sessionId":"` + id + `","messages":[]}` }

	t.Run("two project dirs claim the id", func(t *testing.T) {
		const id = "11112222-1111-2222-3333-444455556666"
		writeLinkSourceFile(t, filepath.Join(tmp, "hashA", "chats", "session-2026-12-01T10-00-11112222.json"), doc(id))
		writeLinkSourceFile(t, filepath.Join(tmp, "hashB", "chats", "session-2026-12-01T10-00-11112222.json"), doc(id))
		if src, ok := LinkScanSourceFor(&Instance{ID: "g", Tool: "gemini", ProjectPath: project, GeminiSessionID: id}); ok {
			t.Fatalf("ambiguous fallback resolved to %s", src.Path)
		}
	})

	t.Run("chats dir symlinked out of the Gemini dir", func(t *testing.T) {
		const id = "33334444-1111-2222-3333-444455556666"
		outside := filepath.Join(t.TempDir(), "chats")
		writeLinkSourceFile(t, filepath.Join(outside, "session-2026-12-01T10-00-33334444.json"), doc(id))
		if err := os.MkdirAll(filepath.Join(tmp, "hashC"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(tmp, "hashC", "chats")); err != nil {
			t.Fatal(err)
		}
		if src, ok := LinkScanSourceFor(&Instance{ID: "g", Tool: "gemini", ProjectPath: project, GeminiSessionID: id}); ok {
			t.Fatalf("resolved through a symlinked chats dir to %s", src.Path)
		}
	})

	t.Run("chat file is a symlink", func(t *testing.T) {
		const id = "55556666-1111-2222-3333-444455556666"
		outside := filepath.Join(t.TempDir(), "x.json")
		writeLinkSourceFile(t, outside, doc(id))
		chats := GetGeminiSessionsDir(project)
		if err := os.MkdirAll(chats, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(chats, "session-2026-12-01T10-00-55556666.json")); err != nil {
			t.Fatal(err)
		}
		if src, ok := LinkScanSourceFor(&Instance{ID: "g", Tool: "gemini", ProjectPath: project, GeminiSessionID: id}); ok {
			t.Fatalf("resolved to a symlinked chat file %s", src.Path)
		}
	})

	t.Run("several chat files of one id: the newest", func(t *testing.T) {
		const id = "77778888-1111-2222-3333-444455556666"
		chats := GetGeminiSessionsDir(project)
		older := filepath.Join(chats, "session-2026-12-01T10-00-77778888.json")
		newer := filepath.Join(chats, "session-2026-12-02T10-00-77778888.json")
		writeLinkSourceFile(t, older, doc(id))
		writeLinkSourceFile(t, newer, doc(id))
		old := time.Now().Add(-time.Hour)
		if err := os.Chtimes(older, old, old); err != nil {
			t.Fatal(err)
		}
		src, ok := LinkScanSourceFor(&Instance{ID: "g", Tool: "gemini", ProjectPath: project, GeminiSessionID: id})
		if !ok || src.Path != newer {
			t.Fatalf("got %+v, %v; want the newest %s", src, ok, newer)
		}
	})
}
