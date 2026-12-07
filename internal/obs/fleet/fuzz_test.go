package fleet_test

import (
	"bytes"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/fleet"
	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
)

// ParseSnapshot reads files another box wrote: any input must not panic,
// and whatever it accepts must merge and render without panicking.
func FuzzParseSnapshot(f *testing.F) {
	f.Add([]byte(`{"schema":"agent-deck.snapshot/v1","box":"a","taken_at":"2026-12-06T12:00:00Z"}`))
	f.Add([]byte(`{"schema":"agent-deck.snapshot/v1","box":"a","taken_at":"2026-12-06T12:00:00Z","sessions":[{"id":"x","usage":{"known":true,"today":{"input":-1}}}],"security":{"unsafe":[{"kind":"\u001b[31m"}]}}`))
	f.Add([]byte(`{"schema":"agent-deck.snapshot/v1","box":"a","taken_at":"0001-01-01T00:00:00Z","totals":{"usage":{"known":true,"last_7d":{"input":9223372036854775807}}}}`))
	f.Add([]byte(`null`))
	f.Fuzz(func(t *testing.T, data []byte) {
		snap, err := fleet.ParseSnapshot(data)
		if err != nil {
			return
		}
		v := fleet.Merge(nil, []*fleet.Snapshot{snap}, nil, time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC), fleet.DefaultStaleAfter)
		for _, format := range []stats.Format{stats.FormatText, stats.FormatMarkdown, stats.FormatJSON} {
			var buf bytes.Buffer
			if err := fleet.Render(&buf, v, format); err != nil {
				t.Fatalf("render: %v", err)
			}
			if bytes.ContainsRune(buf.Bytes(), 0x1b) && format != stats.FormatJSON {
				t.Fatalf("terminal escape reached the text output")
			}
		}
	})
}
