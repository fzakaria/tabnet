package node

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

type recordingTransport struct {
	lastURL string
}

func (r *recordingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	r.lastURL = request.URL.String()
	return httptest.NewRecorder().Result(), nil
}

func TestProbeTransport(t *testing.T) {
	cases := []struct {
		name       string
		controlURL string
		asked      string
		want       string
	}{
		{
			name:       "http with custom port",
			controlURL: "http://localhost:8080",
			asked:      "https://localhost/derp/probe",
			want:       "http://localhost:8080/derp/probe",
		},
		{
			name:       "latency check with custom port",
			controlURL: "http://localhost:8080",
			asked:      "https://localhost/derp/latency-check",
			want:       "http://localhost:8080/derp/latency-check",
		},
		{
			name:       "standard https port",
			controlURL: "https://tabnet.example",
			asked:      "https://tabnet.example/derp/probe",
			want:       "https://tabnet.example/derp/probe",
		},
		{
			name:       "different host untouched",
			controlURL: "http://localhost:8080",
			asked:      "https://relay.example/derp/probe",
			want:       "https://relay.example/derp/probe",
		},
		{
			name:       "non-derp path untouched",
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
				t.Errorf("request %s routed to %s, want %s", test.asked, base.lastURL, test.want)
			}
			if got := request.URL.String(); got != test.asked {
				t.Errorf("caller request mutated to %s", got)
			}
		})
	}
}
