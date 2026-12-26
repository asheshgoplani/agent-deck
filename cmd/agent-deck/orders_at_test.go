package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/orders"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

func TestOrdersAtCLI(t *testing.T) {
	oldLocal := orders.Local
	t.Cleanup(func() { orders.Local = oldLocal })
	orders.Local = time.FixedZone("Local", 3600)
	t.Setenv("TZ", "Europe/Berlin")
	dir := t.TempDir()
	oldMeta, oldDir, oldOrigin := ordersMeta, ordersDir, ordersOrigin
	oldNow, oldSend, oldRun := ordersNow, ordersSend, ordersRun
	t.Cleanup(func() {
		ordersMeta, ordersDir, ordersOrigin = oldMeta, oldDir, oldOrigin
		ordersNow, ordersSend, ordersRun = oldNow, oldSend, oldRun
	})
	t.Setenv("AGENTDECK_INSTANCE_ID", "test")
	blocked := true
	ordersOrigin = func(id string) (string, bool) { return "order", blocked && id == "test" }
	ordersMeta = func(name string) (*session.ConductorMeta, error) {
		m := &session.ConductorMeta{}
		m.Name, m.Profile = name, "work"
		return m, nil
	}
	ordersDir = func(name string) (string, error) {
		if name != "ops" {
			t.Fatalf("wrong directory for %q", name)
		}
		return dir, nil
	}
	due := time.Date(2027, 1, 9, 10, 17, 0, 0, time.UTC)
	now := due.Add(-time.Minute)
	ordersNow = func() time.Time { return now }
	ordersRun = nil // a shell check here would panic
	calls := 0
	ordersSend = func(profile, target, source, text string) (orders.SendResult, error) {
		if profile != "work" || target != "conductor-ops" || source != session.OrdersTickSource ||
			!strings.HasPrefix(text, "[ORDER lunch]") || !strings.Contains(text, "Tell the owner: lunch") {
			t.Fatalf("wrong send %q %q %q %q", profile, target, source, text)
		}
		calls++
		switch calls {
		case 1:
			return parseOrderSendJSON([]byte("broken")), nil
		case 2:
			return parseOrderSendJSON([]byte(`{"skipped":true}`)), nil
		}
		return parseOrderSendJSON([]byte(`{"muted":false,"skipped":false}`)), nil
	}
	var out bytes.Buffer
	run := func(args ...string) error {
		out.Reset()
		return runOrders(&out, "work", append(args, "--conductor", "ops"))
	}
	must := func(args ...string) string {
		t.Helper()
		if err := run(args...); err != nil {
			t.Fatalf("%v: %v %s", args, err, out.String())
		}
		return out.String()
	}
	for _, args := range [][]string{{"add", "x", "--at", "10:17"}, {"pause", "x"}, {"resume", "x"}, {"rm", "x"}} {
		var refused errOrderTurn
		if !errors.As(run(args...), &refused) {
			t.Fatalf("missing turn guard for %v", args)
		}
	}
	blocked = false
	for option, value := range map[string]string{
		"--check": "true", "--every": "15m", "--active": "08:00-10:00", "--max-wakes-per-day": "6",
	} {
		if run("add", "x", "--at", "10:17", option, value) == nil {
			t.Fatalf("accepted %s", option)
		}
	}
	must("add", "lunch", "--at", "2027-01-09 11:17", "--do", "Tell the owner: lunch")
	if text, err := readOrdersFile(dir); err != nil || !strings.Contains(text, "at: 2027-01-09 11:17 Europe/Berlin") {
		t.Fatal(text, err)
	}
	if got := must("list", "--json"); strings.Contains(got, "next_local") {
		t.Fatal(got)
	}
	orders.Local = time.UTC
	t.Setenv("TZ", "UTC")
	if got := must("list"); !strings.Contains(got, "2027-01-09T11:17:00+01:00 (2027-01-09T10:17:00Z local)") {
		t.Fatal(got)
	}
	must("add", "old", "--at", "08:00 UTC")
	if got := must("list", "--json"); !strings.Contains(got, `"next_at":"2027-01-09T11:17:00+01:00"`) ||
		!strings.Contains(got, `"next_local":"2027-01-09T10:17:00Z"`) ||
		!strings.Contains(got, `"next_at":"2027-01-10T08:00:00Z"`) {
		t.Fatal(got)
	}
	for i, result := range []string{"not-delivered", "not-delivered", "not-due", "woke", "done"} {
		now = due.Add(time.Duration(i) * time.Minute)
		if got := must("tick"); !strings.Contains(got, "ops/lunch: "+result) {
			t.Fatal(got)
		}
	}
	if calls != 3 || run("add", "past", "--at", "2027-01-09 10:17 UTC") == nil {
		t.Fatal("wrong send count or past once accepted")
	}
	text, err := readOrdersFile(dir)
	if err != nil || orders.WriteFile(dir, text+"\n## past\nat: 2027-01-09 10:17 UTC\n") != nil ||
		os.Chtimes(filepath.Join(dir, orders.FileName), due, due) != nil {
		t.Fatal("writing past reminder")
	}
	must("tick")
	if got := must("list", "--json"); calls != 3 || !strings.Contains(got, `"name":"past","status":"skipped"`) {
		t.Fatal(got)
	}
	now = due.AddDate(0, 0, 1)
	must("tick")
	for _, format := range [][]string{{"list"}, {"list", "--json"}} {
		got := must(format...)
		for _, want := range []string{"done", "2027-01-09T11:17:00+01:00", "2027-01-10T08:00:00Z", "2027-01-11T08:00:00Z"} {
			if !strings.Contains(got, want) {
				t.Fatalf("missing %s in %s", want, got)
			}
		}
	}
	got := must("list", "--json")
	if !strings.Contains(got, `"last_at":"2027-01-09T11:17:00+01:00"`) ||
		!strings.Contains(got, `"skipped_at":"2027-01-10T08:00:00Z"`) {
		t.Fatal(got)
	}
	must("pause", "lunch")
	must("add", "ci", "--check", "true")
	must("add", "west", "--at", "23:30 America/Los_Angeles", "--expires", "2027-01-10")
	now = time.Date(2027, 1, 11, 7, 31, 0, 0, time.UTC)
	rows := map[string][]string{}
	for _, line := range strings.Split(must("list"), "\n") {
		if f := strings.Fields(line); len(f) > 1 {
			rows[f[0]] = f
		}
	}
	if f := rows["ci"]; len(f) != 9 || f[7] != "-" || f[8] != "-" ||
		len(rows["lunch"]) < 2 || rows["lunch"][1] != "paused" || len(rows["west"]) < 2 || rows["west"][1] != "active" {
		t.Fatal(rows)
	}
	must("pause", "old")
	now = now.Add(time.Hour)
	must("resume", "old")
	if got := must("list", "--json"); !strings.Contains(got, `"next_at":"2027-01-12T08:00:00Z"`) {
		t.Fatal(got)
	}
}
