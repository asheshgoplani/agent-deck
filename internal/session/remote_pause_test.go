package session

import (
	"context"
	"testing"
)

func TestRemotePauseSkipsScheduledWork(t *testing.T) {
	withTempHomeAndConfig(t, `
[remotes.sleeping]
host = "sleeping.example"
paused = true
talkback_interval_secs = 30
[remotes.live]
host = "live.example"
talkback_interval_secs = 30
`)
	cfg, err := LoadUserConfig()
	if err != nil {
		t.Fatal(err)
	}
	if got := configuredTalkbackRemotes(); len(got) != 1 || got["live"].TalkbackIntervalSecs != 30 {
		t.Errorf("scheduled talkback = %v, want only live", got)
	}
	ctx := context.Background()
	got := NudgeRemotes(ctx, cfg.Remotes, nil, NudgeRemoteOptions{
		NewRunner: func(name string, _ RemoteConfig) RemoteNudger {
			if name != "live" {
				t.Errorf("unexpected nudge runner for %s", name)
			}
			return &fakeNudger{}
		},
	})
	if len(got) != 1 || got[0].Name != "live" {
		t.Errorf("nudges = %v, want only live", got)
	}
	scanner := NewRemoteFleetScanner()
	scanner.newRunner = func(name string, _ RemoteConfig) remoteFleetRunner {
		if name != "live" {
			t.Errorf("unexpected fleet runner for %s", name)
		}
		return fakeFleetRemoteRunner{}
	}
	scanner.refreshOnce(ctx)
	if rows := scanner.Snapshot().Remotes; len(rows) != 1 || rows[0].Name != "live" {
		t.Errorf("fleet = %v, want only live", rows)
	}
	if len(cfg.Remotes) != 2 {
		t.Error("polling mutated the cached config")
	}
}
