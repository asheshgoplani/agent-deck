package logging

import (
	"strings"
	"testing"
)

func TestRedactURL_StripsCredentialsQueryAndFragment(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"https://user:pw@h.example/mcp?apiKey=SECRET123#frag", "https://h.example/mcp"},
		{"https://user@h.example:8443/v1/sse?token=SECRET123", "https://h.example:8443/v1/sse"},
		{"http://localhost:8000/mcp", "http://localhost:8000/mcp"},
		{"http://127.0.0.1:30000", "http://127.0.0.1:30000"},
		{"https://h.example/mcp#SECRET123", "https://h.example/mcp"},
		{"https://h.example/a%20b?x=SECRET123", "https://h.example/a%20b"},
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
