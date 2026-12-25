package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/sendqueue"
)

// A message whose queue worker died does not block a send that waits for its
// reply: it goes first, once, and the new one after the turn it starts. One
// whose time is over is not typed any more.
func TestWaitingSendBehindALeftHermesMessage(t *testing.T) {
	parallelSubprocessTest(t)
	waitingSendBehindALeftMessage(t, hermesStandIn, "a turn is running")
}

// The same while a /bg task runs, which can open a question at any time.
func TestHermesTaskHoldsAMessage(t *testing.T) {
	parallelSubprocessTest(t)
	const inTurn = "icon='☤ ' clock='⏱ 4s'"
	standIn := strings.Replace(hermesStandIn, inTurn, "icon= clock='⏲ 0s │ ▶ 1'", 1)
	if standIn == hermesStandIn {
		t.Fatal("the stand-in has changed")
	}
	waitingSendBehindALeftMessage(t, standIn, "a background task is running")
}

func waitingSendBehindALeftMessage(t *testing.T, program, busy string) {
	// With the file "works" each message starts a turn of three seconds.
	submit := "printf '%s\\n' \"$buf\" >> got; buf="
	standIn := strings.Replace(program, submit, submit+"; if [ -e works ]; then touch turn; (sleep 3; rm -f turn) & fi", 1)
	if standIn == program {
		t.Fatal("the stand-in has changed")
	}
	skipIfNoTmuxBinaryCLI(t)
	home, lab := t.TempDir(), t.TempDir()
	bin := filepath.Join(home, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "hermes"), []byte(standIn), 0o755); err != nil {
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

	hold := func(text string) string {
		t.Helper()
		var held struct {
			sendRecordJSON
			Held     string `json:"held"`
			Delivery string `json:"delivery"`
		}
		out := must("session", "send", added.ID, text, "--no-wait", "--json")
		if err := json.Unmarshal([]byte(out), &held); err != nil || held.State != "queued" || held.Delivery != "queued" || held.Held != busy {
			t.Fatalf("held send: %v %s", err, out)
		}
		return held.SendID
	}
	// leave queues text during a turn, ends its worker like a crash does, and
	// lets the turn end.
	leave := func(text string) string {
		t.Helper()
		turn(true)
		id := hold(text)
		ended := 0
		for end := time.Now().Add(10 * time.Second); ended == 0 && time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			procs, _ := filepath.Glob("/proc/[0-9]*/cmdline")
			for _, p := range procs {
				argv, _ := os.ReadFile(p)
				if !strings.Contains(string(argv), "send-worker\x00--target\x00"+added.ID+"\x00") {
					continue
				}
				if pid, err := strconv.Atoi(filepath.Base(filepath.Dir(p))); err == nil && syscall.Kill(pid, syscall.SIGKILL) == nil {
					ended++
				}
			}
		}
		if ended == 0 {
			t.Fatal("no queue worker found")
		}
		before := file("got")
		turn(false)
		time.Sleep(1500 * time.Millisecond)
		if got := file("got"); got != before {
			t.Fatalf("%q went out without a worker: %q", text, got)
		}
		return id
	}
	sendAndWait := func(text, want string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(lab, "works"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		// The stand-in writes no reply, so the exit code says nothing here.
		stdout, stderr, _ := run("session", "send", added.ID, text, "--wait", "--timeout", "20s")
		time.Sleep(4 * time.Second)
		if err := os.Remove(filepath.Join(lab, "works")); err != nil {
			t.Fatal(err)
		}
		if got, stray := file("got"), file("stray"); got != want || stray != "" {
			t.Fatalf("got %q, want %q; keys in a turn %q\n%s\n%s", got, want, stray, stdout, stderr)
		}
	}

	leave("left behind")
	sendAndWait("urgent", "left behind\nurgent\n")

	id := leave("too old")
	record := ""
	_ = filepath.WalkDir(home, func(path string, _ os.DirEntry, _ error) error {
		if filepath.Base(path) == id+".json" {
			record = path
		}
		return nil
	})
	if _, err := sendqueue.Update(filepath.Dir(record), id, time.Now(), func(r *sendqueue.Record) {
		r.Deadline = time.Now().Add(-2 * time.Hour).Format(time.RFC3339Nano)
	}); err != nil {
		t.Fatal(err)
	}
	sendAndWait("next", "left behind\nurgent\nnext\n")
	if state, _, _ := run("session", "send-status", id, "--json"); !strings.Contains(state, `"failed"`) || !strings.Contains(state, "retry budget ran out") {
		t.Errorf("the message whose time is over: %s", state)
	}
}
