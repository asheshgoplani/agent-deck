package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/testutil"
)

// lateClaude makes the Claude stand-in paint 2.5 s late after an Enter, as a loaded
// program does; it goes on taking each key at once. .fake/enters gets one line per
// Enter: what the input box held. With transcript its transcript is as late.
func lateClaude(t *testing.T, e *deliveryEnv, transcript bool) {
	t.Helper()
	py := filepath.Join(e.root, "fakebin", "claude_like_fake.py")
	src, err := os.ReadFile(py)
	if err != nil {
		t.Fatal(err)
	}
	edits := [][2]string{
		{"last_tick = 0\nwhile True:\n", "last_tick = 0\nlag_until, dirty = 0.0, False\nwhile True:\n    if dirty and time.monotonic() >= lag_until: render(); dirty = False\n"},
		{"        if ch == '\\r':\n", "        if ch == '\\r':\n            with open(os.path.join(here, 'enters'), 'a') as log: log.write(json.dumps(draft) + '\\n')\n            lag_until = time.monotonic() + 2.5\n"},
		{"    if changed: render()\n", "    if changed: dirty = True\n"},
	}
	if transcript {
		edits = append(edits, [2]string{"        append(rec)\n        if rid and rid in text: receipt(rid, [rec], 'turn')\n", "        threading.Timer(2.5, append, [rec]).start()\n"},
			[2]string{"import datetime, ", "import threading, datetime, "})
	}
	s := string(src)
	for _, r := range edits {
		if strings.Count(s, r[0]) != 1 {
			t.Fatalf("the stand-in changed: %q", r[0])
		}
		s = strings.Replace(s, r[0], r[1], 1)
	}
	writeFile(t, py, s, 0o600)
}

// entersFor is how many Enters the program in project got from the message on:
// those with it in the box and those after it.
func entersFor(t *testing.T, project, message string) (n int, all []string) {
	t.Helper()
	log, err := os.ReadFile(filepath.Join(project, ".fake", "enters"))
	if err != nil {
		return 0, nil
	}
	for _, line := range strings.Split(strings.TrimSpace(string(log)), "\n") {
		var held string
		if err := json.Unmarshal([]byte(line), &held); err != nil {
			t.Fatal(err)
		}
		all = append(all, held)
		if n > 0 || strings.Contains(held, message) {
			n++
		}
	}
	return n, all
}

// A message brings an agent one Enter on every way in, however late its screen and
// its transcript show that it was taken: an Enter after it would answer a question
// the agent has opened by then.
func TestOneEnterE2E(t *testing.T) {
	parallelSubprocessTest(t)
	var rows testutil.Rows
	rows.Add("every way in", oneEnterOnEveryWay)
	rows.Add("the worker dies after the Enter", oneEnterWorkerDies)
	rows.Add("Codex", oneEnterCodex)
	rows.Add("an agent that reads late", oneEnterAgentThatReadsLate)
	rows.Run(t, 4)
}

func oneEnterOnEveryWay(t *testing.T) {
	const msg = "please report the state of the build"
	var envs testutil.Rows
	for _, late := range []bool{false, true} {
		envs.Add(fmt.Sprintf("transcript late %v", late), func(t *testing.T) {
			e := newDeliveryEnv(t)
			lateClaude(t, e, late)
			project := func(name string) string {
				dir := filepath.Join(e.root, "p-"+name)
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				writeFile(t, filepath.Join(dir, ".fake-phase"), "idle", 0o600)
				return dir
			}
			type way struct {
				name, dir string
				run       func() (string, string, int)
			}
			var ways []way
			for i, args := range [][]string{{}, {"--json"}, {"--no-wait"}, {"--wait", "--timeout", "20s"}, {"--queue"}} {
				f := e.startFake(fmt.Sprintf("send%d", i), "idle", "")
				cmd := append(append([]string{"session", "send"}, args...), f.id, msg)
				ways = append(ways, way{strings.Join(append([]string{"send"}, args...), " "), f.project, func() (string, string, int) { return e.run("", nil, cmd...) }})
			}
			for i, args := range [][]string{{}, {"--no-wait"}} {
				dir := project(fmt.Sprintf("launch%d", i))
				cmd := append(append([]string{"launch", "--no-parent", "-t", fmt.Sprintf("launch%d", i), "-c", "claude", "-m", msg}, args...), dir)
				ways = append(ways, way{strings.Join(append([]string{"launch -m"}, args...), " "), dir, func() (string, string, int) { return e.run("", nil, cmd...) }})
			}
			dir := project("start")
			var added struct {
				ID string `json:"id"`
			}
			if out := e.mustRun("add", "-t", "start", "-c", "claude", "--no-parent", "--json", dir); json.Unmarshal([]byte(out), &added) != nil {
				t.Fatal(out)
			}
			ways = append(ways, way{"session start -m", dir, func() (string, string, int) { return e.run("", nil, "session", "start", added.ID, "-m", msg) }})
			t.Run("ways", func(t *testing.T) {
				var rows testutil.Rows
				for _, w := range ways {
					rows.Add(w.name, func(t *testing.T) {
						out, errOut, code := w.run()
						time.Sleep(8 * time.Second)
						if n, all := entersFor(t, w.dir, msg); n != 1 {
							t.Errorf("%d Enters for the message, want 1: %q\nexit %d %s %s", n, all, code, out, errOut)
						}
						if said := out + errOut; strings.Contains(said, "not submitted") {
							t.Errorf("exit %d %s", code, said)
						}
					})
				}
				rows.Run(t, 8)
			})
		})
	}
	envs.Run(t, 2)
}

