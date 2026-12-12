package core

import (
	"context"
	"strings"
)

// Moved from internal/core/registry.go.
//
// LookupCLI returns the command reached by the given CLI path.
func (r *Registry) LookupCLI(path ...string) (Def, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	id, ok := r.byCLI[strings.Join(path, " ")]
	if !ok {
		return Def{}, false
	}
	return r.byID[id], true
}

// Moved from internal/core/registry.go.
//
// RemoteAllowed reports whether the command id may be run remotely. Unknown
// ids are denied.
func (r *Registry) RemoteAllowed(id string) bool {
	d, ok := r.Lookup(id)
	return ok && d.Remote == RemoteAllow
}

// Moved from internal/core/registry.go.
//
// Invoke runs id on reg and returns the typed output. Deferred work is
// returned for the caller to run after rendering.
func Invoke[Out any](ctx context.Context, reg *Registry, id string, in any) (Out, *Result) {
	res := reg.Run(ctx, id, in)
	var zero Out
	if res.Err != nil {
		return zero, res
	}
	out, ok := res.Out.(Out)
	if !ok {
		res.Err = Errorf(CodeInternal, "command %s returned %T, want %T", id, res.Out, zero)
		return zero, res
	}
	return out, res
}
