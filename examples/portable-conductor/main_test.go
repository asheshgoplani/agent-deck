package main

import (
	"fmt"
	"path/filepath"
	"testing"
)

func TestSwitchQueue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "channel.db")
	call := func(r request, wantError bool) result {
		t.Helper()
		got, err := run(path, "test", "owner", r)
		if (err != nil) != wantError {
			t.Fatalf("%s error = %v, want error %v", r.Op, err, wantError)
		}
		return got
	}
	call(request{Op: "init", Worker: "old"}, false)
	if _, err := run(path, "other", "owner", request{Op: "status"}); err == nil {
		t.Fatal("cross-profile delivery")
	}
	call(request{Op: "begin", Worker: "new", Epoch: 1}, false)
	call(request{Op: "begin", Worker: "other", Epoch: 1}, true)
	// Each call reopens the store, including arrivals during the switch.
	for i := 1; i <= 25; i++ {
		msg := request{Op: "put", Thread: "test-room", Event: fmt.Sprint(i), Text: "hello"}
		call(msg, false)
		call(msg, false)
		msg.Text = "conflict"
		call(msg, true)
	}
	call(request{Op: "claim"}, true)
	call(request{Op: "settle", Epoch: 2, Worker: "wrong"}, true)
	call(request{Op: "settle", Epoch: 2, Worker: "new"}, false)
	for i := 1; i <= 25; i++ {
		item := call(request{Op: "claim"}, false)
		if item.Event != fmt.Sprint(i) || item.Worker != "new" || item.Epoch != 2 || item.Text != "hello" {
			t.Fatalf("claim: %+v", item)
		}
		call(request{Op: "begin", Epoch: 2, Worker: "third"}, true)
		call(request{Op: "claim"}, true)
		call(request{Op: "reply", Epoch: 1, Worker: "old", Seq: item.Seq, Text: "late"}, true)
		call(request{Op: "reply", Epoch: 2, Worker: "new", Seq: item.Seq, Text: "done"}, false)
		for range 2 {
			out := call(request{Op: "outbox"}, false)
			if out.Thread != "test-room" || out.Seq != item.Seq || out.Text != "done" {
				t.Fatalf("outbox: %+v", out)
			}
		}
		call(request{Op: "ack", Seq: item.Seq}, false)
	}
	call(request{Op: "claim"}, true)
	call(request{Op: "outbox"}, true)
}

func TestAbortFencesLateSettle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "channel.db")
	for _, r := range []request{
		{Op: "init", Worker: "first"}, {Op: "begin", Worker: "second", Epoch: 1},
		{Op: "put", Thread: "a", Event: "1", Text: "pending"},
		{Op: "abort", Worker: "second", Epoch: 2}, {Op: "begin", Worker: "second", Epoch: 2},
	} {
		if _, err := run(path, "test", "owner", r); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := run(path, "test", "owner", request{Op: "settle", Worker: "second", Epoch: 2}); err == nil {
		t.Fatal("stale settle")
	}
	if _, err := run(path, "test", "owner", request{Op: "abort", Worker: "second", Epoch: 3}); err != nil {
		t.Fatal(err)
	}
	item, err := run(path, "test", "owner", request{Op: "claim"})
	if err != nil || item.Worker != "first" || item.Epoch != 3 {
		t.Fatalf("lost pending item: %+v %v", item, err)
	}
	held, err := run(path, "test", "owner", request{Op: "status"})
	if err != nil || held.Seq != item.Seq {
		t.Fatalf("lost ambiguous claim: %+v %v", held, err)
	}
}

func TestInvalidInitCanBeCorrected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "channel.db")
	if _, err := run(path, "test", "owner", request{Op: "init"}); err == nil {
		t.Fatal("missing initial worker")
	}
	if _, err := run(path, "test", "owner", request{Op: "init", Worker: "first"}); err != nil {
		t.Fatalf("corrected request failed: %v", err)
	}
	if _, err := run(path, "test", "owner", request{Op: "init", Worker: "other"}); err == nil {
		t.Fatal("replaced active database")
	}
}
