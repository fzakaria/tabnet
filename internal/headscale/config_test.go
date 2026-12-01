package headscale

import (
	"strings"
	"testing"
)

// TestUsername checks the mapping from a sign-in's login to a name
// headscale accepts, by giving it logins headscale would refuse and
// logins that must pass through untouched.
func TestUsername(t *testing.T) {
	cases := []struct {
		login string
		want  string
	}{
		// What headscale takes as it is.
		{"alice", "alice"},
		{"Alice-B", "alice-b"},
		{"farid.m.zakaria@gmail.com", "farid.m.zakaria@gmail.com"},

		// What headscale refuses: a digit first, or one character.
		{"0day", "x.0day"},
		{"a", "x.a"},
	}

	for _, c := range cases {
		got, err := Username(c.login)
		if err != nil {
			t.Errorf("Username(%q): %v", c.login, err)
			continue
		}
		if got != c.want {
			t.Errorf("Username(%q) = %q, want %q", c.login, got, c.want)
		}
	}
}

// TestUsernameRefuses checks that logins with characters no door should
// produce are an error and not silently rewritten into someone else's
// name.
func TestUsernameRefuses(t *testing.T) {
	for _, login := range []string{"", "a b", "a/b", "a@b@c", "x.alice", "é!"} {
		if got, err := Username(login); err == nil {
			t.Errorf("Username(%q) = %q, want an error", login, got)
		}
	}
}

// TestRenderConfig checks the configuration headscale is started with,
// by rendering one and looking for the settings the gate depends on.
func TestRenderConfig(t *testing.T) {
	config := Config{
		PublicURL:  "https://tabnet.example",
		Dir:        "/var/lib/tabnet",
		ListenAddr: "127.0.0.1:18080",
		socketPath: "/var/lib/tabnet/headscale.sock",
	}

	rendered := config.render("127.0.0.1:18081", "127.0.0.1:18082")
	for _, want := range []string{
		"server_url: https://tabnet.example\n",
		"listen_addr: 127.0.0.1:18080\n",
		"unix_socket: /var/lib/tabnet/headscale.sock\n",
		"    - /var/lib/tabnet/derp.yaml\n",
		"  urls: []\n",
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("config lacks %q:\n%s", want, rendered)
		}
	}
}

// TestRenderRelayMap checks the relay map headscale hands to nodes: the
// one region is the gate itself, at the public address's host and port.
func TestRenderRelayMap(t *testing.T) {
	cases := []struct {
		publicURL string
		wantHost  string
		wantPort  string
	}{
		{"https://tabnet.example", "hostname: tabnet.example\n", "derpport: 443\n"},
		{"http://localhost:8080", "hostname: localhost\n", "derpport: 8080\n"},
		{"http://plain.example", "hostname: plain.example\n", "derpport: 80\n"},
	}

	for _, c := range cases {
		rendered, err := renderRelayMap(c.publicURL)
		if err != nil {
			t.Errorf("renderRelayMap(%q): %v", c.publicURL, err)
			continue
		}
		for _, want := range []string{c.wantHost, c.wantPort} {
			if !strings.Contains(rendered, want) {
				t.Errorf("relay map of %q lacks %q:\n%s", c.publicURL, want, rendered)
			}
		}
	}
}

// TestSocketPathFor checks where headscale's socket goes: in the data
// directory when that path can be a socket's, and somewhere short when
// the data directory is too deep for one.
func TestSocketPathFor(t *testing.T) {
	short, err := socketPathFor("/var/lib/tabnet")
	if err != nil || short != "/var/lib/tabnet/headscale.sock" {
		t.Errorf("socketPathFor of a short directory = %q, %v", short, err)
	}

	deep := "/" + strings.Repeat("a-long-directory-name/", 8)
	long, err := socketPathFor(deep)
	if err != nil {
		t.Fatalf("socketPathFor of a deep directory: %v", err)
	}
	if len(long) > maxSocketPath || strings.HasPrefix(long, deep) {
		t.Errorf("socketPathFor of a deep directory = %q", long)
	}
}
