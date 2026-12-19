package main

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func TestRemoteListSkipsPausedProbe(t *testing.T) {
	setupRemoteListJSONTest(t)
	path, err := session.GetUserConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`[remotes.lab]
host = "lab.example"
paused = true
[remotes.live]
host = "live.example"
`), 0o600); err != nil {
		t.Fatal(err)
	}
	prev := remoteProbeRunner
	var probes []string
	remoteProbeRunner = func(name string, _ session.RemoteConfig) remoteProber {
		probes = append(probes, name)
		return &stubTimerRemote{found: true, version: "1.16.45"}
	}
	t.Cleanup(func() { remoteProbeRunner = prev })

	out := captureStdout(t, func() { handleRemoteList([]string{"--check", "--json"}) })
	if len(probes) != 1 || probes[0] != "live" {
		t.Errorf("probed %v, want only live", probes)
	}
	if !strings.Contains(out, `"paused": true`) || !strings.Contains(out, `"name": "lab"`) {
		t.Errorf("missing paused remote in JSON: %s", out)
	}
	if text := captureStdout(t, func() { handleRemoteList(nil) }); !strings.Contains(text, "paused") {
		t.Errorf("missing paused label: %s", text)
	}
}

func TestRemotePauseResumeCLI(t *testing.T) {
	bin := goldensBinary(t)
	home, env := goldensSandbox(t)
	run := func(args ...string) string {
		t.Helper()
		out, stderr, code := runGoldensStreamsIn(t, bin, env, home, append([]string{"remote"}, args...))
		if code != 0 {
			t.Fatalf("remote %v exited %d: %s %s", args, code, out, stderr)
		}
		t.Logf("remote %v: %s", args, out)
		return out
	}
	before := run("list", "--json")
	for range 2 {
		run("pause", "golden-remote")
		if out := run("list", "--retry", "--json"); !strings.Contains(out, `"paused": true`) || !strings.Contains(out, "golden@remote.invalid") {
			t.Fatalf("pause lost after retry: %s", out)
		}
	}
	if got := strings.TrimSpace(run("sessions", "--json")); got != "[]" {
		t.Fatalf("paused fleet sessions = %s", got)
	}
	for range 2 {
		run("resume", "golden-remote")
		if got := run("list", "--json"); got != before {
			t.Fatalf("resume changed remote: %s, want %s", got, before)
		}
	}
}

func TestRemotePauseResumeConcurrentCLI(t *testing.T) {
	bin := goldensBinary(t)
	home, env := goldensSandbox(t)
	path, err := session.GetUserConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	const start = `[remotes.a]
host = "a.example"
[remotes.b]
host = "b.example"
paused = true
`
	if err := os.WriteFile(path, []byte(start), 0o600); err != nil {
		t.Fatal(err)
	}
	// Queue both CLI writers behind a third edit. Even if they both read
	// the initial config at startup, neither may save that stale snapshot.
	lock, err := session.AcquireConfigFileLock(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var cmds []*exec.Cmd
	finish := func() {
		lock.Release()
		for _, cmd := range cmds {
			if err := cmd.Wait(); err != nil {
				t.Errorf("%v: %v", cmd.Args, err)
			}
		}
		cmds = nil
	}
	defer finish()
	for _, args := range [][]string{{"remote", "pause", "a"}, {"remote", "resume", "b"}} {
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir, cmd.Env = home, env
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, cmd)
	}
	time.Sleep(500 * time.Millisecond)
	if err := os.WriteFile(path, []byte(start+"[remotes.c]\nhost = \"c.example\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	finish()
	var got struct {
		Remotes map[string]struct {
			Host   string
			Paused bool
		}
	}
	if _, err := toml.DecodeFile(path, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Remotes) != 3 || !got.Remotes["a"].Paused || got.Remotes["b"].Paused || got.Remotes["c"].Host != "c.example" {
		t.Fatalf("concurrent pause or resume lost an update: %+v", got.Remotes)
	}
}
