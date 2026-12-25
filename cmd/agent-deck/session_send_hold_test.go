package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/testutil"
)

// hermesStandIn draws the input box of Hermes 0.21.7 at 80 columns, at rest or
// in a turn (the file "turn" exists), logs what is submitted at rest to "got"
// and any key that arrives during a turn to "stray".
const hermesStandIn = `#!/bin/bash
cd "$HERMES_STAND_IN" || exit 1
stty -echo -icanon min 1 2>/dev/null
printf '\e[?2004h'
rule=$(printf '─%.0s' $(seq 80)); buf= shown= esc=
while :; do
  if [ -e turn ]; then icon='☤ ' clock='⏱ 4s'; else icon= clock='⏲ 0s'; fi
  if [ "$shown" != "$clock|$buf" ]; then
    shown="$clock|$buf"
    printf '\e[2J\e[H\n ☤ lab │ 2/200K │ 0%% │ 9s │ %s\n%s\n%s❯ %s\n%s\n' "$clock" "$rule" "$icon" "$buf" "$rule"
  fi
  IFS= read -rsn1 -t 0.1 c || continue
  [ ! -e turn ] || printf x >> stray
  if [ -n "$esc" ]; then case $c in '~') esc= ;; esac; continue; fi
  case $c in
    $'\e') esc=1 ;;
    '') printf '%s\n' "$buf" >> got; buf= ;;
    *) buf=$buf$c ;;
  esac
done
`

func TestSendToAWorkingHermesIsHeld(t *testing.T) {
	parallelSubprocessTest(t)
	var rows testutil.Rows
	rows.Add("in a turn", sendToAWorkingHermesIsHeld)
	rows.Add("behind a message left there", waitingSendBehindALeftHermesMessage)
	rows.Add("in a background task", hermesTaskHoldsAMessage)
	rows.Run(t, 3)
}

