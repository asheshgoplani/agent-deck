package mcppool

import (
	"log/slog"

	"github.com/asheshgoplani/agent-deck/internal/logging"
)

// Moved from internal/mcppool/http_pool.go.
//
// RegisterExternal registers an external HTTP server (already running)
func (p *HTTPPool) RegisterExternal(name, url string) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if _, exists := p.servers[name]; exists {
		return nil // Already registered
	}

	// Create a server entry that points to external URL
	server := NewHTTPServer(p.ctx, name, url, url, "", nil, nil, 0)
	server.mu.Lock()
	server.status = StatusRunning
	server.startedByUs = false
	server.mu.Unlock()

	p.servers[name] = server
	httpPoolLog.Info("external_server_registered", slog.String("mcp", name), slog.String("url", logging.RedactURL(url)))
	return nil
}

// Moved from internal/mcppool/http_pool.go.
//
// ListServers returns info about all HTTP servers
func (p *HTTPPool) ListServers() []HTTPServerInfo {
	p.mu.RLock()
	defer p.mu.RUnlock()

	list := make([]HTTPServerInfo, 0, len(p.servers))
	for _, server := range p.servers {
		list = append(list, HTTPServerInfo{
			Name:        server.name,
			URL:         server.url,
			Status:      server.GetStatus().String(),
			StartedByUs: server.StartedByUs(),
		})
	}
	return list
}