// A queue worker that dies after the message's Enter leaves the message alone: the
// next worker presses and types nothing for it, and the record says it is open.
func oneEnterWorkerDies(t *testing.T) {
	e := newDeliveryEnv(t)
	lateClaude(t, e, true)
	f := e.startFake("worker-dies", "idle", "")
	msg := deliveryToken("DEAD_WORKER")
	first := e.queue(f, msg)
	issue2530WaitFor(t, 20*time.Second, "the Enter", func() bool { n, _ := entersFor(t, f.project, msg); return n > 0 })
	killed := 0
	args, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, path := range args {
		// The worker and its send, by the path of this test's binary.
		b, err := os.ReadFile(path)
		pid, _ := strconv.Atoi(filepath.Base(filepath.Dir(path)))
		if env, _ := os.ReadFile(filepath.Join(filepath.Dir(path), "environ")); err != nil || !strings.HasPrefix(string(b), e.bin+"\x00") || !strings.Contains(string(env), "HOME="+filepath.Join(e.root, "home")+"\x00") {
			continue
		}
		if syscall.Kill(pid, syscall.SIGKILL) == nil {
			killed++
		}
	}
	if killed == 0 {
		t.Fatal("no worker to kill: it was done before")
	}
	next := deliveryToken("NEXT")
	second := e.queue(f, next)
	e.waitSettled(f, second, next, 40*time.Second)
	_, all := entersFor(t, f.project, msg)
	if n := strings.Count(strings.Join(all, "\n"), msg); len(all) != 2 || n != 1 {
		t.Errorf("Enters with %q, want one for each message", all)
	}
	if st := e.sendStatus(first); st.Attempts != 1 || st.State == "failed" || st.State == "queued" {
		t.Errorf("record %+v, want one attempt and an open or landed end", st)
	}
}