// A message to a working Hermes waits in the queue, also with --no-wait, and
// goes out after the turn: in order, each once.
func sendToAWorkingHermesIsHeld(t *testing.T) {
	skipIfNoTmuxBinaryCLI(t)
	home, lab := t.TempDir(), t.TempDir()
	bin := filepath.Join(home, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "hermes"), []byte(hermesStandIn), 0o755); err != nil {
		t.Fatal(err)
	}
	// Its own tmux server: one that runs already would start the stand-in
	// without our environment. A short path, for the socket.
	sockets, err := os.MkdirTemp("/tmp", "ht")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockets) })
	extra := []string{
		"TMUX_TMPDIR=" + sockets,
		"AGENTDECK_SEND_WORKER_POLL=200ms", "AGENTDECK_SEND_RETRY_BACKOFF_MAX=500ms", "AGENTDECK_SEND_LAND_WINDOW=1s",
		"HERMES_STAND_IN=" + lab, "PATH=" + bin + ":" + os.Getenv("PATH"),
	}
	run := func(args ...string) (string, string, int) { return runAgentDeckEnv(t, home, "", extra, args...) }
	must := func(args ...string) string {
		t.Helper()
		stdout, stderr, code := run(args...)
		if code != 0 {
			t.Fatalf("%v: %d %s %s", args, code, stdout, stderr)
		}
		return stdout
	}
	file := func(name string) string { b, _ := os.ReadFile(filepath.Join(lab, name)); return string(b) }
	turn := func(on bool) {
		t.Helper()
		var err error
		if on {
			err = os.WriteFile(filepath.Join(lab, "turn"), nil, 0o600)
		} else {
			err = os.Remove(filepath.Join(lab, "turn"))
		}
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(500 * time.Millisecond)
	}
	project := filepath.Join(home, "proj")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	var added struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(must("add", "-t", "h", "-c", "hermes", "--no-parent", "--json", project)), &added); err != nil {
		t.Fatal(err)
	}
	must("session", "start", added.ID)
	t.Cleanup(func() { _, _, _ = run("session", "stop", added.ID) })
	time.Sleep(time.Second)

	must("session", "send", added.ID, "at rest", "--no-wait")
	if got := file("got"); got != "at rest\n" {
		t.Fatalf("a message at rest was not typed at once: %q", got)
	}

	hold := func(text string) string {
		t.Helper()
		var held struct {
			sendRecordJSON
			Held     string `json:"held"`
			Delivery string `json:"delivery"`
		}
		out := must("session", "send", added.ID, text, "--no-wait", "--json")
		if err := json.Unmarshal([]byte(out), &held); err != nil || held.State != "queued" || held.Delivery != "queued" || held.Held != "a turn is running" {
			t.Fatalf("held send: %v %s", err, out)
		}
		return held.SendID
	}
	delivered := func(want string) {
		t.Helper()
		for end := time.Now().Add(30 * time.Second); file("got") != want && time.Now().Before(end); {
			time.Sleep(200 * time.Millisecond)
		}
		time.Sleep(time.Second)
		if got, stray := file("got"), file("stray"); got != want || stray != "" {
			t.Fatalf("delivered %q, want %q; keys in a turn %q\n%s", got, want, stray, must("session", "queue", "list", added.ID))
		}
	}

	// A message to a working Hermes waits; what comes right after the turn
	// does not overtake it.
	turn(true)
	hold("held 1")
	hold("held 2")
	if out := must("session", "send", added.ID, "held 3", "--no-wait"); !strings.Contains(out, "goes out when Hermes is done (a turn is running)") {
		t.Errorf("the answer does not say what happens: %s", out)
	}
	// What a timer sends is not queued, so nothing piles up.
	if _, _, code := runAgentDeckEnv(t, home, "", append(extra, session.MachineSendEnv+"=1"), "session", "send", added.ID, "wake up", "--no-wait", "--no-tag", "-q"); code != session.WakeRefusedExitCode {
		t.Errorf("wake line: exit %d, want %d", code, session.WakeRefusedExitCode)
	}
	if out := must("session", "send", added.ID, "[HEARTBEAT] beat", "--no-wait", "--require-input-prompt", "--json"); !strings.Contains(out, `"skipped": true`) {
		t.Errorf("heartbeat: %s", out)
	}
	if _, stderr, code := runAgentDeckEnv(t, home, "", append(extra, session.UnattendedSendEnv+"=1"), "session", "send", added.ID, "order", "--no-wait", "--require-input-prompt"); code != 1 || !strings.Contains(stderr, "Hermes is working (a turn is running), nothing was typed; use --queue or try again when it is done") {
		t.Errorf("standing order: exit %d, %s", code, stderr)
	}
	time.Sleep(1500 * time.Millisecond)
	if got, stray := file("got"), file("stray"); got != "at rest\n" || stray != "" {
		t.Fatalf("typed during the turn: got %q, keys %q", got, stray)
	}
	if list := must("session", "queue", "list", added.ID); !strings.Contains(list, "waits: a turn is running in this session, for ") {
		t.Errorf("the queue does not say why it waits, and for how long:\n%s", list)
	}
	if err := os.Remove(filepath.Join(lab, "turn")); err != nil {
		t.Fatal(err)
	}
	must("session", "send", added.ID, "after", "--no-wait")
	delivered("at rest\nheld 1\nheld 2\nheld 3\nafter\n")

	// The session stops while a message waits: it failed, and is not typed
	// into what runs there next.
	turn(true)
	id := hold("held 4")
	must("session", "stop", added.ID)
	state := ""
	for end := time.Now().Add(20 * time.Second); !strings.Contains(state, `"failed"`) && time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		state, _, _ = run("session", "send-status", id, "--json")
	}
	if !strings.Contains(state, `"failed"`) || !strings.Contains(state, "target not running") {
		t.Errorf("after the stop: %s", state)
	}
	turn(false)
	must("session", "start", added.ID)
	time.Sleep(2 * time.Second)
	delivered("at rest\nheld 1\nheld 2\nheld 3\nafter\n")
}
