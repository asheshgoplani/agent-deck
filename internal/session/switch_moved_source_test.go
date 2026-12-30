package session

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSwitchTranscriptMovedSource(t *testing.T) {
	first := transcriptBody(keysSID, octTwo, 1, "first")
	last := transcriptBody(keysSID, octOne, 2, "later")
	for _, tc := range []struct{ name, live, configured, want string }{
		{"older configured", first + last, first, first + last},
		{"shared configured", first + last, "", first + last},
		{"late destination", first + last, first, ""},
		{"older live", first, first + last, first + last},
		{"missing configured", first + last, "", first + last},
		{"flush", first, first, first + last},
		{"destination", first + last, first, ""},
		{"rollback", first + last, first, ""},
		{"fork", first + last, last, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSwitchKeysFixture(t)
			live := f.write(t, "old", f.keys[0], keysSID, tc.live)
			configured := f.path("personal", f.keys[0], keysSID)
			if tc.configured != "" {
				f.write(t, "personal", f.keys[0], keysSID, tc.configured)
			}
			if tc.name == "destination" {
				f.write(t, "work", f.keys[0], keysSID, first)
			}
			if tc.name == "shared configured" {
				f.cfg.Profiles["personal"] = f.cfg.Profiles["work"]
			}
			inst, storage := f.instance(t, keysSID)
			saved := nativeSwitchLiveOffAccount
			t.Cleanup(func() { nativeSwitchLiveOffAccount = saved })
			running := true
			nativeSwitchRunning = func(*Instance) bool { return running }
			nativeSwitchStop = func(*Instance) error {
				running = false
				if tc.name == "late destination" {
					f.write(t, "work", f.keys[0], keysSID, first)
				}
				if tc.name == "rollback" {
					tc.live = first
					f.write(t, "old", f.keys[0], keysSID, tc.live)
				}
				if tc.name == "flush" {
					tc.live += last
					f.write(t, "old", f.keys[0], keysSID, tc.live)
				}
				return nil
			}
			nativeSwitchLiveOffAccount = func(*Instance, string) string {
				if running {
					return filepath.Join(f.home, ".claude-old")
				}
				return ""
			}
			_, err := SwitchAccount(f.cfg, inst, "work", AccountSwitchOptions{Storage: storage, NoRestart: true, ArchiveDestination: tc.name == "destination"})
			require.Equal(t, tc.live, readFile(t, live))
			if tc.configured != "" {
				require.Equal(t, tc.configured, readFile(t, configured))
			}
			if tc.name == "rollback" {
				require.ErrorContains(t, err, "truncated or replaced")
				require.NoFileExists(t, f.path("work", f.keys[0], keysSID))
				return
			}
			if tc.name == "late destination" {
				dst := f.path("work", f.keys[0], keysSID)
				require.ErrorContains(t, err, dst)
				require.Equal(t, first, readFile(t, dst))
				return
			}
			if tc.want == "" {
				require.ErrorContains(t, err, live)
				if tc.name == "destination" {
					dst := f.path("work", f.keys[0], keysSID)
					require.ErrorContains(t, err, dst)
					require.Equal(t, first, readFile(t, dst))
					require.True(t, running)
					return
				}
				require.ErrorContains(t, err, configured)
				require.True(t, running)
				require.NoFileExists(t, f.path("work", f.keys[0], keysSID))
				return
			}
			require.NoError(t, err)
			f.requireInstalledEverywhere(t, "work", keysSID, tc.want)
		})
	}
}

func TestSwitchTranscriptMovedSourceStaleSize(t *testing.T) {
	f := newSwitchKeysFixture(t)
	body := transcriptBody(keysSID, octOne, 1, "first")
	live := f.write(t, "old", f.keys[0], keysSID, body)
	_, err := readRefreshTranscript(TranscriptCandidate{Path: live, Size: int64(len(body) + 1)})
	require.Error(t, err)
}

