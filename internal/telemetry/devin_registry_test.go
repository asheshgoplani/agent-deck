package telemetry

import "testing"

func TestDevinToolRegistryAppended(t *testing.T) {
	if got := NormalizeTool("devin"); got != "devin" {
		t.Fatalf("NormalizeTool(devin) = %q, want devin", got)
	}
	if got := ToolBit("devin"); got != 1<<13 {
		t.Fatalf("ToolBit(devin) = %d, want %d", got, 1<<13)
	}
	if got := ToolBit("kimi"); got != 1<<12 {
		t.Fatalf("ToolBit(kimi) = %d, want existing bit %d", got, 1<<12)
	}
}
