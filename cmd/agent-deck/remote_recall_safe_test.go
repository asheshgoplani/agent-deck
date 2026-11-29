package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"strings"
	"testing"
)

func recallHasControl(s string) bool {
	for _, r := range s {
		if r == 0x1b || r == 0x07 || (r >= 0x80 && r <= 0x9f) {
			return true
		}
	}
	return strings.Contains(s, "]52") || strings.Contains(s, "[2J")
}

// Review claude-r1 F1: the verb of a remote's "unknown recall command"
// answer went into the error handleRemoteExec prints on stderr.
func TestRemoteRecallUnsupported_VerbIsCleaned(t *testing.T) {
	stderr := "unknown recall command: \x1b]52;c;cHduZWQ=\a\x1b[2Jpwn\n"
	reason, ok := remoteRecallUnsupported([]string{"recall", "search", "x"}, 1, "", stderr)
	if !ok {
		t.Fatal("not classified")
	}
	if msg := remoteRecallUnsupportedMessage("dev", "1.2.3", reason); recallHasControl(msg) || !strings.Contains(msg, "pwn") {
		t.Fatalf("message = %q", msg)
	}
}

type recallSearchStub struct{ out []byte }

func (p recallSearchStub) Run(context.Context, ...string) ([]byte, error) { return p.out, nil }
func (p recallSearchStub) CheckBinary(context.Context) (string, bool)     { return "1.2.3", true }

// Review claude-r1 F3: `recall search --remote` printed the remote's hits
// and error text as decoded.
func TestFederatedRecallSearch_RemoteFieldsCleaned(t *testing.T) {
	reply := `{"success":true,"result":{"hits":[{"title":"t\u001b]52;c;cHduZWQ=\u0007x","snippet":"s\u001b[2J","cwd":"/x\u001b]8;;http://e\u0007"}],"candidates":1}}`
	res := queryOneRemote(context.Background(), "dev", recallSearchStub{out: []byte(reply)}, nil)
	errReply := `{"success":false,"error":"e\u001b]52;c;cHduZWQ=\u0007"}`
	res2 := queryOneRemote(context.Background(), "dev2", recallSearchStub{out: []byte(errReply)}, nil)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	printRemoteSearch([]RemoteSearchResult{res, res2})
	os.Stdout = old
	_ = w.Close()
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	if out := buf.String(); recallHasControl(out) || !strings.Contains(out, "tx") {
		t.Fatalf("federated search output = %q", out)
	}
}
