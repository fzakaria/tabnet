package node

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

const relayPathPrefix = "/derp/"

// probeTransport rewrites DERP latency probe URLs to match the gate's actual
// scheme and port.
//
// In WebAssembly, Tailscale probes relays at https://<host>/derp/probe
// regardless of the port or scheme in the DERP map. When running locally on
// http://localhost:8080, those probes fail and generate CSP violations unless
// rewritten here.
type probeTransport struct {
	base  http.RoundTripper
	relay *url.URL
}

// ProbeTransport wraps base so /derp/* requests targeting controlURL's hostname
// use controlURL's scheme and host:port. Other requests pass through unchanged.
func ProbeTransport(controlURL string, base http.RoundTripper) (http.RoundTripper, error) {
	relay, err := url.Parse(controlURL)
	if err != nil {
		return nil, fmt.Errorf("node: control URL %q: %w", controlURL, err)
	}
	if relay.Host == "" {
		return nil, fmt.Errorf("node: control URL %q has no host", controlURL)
	}

	return &probeTransport{base: base, relay: relay}, nil
}

func (p *probeTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	isRelayPath := strings.HasPrefix(request.URL.Path, relayPathPrefix)
	isRelayHost := request.URL.Hostname() == p.relay.Hostname()
	if !isRelayPath || !isRelayHost {
		return p.base.RoundTrip(request)
	}

	// Clone before mutating per the http.RoundTripper contract.
	redirected := request.Clone(request.Context())
	address := *request.URL
	address.Scheme = p.relay.Scheme
	address.Host = p.relay.Host
	redirected.URL = &address
	redirected.Host = p.relay.Host

	return p.base.RoundTrip(redirected)
}
