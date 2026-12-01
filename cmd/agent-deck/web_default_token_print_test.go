package main

import (
	"bytes"
	"strings"
	"testing"
)

// OLD-W-1: the startup lines. The generated token is printed once, in the
// /?token= link on stdout (and the TUI footer link); --no-auth prints a loud
// multi-line warning on stderr and in the TUI footer.

func TestWebStartup_PrintsTokenLinkOnStdoutOnly(t *testing.T) {
	withTempHomeAndConfig(t, "")
	options, err := parseWebCommandOptions([]string{"--listen", "127.0.0.1:8420"})
	if err != nil {
		t.Fatal(err)
	}
	srv, startup, err := buildWebServerFromOptions("test-profile", options, emptyMenuData{}, noopMutator{})
	if err != nil {
		t.Fatalf("buildWebServerFromOptions: %v", err)
	}
	token := readWebTokenFileForTest(t, webTokenFileForTest(t))
	var stdout, stderr bytes.Buffer
	printWebStartup(&stdout, &stderr, srv.Addr(), startup)
	wantLink := "http://127.0.0.1:8420/?token=" + token
	if !strings.Contains(stdout.String(), "Web server: "+wantLink+"\n") {
		t.Fatalf("stdout = %q, want the line %q", stdout.String(), "Web server: "+wantLink)
	}
	if strings.Count(stdout.String(), token) != 1 {
		t.Fatalf("stdout prints the token %d times, want once (in the link)", strings.Count(stdout.String(), token))
	}
	if !strings.Contains(stdout.String(), webTokenFileForTest(t)) {
		t.Fatalf("stdout does not say where the token is kept: %q", stdout.String())
	}
	if strings.Contains(stderr.String(), token) {
		t.Fatal("the token went to stderr")
	}

	notice, ok := webStartupTUINotice(srv.Addr(), startup)
	if !ok || !strings.Contains(notice.Text, wantLink) || notice.Secret != token || notice.Warning {
		t.Fatalf("TUI notice = %+v, want the link with the token marked secret", notice)
	}
	// The short line for a narrow footer says where the token is, never
	// any part of it.
	if strings.Contains(notice.Short, token[:8]) || !strings.Contains(notice.Short, "web-default-token") || !strings.Contains(notice.Short, "agent-deck web") {
		t.Fatalf("TUI short line = %q, want the token file and where the link was printed", notice.Short)
	}
}

func TestWebStartup_ExplicitTokenNotPrinted(t *testing.T) {
	withTempHomeAndConfig(t, "")
	const tok = "explicit-0123456789abcdef0123456789abcdef"
	options, err := parseWebCommandOptions([]string{"--listen", "127.0.0.1:8420", "--token", tok})
	if err != nil {
		t.Fatal(err)
	}
	srv, startup, err := buildWebServerFromOptions("test-profile", options, emptyMenuData{}, noopMutator{})
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	printWebStartup(&stdout, &stderr, srv.Addr(), startup)
	if stdout.String() != "Web server: http://127.0.0.1:8420\n" || strings.Contains(stderr.String(), tok) {
		t.Fatalf("stdout = %q stderr = %q; an operator-given token is not printed", stdout.String(), stderr.String())
	}
	if n, ok := webStartupTUINotice(srv.Addr(), startup); ok {
		t.Fatalf("TUI notice = %+v, want none", n)
	}
}

func TestWebNoAuth_WarnsLoudlyOnEveryStart(t *testing.T) {
	withTempHomeAndConfig(t, "")
	options, err := parseWebCommandOptions([]string{"--listen", "127.0.0.1:8420", "--no-auth"})
	if err != nil {
		t.Fatal(err)
	}
	for start := 0; start < 2; start++ {
		srv, startup, err := buildWebServerFromOptions("test-profile", options, emptyMenuData{}, noopMutator{})
		if err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		printWebStartup(&stdout, &stderr, srv.Addr(), startup)
		if stdout.String() != "Web server: http://127.0.0.1:8420\n" {
			t.Fatalf("stdout = %q", stdout.String())
		}
		warn := stderr.String()
		if strings.Count(warn, "WARNING") < 3 || !strings.Contains(warn, "--no-auth") || !strings.Contains(warn, "any local user or process") {
			t.Fatalf("start %d: stderr = %q, want a loud multi-line --no-auth warning", start, warn)
		}
		notice, ok := webStartupTUINotice(srv.Addr(), startup)
		if !ok || !notice.Warning || notice.Secret != "" || !strings.Contains(notice.Text, "WARNING") || !strings.Contains(notice.Text, "--no-auth") {
			t.Fatalf("TUI notice = %+v, want the --no-auth warning", notice)
		}
	}
}
