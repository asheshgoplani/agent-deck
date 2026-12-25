package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/testutil"
)

// Kimi takes an Enter right after typed keys as a line break. The message gets its one
// Enter once it has stood in the box for a while, however late Kimi draws it; none
// when it does not show; and an Enter that did nothing is not reported as a delivery.
func TestKimiEnterWaitsForTheText(t *testing.T) {
	parallelSubprocessTest(t)
	e := newDeliveryEnv(t)
	bin := filepath.Join(e.root, "fakebin")
	src, err := os.ReadFile(filepath.Join("testdata", "kimi_like_fake.py"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(bin, "kimi_like_fake.py"), string(src), 0o600)
	writeFile(t, filepath.Join(bin, "kimi"), "#!/bin/sh\nexec python3 -I '"+bin+"/kimi_like_fake.py'\n", 0o700)
	writeFile(t, filepath.Join(e.root, "config", "agent-deck", "config.toml"), fmt.Sprintf("[kimi]\ncommand = %q\n", filepath.Join(bin, "kimi")), 0o600)
	long := strings.TrimSpace(strings.Repeat("a long line that wraps in the box ", 25))
	var rows testutil.Rows
	for i, tc := range []struct {
		name, fake, message string
		enters              int
		delivery            string
	}{
		{"at rest", "0", "please say hello", 1, ""},
		{"at rest, default send", "0", "please say hello", 1, ""},
		{"at rest, short", "0", "ok", 1, ""},
		{"at rest, from the queue", "0", "please say hello", 1, ""},
		{"at rest, with the start", "0", "please say hello", 1, ""},
		{"Enter did nothing, with the start", "0 keep", "please say hello", 1, deliveryUnverified},
		{"line of four rows", "0", long[:280], 1, ""},
		{"long line", "0", long, 1, ""},
		{"long line of >", "0", strings.TrimSpace(strings.Repeat("a -> b >c", 88)), 1, ""},
		{"somebody's text in the box", "0 theirs", "please say hello", 0, deliveryComposerBlocked},
		{"several lines, pasted", "0", "first line\nsecond line", 1, ""},
		{"a backslash at the end", "0", `list C:\temp\`, 1, ""},
		{"several lines, a backslash at the end", "0", "first line\nlist C:\\temp\\", 1, ""},
		{"drawn late", "1.5", "please say hello", 1, ""},
		{"not drawn", "60", "please say hello", 0, deliveryTypedNotSubmitted},
		{"Enter did nothing", "0 keep", "please say hello", 1, deliveryUnverified},
		{"Enter did nothing, default send", "0 keep", "please say hello", 1, deliveryUnverified},
		{"Enter did nothing, short", "0 keep", "ok", 1, deliveryUnverified},
		{"Enter did nothing, short, default send", "0 keep", "ok", 1, deliveryUnverified},
		{"the Enter changed the text", "0 cut", "please say hello to everybody in there", 1, deliveryUnverified},
		{"the Enter changed the text, default send", "0 cut", "please say hello to everybody in there", 1, deliveryUnverified},
		{"a backslash at the end, default send", "0", `list C:\temp\`, 1, ""},
		{"long line, Enter did nothing", "0 keep", long, 1, deliveryUnverified},
		{"a turn runs", "0 turn", "please say hello", 0, deliveryComposerBlocked},
		{"a turn runs, long line", "0 turn", long, 0, deliveryComposerBlocked},
		{"a turn runs, default send", "0 turn", "please say hello", 1, ""},
		{"a turn runs, from the queue", "0 turn", "please say hello", 1, ""},
		{"a turn starts after the text", "0 starts", "please say hello", 0, deliveryTypedNotSubmitted},
		{"a turn starts after the text, long line", "0 starts", long, 0, deliveryTypedNotSubmitted},
	} {
		dir := filepath.Join(e.root, fmt.Sprintf("p-kimi%d", i))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, ".fake-kimi"), tc.fake, 0o600)
		var added struct {
			ID string `json:"id"`
		}
		if out := e.mustRun("add", "-t", fmt.Sprintf("kimi%d", i), "-c", "kimi", "--no-parent", "--json", dir); json.Unmarshal([]byte(out), &added) != nil {
			t.Fatal(out)
		}
		atStart := strings.HasSuffix(tc.name, "with the start")
		if !atStart {
			e.mustRun("session", "start", added.ID)
		}
		rows.Add(tc.name, func(t *testing.T) {
			if !atStart {
				time.Sleep(2 * time.Second)
			}
			args := []string{"session", "send", "--no-wait", "--json", added.ID, tc.message}
			if strings.HasSuffix(tc.name, "default send") {
				args = []string{"session", "send", added.ID, tc.message} // --json would only queue it
			}
			if strings.HasSuffix(tc.name, "from the queue") {
				args = []string{"session", "send", "--queue", "--json", added.ID, tc.message}
			}
			if atStart {
				args = []string{"session", "start", "--json", "-m", tc.message, added.ID}
			}
			if strings.HasPrefix(tc.name, "a turn runs") && tc.enters == 1 { // it ends while the message waits
				time.AfterFunc(3*time.Second, func() { _ = os.WriteFile(filepath.Join(dir, ".fake", "end"), nil, 0o600) })
			}
			out, errOut, code := e.run("", nil, args...)
			if strings.HasSuffix(tc.name, "from the queue") {
				var rec sendRecordJSON
				if code != 0 || json.Unmarshal([]byte(out), &rec) != nil {
					t.Fatalf("exit %d: %s%s", code, out, errOut)
				}
				id := rec.SendID
				for end := time.Now().Add(time.Minute); !rec.Settled && time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
					rec = e.sendStatus(id)
				}
				if !rec.Settled || rec.State == "failed" || rec.Delivery == deliveryUnverified {
					t.Errorf("the record of a message that arrived: %+v", rec)
				}
			}
			time.Sleep(time.Second)
			if n, all := entersFor(t, dir, tc.message); n != tc.enters {
				t.Errorf("%d Enters, want %d: %q", n, tc.enters, all)
			}
			want := strconv.Quote(tc.message)
			if strings.HasSuffix(tc.message, `\`) {
				want = strconv.Quote(tc.message + " ") // the space makes Kimi send it
			}
			got, _ := os.ReadFile(filepath.Join(dir, ".fake", "got"))
			var res struct {
				Delivery, Error, Warning string
				Success                  bool
				ID                       string
				SessionID                string `json:"session_id"`
				Told                     string `json:"message_delivery"`
			}
			_ = json.Unmarshal([]byte(out), &res)
			if atStart { // the session is there, so this is no failure
				if code != 0 || !res.Success || res.ID != added.ID || res.Told != tc.delivery || tc.delivery != "" && res.SessionID != added.ID || strings.Contains(res.Warning, "Enter was pressed, but the message is not confirmed") != (tc.delivery != "") {
					t.Errorf("exit %d: %s%s", code, out, errOut)
				}
				return
			}
			if strings.HasPrefix(tc.name, "a turn runs") && tc.enters == 0 && !strings.Contains(res.Error, "Kimi is working (a turn is running), nothing was typed") {
				t.Errorf("the refusal reads %q", res.Error)
			}
			if tc.delivery == "" {
				if string(got) != want+"\n" || code != 0 {
					t.Errorf("exit %d, Kimi got %s, want %s once: %s%s", code, got, want, out, errOut)
				}
			} else if args[2] != "--no-wait" {
				if len(got) != 0 || code != 1 || !strings.Contains(out+errOut, "Enter was pressed, but the message is not confirmed") {
					t.Errorf("exit %d, want 1; Kimi got %s: %s%s", code, got, out, errOut)
				}
			} else if len(got) != 0 || code != 1 || res.Delivery != tc.delivery {
				t.Errorf("exit %d, delivery %q, want 1 and %q; Kimi got %s: %s%s", code, res.Delivery, tc.delivery, got, out, errOut)
			}
		})
	}
	rows.Run(t, 8)
}