func TestSwitchMovedRollbackAndSharing(t *testing.T) {
	for _, mode := range []string{"shared", "flush conflict", "start failure"} {
		t.Run(mode, func(t *testing.T) {
			f := newSwitchKeysFixture(t)
			short := transcriptBody(keysSID, octOne, 1, "first")
			full := short + transcriptBody(keysSID, octTwo, 1, "second")
			live := f.write(t, "old", f.keys[0], keysSID, full)
			root := filepath.Join(f.home, ".claude-old", "projects")
			if mode == "shared" {
				for _, account := range []string{"work", "personal"} {
					dir := filepath.Join(f.home, ".claude-"+account)
					require.NoError(t, os.MkdirAll(dir, 0700))
					require.NoError(t, os.Symlink(root, filepath.Join(dir, "projects")))
				}
			} else {
				f.write(t, "personal", f.keys[0], keysSID, short)
			}
			if mode == "flush conflict" {
				f.write(t, "work", f.keys[0], keysSID, full)
			}
			inst, storage := f.instance(t, keysSID)
			saved := nativeSwitchLiveOffAccount
			t.Cleanup(func() { nativeSwitchLiveOffAccount = saved })
			running := true
			nativeSwitchRunning = func(*Instance) bool { return running }
			nativeSwitchLiveOffAccount = func(*Instance, string) string {
				if running {
					return filepath.Dir(root)
				}
				return ""
			}
			nativeSwitchStop = func(*Instance) error {
				running = false
				if mode == "flush conflict" {
					full += transcriptBody(keysSID, octTwo, 1, "flush")
					f.write(t, "old", f.keys[0], keysSID, full)
				}
				return nil
			}
			nativeSwitchStart = func(i *Instance) error {
				if i.Account == "personal" {
					t.Error("restarted on stale source")
				}
				return errors.New("start failed")
			}
			_, err := SwitchAccount(f.cfg, inst, "work", AccountSwitchOptions{Storage: storage, NoRestart: mode != "start failure"})
			require.Equal(t, full, readFile(t, live))
			if mode == "shared" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, root)
			require.ErrorContains(t, err, filepath.Join(f.home, ".claude-personal"))
		})
	}
}

func TestSwitchTranscriptMovedSourceRename(t *testing.T) {
	for _, mode := range []string{"gone", "empty", "appeared at stop", "link at stop", "existing prefix"} {
		t.Run(mode, func(t *testing.T) {
			f := newSwitchKeysFixture(t)
			body := transcriptBody(keysSID, octTwo, 3, "original")
			old := filepath.Join(f.home, ".claude-old")
			f.write(t, "old", f.keys[0], keysSID, body)
			require.NoError(t, os.Rename(old, filepath.Join(f.home, ".claude-personal")))
			if mode == "empty" {
				require.NoError(t, os.Mkdir(old, 0700))
			}
			if mode == "existing prefix" {
				f.write(t, "work", f.keys[0], keysSID, transcriptBody(keysSID, octTwo, 1, "original"))
			}
			inst, storage := f.instance(t, keysSID)
			saved := nativeSwitchLiveOffAccount
			t.Cleanup(func() { nativeSwitchLiveOffAccount = saved })
			running := true
			nativeSwitchRunning = func(*Instance) bool { return running }
			nativeSwitchLiveOffAccount = func(*Instance, string) string {
				if running {
					return old
				}
				return ""
			}
			nativeSwitchStop = func(*Instance) error {
				running = false
				if mode == "link at stop" {
					require.NoError(t, os.Symlink(filepath.Join(f.home, ".claude-personal"), old))
				}
				if mode == "appeared at stop" {
					f.write(t, "old", f.keys[0], keysSID, body)
				}
				return nil
			}
			_, err := SwitchAccount(f.cfg, inst, "work", AccountSwitchOptions{Storage: storage, NoRestart: true})
			if mode == "existing prefix" {
				require.ErrorContains(t, err, f.path("work", f.keys[0], keysSID))
				require.True(t, running)
				require.Equal(t, transcriptBody(keysSID, octTwo, 1, "original"), readFile(t, f.path("work", f.keys[0], keysSID)))
				return
			}
			require.False(t, running, "must reach stop: %v", err)
			require.Equal(t, body, readFile(t, f.path("personal", f.keys[0], keysSID)))
			if mode == "link at stop" {
				require.ErrorContains(t, err, "symlink")
				require.NoFileExists(t, f.path("work", f.keys[0], keysSID))
				return
			}
			if mode == "appeared at stop" {
				require.ErrorContains(t, err, old)
				require.Equal(t, body, readFile(t, f.path("old", f.keys[0], keysSID)))
				require.NoFileExists(t, f.path("work", f.keys[0], keysSID))
				return
			}
			require.NoError(t, err)
			f.requireInstalledEverywhere(t, "work", keysSID, body)
		})
	}
}

