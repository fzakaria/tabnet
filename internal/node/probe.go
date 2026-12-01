package node

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// relayPathPrefix is the start of every path the relay answers, the
// probes among them.
const relayPathPrefix = "/derp/"

// probeTransport sends the relay's probes to the relay's real address.
//
// A node that can only make HTTP requests, as a browser tab can, times
// the relay by asking https://<relay's host>/derp/probe: always HTTPS
// and always the usual port, whatever the relay map says. A gate on
// another port, or without TLS, is not at that address. The tab's
// request then fails, and the page's content policy logs an error for
// each one.
type probeTransport struct {
	// base makes the requests.
	base http.RoundTripper

	// relay is the gate's address, where the relay is: a scheme and a
	// host, with a port if the gate has one.
	relay *url.URL
}

// ProbeTransport wraps a transport so that requests for the relay's
// paths on the control URL's host go to the control URL's own scheme and
// port. Every other request passes through unchanged. The relay shares
// the control URL's address because the gate serves both.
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

	// A transport must not change the caller's request, so the request
	// that goes out is a copy with its own address.
	redirected := request.Clone(request.Context())
	address := *request.URL
	address.Scheme = p.relay.Scheme
	address.Host = p.relay.Host
	redirected.URL = &address
	redirected.Host = p.relay.Host

	return p.base.RoundTrip(redirected)
}
