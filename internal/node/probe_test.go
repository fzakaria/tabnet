package node

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// recordingTransport is a transport that answers every request itself
// and remembers the address of the last one.
type recordingTransport struct {
	lastURL string
}

func (r *recordingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	r.lastURL = request.URL.String()
	return httptest.NewRecorder().Result(), nil
}

// TestProbeTransport checks where the relay's probes go. Tailscale's
// client asks https://<relay's host>/derp/probe whatever port and
// scheme the relay has, so the transport has to send exactly those
// requests to the control URL's own address and leave every other
// request alone. Each case sends one request through the transport and
// compares the address the transport underneath was asked for.
func TestProbeTransport(t *testing.T) {
	cases := []struct {
		name       string
		controlURL string
		asked      string
		want       string
	}{
		{
			name:       "a gate on a port without TLS",
			controlURL: "http://localhost:8080",
			asked:      "https://localhost/derp/probe",
			want:       "http://localhost:8080/derp/probe",
		},
		{
			name:       "the latency check on the same gate",
			controlURL: "http://localhost:8080",
			asked:      "https://localhost/derp/latency-check",
			want:       "http://localhost:8080/derp/latency-check",
		},
		{
			name:       "a gate on the usual HTTPS port",
			controlURL: "https://tabnet.example",
			asked:      "https://tabnet.example/derp/probe",
			want:       "https://tabnet.example/derp/probe",
		},
		{
			name:       "another host's relay",
			controlURL: "http://localhost:8080",
			asked:      "https://relay.example/derp/probe",
			want:       "https://relay.example/derp/probe",
		},
		{
			name:       "a path that is not the relay's",
			controlURL: "http://localhost:8080",
			asked:      "https://localhost/api/session",
			want:       "https://localhost/api/session",
		},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			base := &recordingTransport{}
			transport, err := ProbeTransport(test.controlURL, base)
			if err != nil {
				t.Fatalf("ProbeTransport: %v", err)
			}

			request := httptest.NewRequest(http.MethodHead, test.asked, nil)
			if _, err := transport.RoundTrip(request); err != nil {
				t.Fatalf("RoundTrip: %v", err)
			}

			if base.lastURL != test.want {
				t.Errorf("asked %s, the request went to %s, want %s", test.asked, base.lastURL, test.want)
			}
			if got := request.URL.String(); got != test.asked {
				t.Errorf("the caller's request was changed to %s", got)
			}
		})
	}
}
