package send

import (
	"strings"
	"testing"
)

func TestCodexMessageRefusalInputLimit(t *testing.T) {
	const limit = 1 << 20
	tests := []struct {
		name   string
		tool   string
		body   string
		refuse bool
	}{
		{"below limit", GateCodex, strings.Repeat("a", limit-1), false},
		{"exact limit", GateCodex, strings.Repeat("a", limit), false},
		{"over limit", GateCodex, strings.Repeat("a", limit+1), true},
		{"Unicode at limit", GateCodex, strings.Repeat("🙂", limit), false},
		{"Unicode over limit", GateCodex, strings.Repeat("界", limit+1), true},
		{"multiline over limit", GateCodex, strings.Repeat("a\n", limit/2) + "b", true},
		{"normalized CRLF", GateCodex, strings.Repeat("a\r\n", limit/2), false},
		{"other harness", GateClaude, strings.Repeat("a", limit+1), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := MessageRefusal(tt.tool, tt.body)
			if (err != nil) != tt.refuse {
				t.Fatalf("MessageRefusal() = %v, want refusal %t", err, tt.refuse)
			}
			if tt.refuse && (!strings.Contains(err.Error(), "1048576") || !strings.Contains(err.Error(), "file")) {
				t.Fatalf("refusal should explain the limit and suggest a file reference: %v", err)
			}
		})
	}
}
