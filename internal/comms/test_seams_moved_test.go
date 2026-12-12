package comms

import (
	"fmt"
	"strings"
	"time"
)

// Moved from internal/comms/render.go.
//
// Age renders how long ago a record was committed, for human listings.
func Age(r Record, now time.Time) string {
	t := time.UnixMilli(r.TRecord)
	if r.TRecord == 0 {
		t = IDTime(r.ID)
	}
	if t.IsZero() {
		return "?"
	}
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// Moved from internal/comms/ulid.go.
//
// IDTime decodes the millisecond timestamp of a ULID (zero time when the id
// is malformed).
func IDTime(id string) time.Time {
	if len(id) != 26 {
		return time.Time{}
	}
	var ms int64
	for i := 0; i < 10; i++ {
		v := decodeChar(id[i])
		if v < 0 {
			return time.Time{}
		}
		ms = ms<<5 | int64(v)
	}
	return time.UnixMilli(ms)
}

// Moved from internal/comms/ulid.go.
//
// decodeChar returns the value of one Crockford base32 character, case
// insensitive, or -1 for a character outside the alphabet.
func decodeChar(c byte) int {
	if c >= 'a' && c <= 'z' {
		c -= 'a' - 'A'
	}
	return strings.IndexByte(crockford, c)
}
