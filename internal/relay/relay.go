// Package relay wraps Tailscale's DERP server over WebSockets. Because browser
// tabs cannot use UDP or accept inbound connections, all peer-to-peer WireGuard
// traffic is relayed through this server.
//
// Payloads remain end-to-end encrypted between peers; the relay only observes
// node public keys and traffic volume.
package relay

import (
	"net/http"
	"strings"

	"tailscale.com/derp/derpserver"
	"tailscale.com/types/key"
)

const (
	probeSuffix   = "/probe"
	latencySuffix = "/latency-check"
)

// Relay is an embedded DERP relay server.
type Relay struct {
	server *derpserver.Server
}

// New creates a DERP server that validates connecting nodes against verifyURL
// (headscale's /verify endpoint) so external clients cannot use the relay.
func New(verifyURL string, logf func(format string, args ...any)) *Relay {
	// Generate an ephemeral server key per startup; clients don't pin DERP keys.
	server := derpserver.New(key.NewNode(), logf)
	server.SetVerifyClientURL(verifyURL)
	server.SetVerifyClientURLFailOpen(false)

	return &Relay{server: server}
}

// Handler returns an HTTP handler serving WebSocket DERP connections and
// /probe + /latency-check endpoints.
func (r *Relay) Handler() http.Handler {
	connect := derpserver.AddWebSocketSupport(r.server, derpserver.Handler(r.server))

	return http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		path := request.URL.Path
		if strings.HasSuffix(path, probeSuffix) || strings.HasSuffix(path, latencySuffix) {
			derpserver.ProbeHandler(w, request)
			return
		}

		connect.ServeHTTP(w, request)
	})
}

// Close shuts down the DERP server and disconnects all clients.
func (r *Relay) Close() error {
	return r.server.Close()
}
