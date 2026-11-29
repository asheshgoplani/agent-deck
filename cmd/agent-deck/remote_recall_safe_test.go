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

// Review codex r1 (review-sec-remote-20261129): a hit's IDs were cleaned
// and then shown, so "abc\x1b[2J" came out as "abc", naming a different
// session. A hit whose key fields are not safe is dropped, as cards.Import
// drops such rows; good hits stay unchanged.
func TestFederatedRecallSearch_MalformedHitIDsDroppedNotRewritten(t *testing.T) {
	reply := `{"success":true,"result":{"hits":[` +
		`{"harness":"claude","native_id":"abc\u001b[2J","title":"esc-native"},` +
		`{"harness":"claude","native_id":"def","deck_id":"d1​","title":"bidi-deck"},` +
		`{"harness":"cla\u009bude","native_id":"ghi","title":"c1-harness"},` +
		`{"harness":"claude","profile":"p\u0007","native_id":"jkl","title":"bel-profile"},` +
		`{"harness":"claude","native_id":"0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0","deck_id":"abc12345-1700000000","title":"good"}` +
		`],"candidates":5}}`
	res := queryOneRemote(context.Background(), "dev", recallSearchStub{out: []byte(reply)}, nil)
	if res.Error != "" {
		t.Fatalf("error = %q", res.Error)
	}
	if len(res.Hits) != 1 {
		t.Fatalf("hits = %+v, want only the good one", res.Hits)
	}
	h := res.Hits[0]
	if h.Title != "good" || h.NativeID != "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0" || h.DeckID != "abc12345-1700000000" || h.Remote != "dev" {
		t.Fatalf("good hit changed: %+v", h)
	}
}