// Codex takes a launch's message and shows it above its empty box. The session is
// kept from its Enter on, whatever the screen shows; also while Codex, busy with its
// start, leaves the message in the box for some seconds. One whose program ends at the
// start, and never gets an Enter, is taken back.
func oneEnterCodex(t *testing.T) {
	e := newDeliveryEnv(t)
	bin := filepath.Join(e.root, "fakebin")
	src, err := os.ReadFile(filepath.Join("testdata", "codex_like_fake.py"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(bin, "codex_like_fake.py"), string(src), 0o600)
	writeFile(t, filepath.Join(bin, "codex"), "#!/bin/sh\n[ -e .fake-answer ] || { echo cannot start; exit 1; }\nexec python3 -I '"+bin+"/codex_like_fake.py'\n", 0o700)
	writeFile(t, filepath.Join(e.root, "config", "agent-deck", "config.toml"), fmt.Sprintf("[codex]\ncommand = %q\n", filepath.Join(bin, "codex")), 0o600)
	const msg = "say cq02a\nthis is the second line\nand the end cq02z"
	project := func(name, answer string) string {
		dir := filepath.Join(e.root, "p-"+name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if answer != "" {
			writeFile(t, filepath.Join(dir, ".fake-answer"), answer, 0o600)
		}
		return dir
	}
	listed := func(title string) bool { return strings.Contains(e.mustRun("list", "--json"), `"`+title+`"`) }
	// Without --no-wait the message is an argument of codex and needs no Enter.
	var rows testutil.Rows
	for _, answer := range []string{"0.3", "3", "3 5"} {
		name := "launch" + strings.ReplaceAll(answer, " ", "-")
		rows.Add(name, func(t *testing.T) {
			dir := project(name, answer)
			out, errOut, code := e.run("", nil, "launch", "--json", "--no-parent", "--no-wait", "-t", name, "-c", "codex", "-m", msg, dir)
			time.Sleep(2 * time.Second)
			if n, all := entersFor(t, dir, msg); n != 1 {
				t.Errorf("%d Enters for the message, want 1: %q", n, all)
			}
			if answer == "3 5" && !(strings.Contains(errOut, "Enter was pressed, but the message is not confirmed") && strings.Contains(strings.ReplaceAll(out, " ", ""), `"message_delivery":"unverified"`)) {
				t.Errorf("a message that is still in the box: %q %q", errOut, out)
			}
			if said := out + errOut; code != 0 || strings.Contains(said, "not submitted") || strings.Contains(said, "rolled back") || !listed(name) {
				t.Errorf("exit %d, session kept %v: %s", code, listed(name), said)
			}
		})
	}
	rows.Add("cannot start", func(t *testing.T) {
		dir := project("broken", "")
		out, errOut, code := e.run("", nil, "launch", "--no-parent", "--no-wait", "-t", "broken", "-c", "codex", "-m", msg, dir)
		if code == 0 || listed("broken") {
			t.Errorf("exit %d, session kept %v: %s%s", code, listed("broken"), out, errOut)
		}
	})
	rows.Run(t, 4)
}

// An agent that reads no key for a while, once the message stands in its box or
// before it draws it, gets one Enter too and takes the message when it reads on. No
// answer says that the message was not sent: it would be sent twice.
func oneEnterAgentThatReadsLate(t *testing.T) {
	const stop = "    if draft and not stopped: stopped = True; time.sleep(12)\n"
	const paint = "    if changed: render()\n"
	var envs testutil.Rows
	for name, loop := range map[string]string{"text shown": paint + stop, "text not shown": stop + paint} {
		envs.Add(name, func(t *testing.T) {
			e := newDeliveryEnv(t)
			py := filepath.Join(e.root, "fakebin", "claude_like_fake.py")
			b, err := os.ReadFile(py)
			if err != nil {
				t.Fatal(err)
			}
			s := string(b)
			for _, r := range [][2]string{{"last_tick = 0\nwhile True:\n", "last_tick = 0\nstopped = False\nwhile True:\n"}, {paint, loop},
				{"        if ch == '\\r':\n", "        if ch == '\\r':\n            with open(os.path.join(here, 'enters'), 'a') as log: log.write(json.dumps(draft) + '\\n')\n"}} {
				if strings.Count(s, r[0]) != 1 {
					t.Fatalf("the stand-in changed: %q", r[0])
				}
				s = strings.Replace(s, r[0], r[1], 1)
			}
			writeFile(t, py, s, 0o600)
			const msg = "please report the state of the build"
			var rows testutil.Rows
			for i, args := range [][]string{{"--json"}, {"--json", "--no-wait"}} {
				f := e.startFake(fmt.Sprintf("late%d", i), "idle", "")
				rows.Add(strings.Join(args, " "), func(t *testing.T) {
					out, errOut, code := e.run("", nil, append(append([]string{"session", "send"}, args...), f.id, msg)...)
					issue2530WaitFor(t, 30*time.Second, "the Enter", func() bool { n, _ := entersFor(t, f.project, msg); return n > 0 })
					time.Sleep(time.Second)
					if n, all := entersFor(t, f.project, msg); n != 1 {
						t.Errorf("%d Enters for the message, want 1: %q", n, all)
					}
					var res struct{ Delivery, Error string }
					_ = json.Unmarshal([]byte(out), &res)
					if code != 0 && (res.Delivery != deliveryUnverified || !strings.Contains(res.Error, "Enter was pressed, but the message is not confirmed")) {
						t.Errorf("exit %d: %s%s", code, out, errOut)
					}
					if args[len(args)-1] == "--no-wait" && code == 0 {
						t.Errorf("exit 0 while the agent read nothing: %s", out)
					}
				})
			}
			rows.Run(t, 2)
		})
	}
	envs.Run(t, 2)
}
