package logging

import (
	"bytes"
	"io"
	"sync"
)

// RedactedSecret replaces every registered secret in a log record.
const RedactedSecret = "<redacted>"

// minRedactedSecretLen keeps short values out of the list: replacing a
// common word in every record would garble the log and hide nothing.
const minRedactedSecretLen = 16

var (
	redactMu      sync.RWMutex
	redactSecrets [][]byte
)

// RedactSecret registers a secret (the generated web owner token) that no
// log record may contain from now on, for the life of the process: every
// record written to debug.log and the ring buffer has it replaced with
// RedactedSecret, whichever component logs it. Secrets shorter than 16
// bytes are ignored.
func RedactSecret(secret string) {
	if len(secret) < minRedactedSecretLen {
		return
	}
	redactMu.Lock()
	defer redactMu.Unlock()
	for _, s := range redactSecrets {
		if string(s) == secret {
			return
		}
	}
	redactSecrets = append(redactSecrets, []byte(secret))
}

// redactingWriter replaces the registered secrets in each write. slog
// handlers write one whole record per Write, so a secret is never split
// across two writes.
type redactingWriter struct{ w io.Writer }

func (r redactingWriter) Write(p []byte) (int, error) {
	redactMu.RLock()
	out := p
	for _, s := range redactSecrets {
		if bytes.Contains(out, s) {
			out = bytes.ReplaceAll(out, s, []byte(RedactedSecret))
		}
	}
	redactMu.RUnlock()
	if _, err := r.w.Write(out); err != nil {
		return 0, err
	}
	return len(p), nil
}
