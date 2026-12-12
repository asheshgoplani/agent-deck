package web

import "os"

// Moved from internal/web/assets.go.
//
// LoadAssets reads a manifest file from a filesystem path and returns
// an Assets instance. A missing manifest is NOT an error — the returned
// instance operates in dev mode (fallback to /static/<logical>). The
// AGENTDECK_WEB_BUNDLE=0 env var forces dev mode even if the manifest
// is present, which is the rollback lever.
func LoadAssets(manifestPath string) (*Assets, error) {
	if os.Getenv("AGENTDECK_WEB_BUNDLE") == "0" {
		return newDevAssets(), nil
	}
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		if os.IsNotExist(err) {
			return newDevAssets(), nil
		}
		return nil, err
	}
	return loadAssetsFromBytes(data)
}

// Moved from internal/web/server.go.
//
// InFlightRequests is the number of requests currently inside a handler,
// event streams excluded.
func (s *Server) InFlightRequests() int64 {
	return s.inFlight.Load()
}
