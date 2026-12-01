package headscale

import (
	"strings"
	"testing"
)

func TestUsername(t *testing.T) {
	cases := []struct {
		login string
		want  string
	}{
		{"alice", "alice"},
		{"Alice-B", "alice-b"},
		{"farid.m.zakaria@gmail.com", "farid.m.zakaria@gmail.com"},

		// Escaped because headscale requires >=2 chars starting with a letter.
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

func TestUsernameRefuses(t *testing.T) {
	for _, login := range []string{"", "a b", "a/b", "a@b@c", "x.alice", "é!"} {
		if got, err := Username(login); err == nil {
			t.Errorf("Username(%q) = %q, want error", login, got)
		}
	}
}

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
			t.Errorf("config missing %q:\n%s", want, rendered)
		}
	}
}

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
				t.Errorf("relay map for %q missing %q:\n%s", c.publicURL, want, rendered)
			}
		}
	}
}

func TestSocketPathFor(t *testing.T) {
	short, err := socketPathFor("/var/lib/tabnet")
	if err != nil || short != "/var/lib/tabnet/headscale.sock" {
		t.Errorf("socketPathFor(short) = %q, %v", short, err)
	}

	deep := "/" + strings.Repeat("a-long-directory-name/", 8)
	long, err := socketPathFor(deep)
	if err != nil {
		t.Fatalf("socketPathFor(deep): %v", err)
	}
	if len(long) > maxSocketPath || strings.HasPrefix(long, deep) {
		t.Errorf("socketPathFor(deep) = %q", long)
	}
}
