package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Exercise both list adapters, all profiles and status counts in separate
// processes. The fixture has a synthetic profile and a fake tmux on PATH.
func TestStatusPollChild(t *testing.T) {
	if os.Getenv("AGENT_DECK_TASK6_HELPER_PROCESS") != "1" || os.Getenv("TEST_POLL_DIR") == "" {
		return
	}
	statusPollPressure = func() bool {
		psi := "some avg10=0.00 avg60=2.00 avg300=0.50 total=300"
		if os.Getenv("TEST_POLL_PHASE") == "pressure" {
			psi = "some avg10=15.00 avg60=2.00 avg300=0.50 total=300"
		}
		return highMemoryPressure(psi)
	}
	switch os.Getenv("TEST_POLL_KIND") {
	case "exit":
		release, _ := beginStatusPoll("default", false, false)
		defer release()
		os.Exit(42) // skip cleanup deliberately, as when a process dies
	case "status":
		handleStatus("default", []string{"--json"})
	case "legacy":
		handleList("default", []string{"--json", "--stats"})
	case "all":
		cliList("default", []string{"--all", "--json"})
	case "verbose":
		handleStatus("default", []string{"--json", "--verbose"})
	default:
		cliList("default", []string{"--json", "--stats"})
	}
	os.Exit(0)
}

func TestStatusPollBurst(t *testing.T) {
	sb, env, _ := sessionFixture(t, "codex")
	shim := filepath.Join(sb.ShimDir, "tmux")
	data, err := os.ReadFile(shim)
	if err != nil {
		t.Fatal(err)
	}
	// The first probe from each child announces its entry, then waits for
	// all the other children to be admitted or turned away. Count processes,
	// not tmux calls. The loop is bounded even when the test aborts.
	prefix := `#!/bin/sh
: > "$TEST_POLL_DIR/$TEST_POLL_ID"
n=0
while [ ! -f "$TEST_POLL_DIR.release" ] && [ "$n" -lt 500 ]; do
 sleep 0.02
 n=$((n+1))
done
`
	if err := os.WriteFile(shim, append([]byte(prefix), data...), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		phase string
		want  int
	}{{"normal", 4}, {"pressure", 1}, {"recovery", 4}} {
		t.Run(tc.phase, func(t *testing.T) {
			dir := t.TempDir()
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			const burst = 8
			type result struct {
				err            error
				stdout, stderr bytes.Buffer
			}
			done := make(chan *result, burst)
			for n := 0; n < burst; n++ {
				kind := []string{"list", "status", "all", "legacy", "verbose"}[n%5]
				cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStatusPollChild$")
				cmd.Env = append(env[:len(env):len(env)], "AGENT_DECK_TASK6_HELPER_PROCESS=1", "TEST_POLL_DIR="+dir,
					"TEST_POLL_KIND="+kind, "TEST_POLL_PHASE="+tc.phase, fmt.Sprintf("TEST_POLL_ID=%d", n))
				go func() {
					r := new(result)
					cmd.Stdout, cmd.Stderr = &r.stdout, &r.stderr
					r.err = cmd.Run()
					done <- r
				}()
			}
			busy := 0
			for {
				entries, err := os.ReadDir(dir)
				if err != nil {
					t.Fatal(err)
				}
				if len(entries)+busy == burst {
					break
				}
				select {
				case r := <-done:
					if r.err != nil || !bytes.Contains(r.stderr.Bytes(), []byte("stored")) {
						t.Fatalf("expected stored reply, got %v %s", r.err, r.stderr.String())
					}
					checkPollReply(t, r.stdout.Bytes(), true)
					busy++
				case <-ctx.Done():
					t.Fatal("poll backlog did not drain")
				case <-time.After(10 * time.Millisecond):
				}
			}
			if err := os.WriteFile(dir+".release", nil, 0600); err != nil {
				t.Fatal(err)
			}
			t.Logf("%s: requests=%d simultaneous live checks=%d stored=%d", tc.phase, burst, burst-busy, busy)
			for n := busy; n < burst; n++ {
				r := <-done
				checkPollReply(t, r.stdout.Bytes(), false)
				if r.err != nil || !json.Valid(r.stdout.Bytes()) {
					t.Fatalf("poll failed: %v, stderr %s", r.err, r.stderr.String())
				}
			}
			if burst-busy != tc.want {
				t.Errorf("want %d simultaneous checks", tc.want)
			}
		})
	}
}

func TestStatusPollExitReleasesLocks(t *testing.T) {
	_, env, _ := sessionFixture(t, "codex")
	for range 2 {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestStatusPollChild$")
		cmd.Env = append(env[:len(env):len(env)], "AGENT_DECK_TASK6_HELPER_PROCESS=1", "TEST_POLL_DIR="+t.TempDir(), "TEST_POLL_PHASE=pressure", "TEST_POLL_KIND=exit")
		if e, ok := cmd.Run().(*exec.ExitError); !ok || e.ExitCode() != 42 {
			t.Fatalf("holder failed to acquire all slots: %v", e)
		}
	}
}

func TestStatusPollDrain(t *testing.T) {
	dir := t.TempDir()
	first, err := tryStatusPoll(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	second, err := tryStatusPoll(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	first()
	if release, err := tryStatusPoll(dir, true); err == nil {
		release()
		t.Fatal("pressure check admitted before existing checks drained")
	}
	second()
	release, err := tryStatusPoll(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	release()
}

func checkPollReply(t *testing.T, data []byte, stored bool) {
	t.Helper()
	var status struct{ Total int }
	var rows []struct {
		ID     string
		Status string
	}
	if bytes.HasPrefix(bytes.TrimSpace(data), []byte("[")) {
		if err := json.Unmarshal(data, &rows); err != nil || len(rows) == 0 || rows[0].ID == "" || rows[0].Status == "" {
			t.Fatalf("old list reader: %v %s", err, data)
		}
	} else if err := json.Unmarshal(data, &status); err != nil || status.Total < 1 {
		t.Fatalf("old status reader: %v %s", err, data)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, data); err != nil || bytes.Contains(compact.Bytes(), []byte(`"live":false`)) != stored {
		t.Fatalf("wrong freshness: %s", data)
	}
}
