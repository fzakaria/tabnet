// Package relay carries the traffic between nodes. A browser has no UDP
// and cannot be dialed, so two tabs never connect directly: each holds a
// WebSocket to the relay, and the relay passes their packets across.
//
// The packets are WireGuard's, encrypted between the two nodes. The
// relay sees who talks to whom and how much, and none of the content.
package relay

import (
	"net/http"
	"strings"

	"tailscale.com/derp/derpserver"
	"tailscale.com/types/key"
)

const (
	// probeSuffixes mark the paths nodes fetch to time a relay, as
	// opposed to the path a node connects to.
	probeSuffix   = "/probe"
	latencySuffix = "/latency-check"
)

// Relay is a running relay server.
type Relay struct {
	server *derpserver.Server
}

// New is a relay that carries packets only for nodes verifyURL vouches
// for: the coordination server is asked about each node that connects,
// so the relay is of no use to anyone outside the network.
func New(verifyURL string, logf func(format string, args ...any)) *Relay {
	// The relay's key is new each time it starts. Nodes learn the key
	// when they connect and have no copy to compare it with.
	server := derpserver.New(key.NewNode(), logf)
	server.SetVerifyClientURL(verifyURL)
	server.SetVerifyClientURLFailOpen(false)

	return &Relay{server: server}
}

// Handler serves the relay over WebSockets, which is the only way a
// browser can reach one, and answers the timing probes.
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

// Close disconnects every node.
func (r *Relay) Close() error {
	return r.server.Close()
}
