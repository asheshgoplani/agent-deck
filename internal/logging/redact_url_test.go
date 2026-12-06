package logging

import (
	"strings"
	"testing"
)

func TestRedactURL_StripsCredentialsPathQueryAndFragment(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"https://user:pw@h.example/mcp?apiKey=SECRET123#frag", "https://h.example"},
		{"https://user@h.example:8443/v1/sse?token=SECRET123", "https://h.example:8443"},
		{"http://localhost:8000/mcp", "http://localhost:8000"},
		{"http://127.0.0.1:30000", "http://127.0.0.1:30000"},
		{"https://h.example/mcp#SECRET123", "https://h.example"},
		{"https://h.example/a%20b?x=SECRET123", "https://h.example"},
		// Some hosted MCP servers put the key in a path segment.
		{"https://h.example/mcp/SECRET123", "https://h.example"},
		{"https://h.example/api/SECRET123/mcp", "https://h.example"},
		{"https://h.example/a%2FSECRET123/mcp", "https://h.example"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := RedactURL(tc.in); got != tc.want {
			t.Errorf("RedactURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRedactURL_UnparseableHidesEverything(t *testing.T) {
	for _, in := range []string{
		"h.example/mcp?apiKey=SECRET123",
		"user:pw@h.example/mcp?apiKey=SECRET123",
		"://user:pw@h.example?apiKey=SECRET123",
		"https://h.example/\nfake=SECRET123",
	} {
		got := RedactURL(in)
		if strings.Contains(got, "SECRET123") || strings.Contains(got, "pw") || strings.Contains(got, "\n") {
			t.Errorf("RedactURL(%q) = %q, leaks part of the input", in, got)
		}
	}
}
