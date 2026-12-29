package session

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSwitchTranscriptMovedSource(t *testing.T) {
	first := transcriptBody(keysSID, octTwo, 1, "first")
	last := transcriptBody(keysSID, octOne, 2, "later")
	for _, tc := range []struct{ name, live, configured, want string }{
		{"older configured", first + last, first, first + last},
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
			inst, storage := f.instance(t, keysSID)
			saved := nativeSwitchLiveOffAccount
			t.Cleanup(func() { nativeSwitchLiveOffAccount = saved })
			running := true
			nativeSwitchRunning = func(*Instance) bool { return running }
			nativeSwitchStop = func(*Instance) error {
				running = false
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

func TestSwitchTranscriptMovedSourceGuards(t *testing.T) {
	f := newSwitchKeysFixture(t)
	inst, _ := f.instance(t, keysSID)
	first := transcriptBody(keysSID, octOne, 1, "first")
	last := transcriptBody(keysSID, octTwo, 1, "last")
	live := f.write(t, "old", f.keys[0], keysSID, first+last)
	moved := movedClaudeSource{root: filepath.Join(f.home, ".claude-old", "projects"), id: keysSID}
	shared := filepath.Join(f.home, ".claude-work")
	choice, err := moved.selectCopy(inst, shared, shared)
	require.NoError(t, err)
	require.Empty(t, choice.SharedProjectsRoot, "staging must still run from the old store")
	require.Equal(t, live, choice.Chosen.Path)

	// Simulate destination creation after selection but before taking the install lock.
	dst := f.write(t, "work", f.keys[0], keysSID, first)
	_, err = installSwitchArtifact(live, dst, choice.Chosen.SHA256, true, true)
	require.ErrorContains(t, err, dst)
	require.Equal(t, first, readFile(t, dst))
	require.Equal(t, first+last, readFile(t, live))

	// An older stat cannot authorize a slice of a shorter read.
	stale := choice.Chosen
	stale.Size++
	_, err = readRefreshTranscript(stale)
	require.Error(t, err)
}
