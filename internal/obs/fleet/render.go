package fleet

import (
	"io"

	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
)

// Render writes the fleet view as text, Markdown or JSON.
func Render(w io.Writer, v *View, f stats.Format) error { return errNotImplemented }
