package main

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestDisposableChannelSwitch(t *testing.T) {
	dir := t.TempDir()
	socket := filepath.Join(dir, "control")
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTDECK_CHANNEL_LAB", socket)
	t.Setenv("AGENTDECK_INSTANCE_ID", "")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	done := make(chan error, 1)
	go func() {
		c, e := listener.Accept()
		if e != nil {
			done <- e
			return
		}
		defer c.Close()
		var request map[string]string
		if e = json.NewDecoder(c).Decode(&request); e == nil {
			e = json.NewEncoder(c).Encode(map[string]any{"profile": request["profile"], "owner": request["owner"], "worker": request["target"], "epoch": 2, "lab": true})
		}
		done <- e
	}()
	got, err := switchLab("channel-test", "full-owner-id", "agy")
	if err != nil || got.Worker != "agy" || got.Epoch != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for _, args := range [][3]string{{"default", "full-owner-id", "agy"}, {"channel-test", "", "agy"}, {"channel-test", "full-owner-id", "unknown"}} {
		if _, err := switchLab(args[0], args[1], args[2]); err == nil {
			t.Fatal("accepted invalid request")
		}
	}
	t.Setenv("AGENTDECK_INSTANCE_ID", "worker")
	if _, err := switchLab("channel-test", "full-owner-id", "claude"); err == nil {
		t.Fatal("worker switch")
	}
}
