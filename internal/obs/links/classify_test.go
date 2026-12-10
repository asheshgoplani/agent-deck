package links

import "testing"

func TestClassifyTextStatusCodes(t *testing.T) {
	tests := []struct {
		in   string
		want ErrorKind
	}{
		{"429 Too Many Requests", ErrRateLimit},
		{"API Error: 429", ErrRateLimit},
		{"status=429", ErrRateLimit},
		{"[API Error: 401 Unauthorized]", ErrAuth},
		{"HTTP 403", ErrAuth},
		{"(401)", ErrAuth},
		// A status code inside a longer number is not that status.
		{"request id 14290 failed", ErrAPI},
		{"overloaded after 4013 ms", ErrAPI},
		{"trace 0x403a overloaded", ErrAPI},
		{"req_1401: internal server error", ErrAPI},
		{"req_401_id: internal server error", ErrAPI},
		{"retry_429 overloaded", ErrAPI},
		{"", ErrAPI},
	}
	for _, tt := range tests {
		if got := classifyText(tt.in, ErrAPI); got != tt.want {
			t.Errorf("classifyText(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