func TestMovedAccountHandoffStores(t *testing.T) {
	f := newSwitchKeysFixture(t)
	inst, _ := f.instance(t, keysSID)
	saved := nativeSwitchLiveOffAccount
	t.Cleanup(func() { nativeSwitchLiveOffAccount = saved })
	live := filepath.Join(f.home, ".claude-old")
	nativeSwitchLiveOffAccount = func(*Instance, string) string { return live }
	nativeSwitchRunning = func(*Instance) bool { return true }
	first := `{"type":"user","sessionId":"` + keysSID + `","message":{"role":"user","content":"first"}}` + "\n"
	f.write(t, "personal", f.keys[0], keysSID, first)
	_, err := ExportPortableContext(inst, ContextExportOptions{})
	require.NoError(t, err, "renamed folder")
	require.NoError(t, os.MkdirAll(live, 0700))
	_, err = ExportPortableContext(inst, ContextExportOptions{})
	require.NoError(t, err, "old directory recreated empty")
	require.NoError(t, os.Symlink(filepath.Join(f.home, ".claude-personal", "projects"), filepath.Join(live, "projects")))
	_, err = ExportPortableContext(inst, ContextExportOptions{})
	require.NoError(t, err, "shared projects link")

	f.write(t, "work", f.keys[0], keysSID, first)
	f.write(t, "personal", f.keys[0], keysSID, first+strings.Replace(first, "first", "second", 1))
	_, warning, err := MigrateClaudeAccount(inst, filepath.Join(f.home, ".claude-work"), filepath.Join(f.home, ".claude-personal"))
	require.NoError(t, err)
	require.Contains(t, warning, ".bak-")

	// A companion copy can fail after the main file has already been replaced.
	f.write(t, "personal", f.keys[0], keysSID, first+strings.Replace(first, "first", "third", 1))
	require.NoError(t, os.MkdirAll(filepath.Join(filepath.Dir(f.path("work", f.keys[0], keysSID)), keysSID), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(f.path("personal", f.keys[0], keysSID)), keysSID), []byte("blocked"), 0600))
	_, warning, err = MigrateClaudeAccount(inst, filepath.Join(f.home, ".claude-work"), filepath.Join(f.home, ".claude-personal"))
	require.ErrorContains(t, err, "copy subagent dir")
	require.Contains(t, warning, ".bak-")
	backups, err := filepath.Glob(f.path("personal", f.keys[0], keysSID) + ".bak-*")
	require.NoError(t, err)
	require.Len(t, backups, 2)
	require.Contains(t, warning, backups[1])
	require.Contains(t, readFile(t, backups[1]), "third")
}

func TestClaudeHistoryPrefixRecords(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	known := "{\"type\":\"bridge-session\"}\n"
	unknown := `{"type":"future-record"}`
	for _, tc := range []struct {
		left, right string
		want        bool
	}{
		{known + unknown, unknown, true},
		{unknown, known + unknown, true},
		{unknown, known, false},
		{unknown[:len(unknown)-1], unknown, false},
		{unknown + "\n", known + unknown + "\nmore\n", true},
	} {
		require.NoError(t, os.WriteFile(a, []byte(tc.left), 0600))
		require.NoError(t, os.WriteFile(b, []byte(tc.right), 0600))
		require.Equal(t, tc.want, claudeHistoryPrefix(a, b), "%q vs %q", tc.left, tc.right)
	}
}
