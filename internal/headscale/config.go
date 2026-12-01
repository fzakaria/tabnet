package headscale

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// relayRegionID is the one relay region of the network. Tailscale
	// keeps 900 and above for regions of one's own.
	relayRegionID = 900

	// relayRegionCode is the region's short name, which nodes log.
	relayRegionCode = "tabnet"

	// baseDomain is the domain every node's name is under. It has to
	// differ from the gate's own domain, and it never leaves the network.
	baseDomain = "tabnet.internal"

	// escapePrefix goes before a login headscale would refuse. No door
	// yields a login that begins with the prefix (Username refuses one),
	// so an escaped name is never also someone's real name.
	escapePrefix = "x."

	// minUsernameLength is the shortest name headscale accepts.
	minUsernameLength = 2

	// defaultEphemeralTimeout is how long headscale keeps a node whose tab
	// has gone before it deletes the node. Headscale refuses a timeout
	// that is not more than 65 seconds.
	defaultEphemeralTimeout = 70 * time.Second

	// File names under Config.Dir.
	configFile   = "headscale.yaml"
	relayMapFile = "derp.yaml"
	socketFile   = "headscale.sock"
	databaseFile = "headscale.sqlite"
	noiseKeyFile = "noise_private.key"
	apiKeyFile   = "headscale.apikey"

	// maxSocketPath is the longest path a Unix socket may have on the
	// systems the gate runs on, less the terminating byte.
	maxSocketPath = 103

	// shortSocketPattern names the temporary directory the socket goes in
	// when the data directory's path is too long for one.
	shortSocketPattern = "tabnet-"

	// Ports a URL has when it names none.
	httpsPort = "443"
	httpPort  = "80"
)

// Config is how the gate runs headscale.
type Config struct {
	// Binary is the headscale program.
	Binary string

	// PublicURL is the address browsers reach the gate at. Nodes are told
	// to find both the coordination server and the relay there.
	PublicURL string

	// Dir is where headscale keeps its database, keys and socket.
	Dir string

	// ListenAddr is the loopback address headscale serves on. The gate
	// forwards the node protocol's paths there and nothing else. Empty
	// picks a free port.
	ListenAddr string

	// EphemeralTimeout is how long a node whose tab has gone stays in the
	// network. Zero is defaultEphemeralTimeout.
	EphemeralTimeout time.Duration

	// Logf receives headscale's output. Nil discards it.
	Logf func(format string, args ...any)

	// socketPath is where headscale's own command reaches it. Start sets
	// it, with socketPathFor.
	socketPath string
}

// socketPathFor is the path of headscale's socket for a data directory:
// in the directory when the path is short enough to be a socket's, and
// otherwise in a temporary directory with a short name. A data directory
// deep in a tree would else stop headscale from starting.
func socketPathFor(dir string) (string, error) {
	inDir := filepath.Join(dir, socketFile)
	if len(inDir) <= maxSocketPath {
		return inDir, nil
	}

	short, err := os.MkdirTemp("", shortSocketPattern)
	if err != nil {
		return "", fmt.Errorf("headscale: %w", err)
	}
	return filepath.Join(short, socketFile), nil
}

// Username is the headscale user name of a sign-in's login. Headscale
// wants a letter first and two characters at least, so a login that is
// neither is escaped. A login with characters outside headscale's set is
// an error: rewriting it could make it collide with another person's.
func Username(login string) (string, error) {
	name := strings.ToLower(login)
	if name == "" {
		return "", errors.New("headscale: empty login")
	}
	if strings.HasPrefix(name, escapePrefix) {
		return "", fmt.Errorf("headscale: login %q begins with the escape prefix", login)
	}

	// The characters headscale allows, of which the letters here are
	// ASCII's only.
	atCount := 0
	for _, char := range name {
		switch {
		case char >= 'a' && char <= 'z', char >= '0' && char <= '9':
		case char == '-', char == '.', char == '_':
		case char == '@':
			atCount++
		default:
			return "", fmt.Errorf("headscale: login %q has the character %q", login, char)
		}
	}
	if atCount > 1 {
		return "", fmt.Errorf("headscale: login %q has more than one @", login)
	}

	startsWithLetter := name[0] >= 'a' && name[0] <= 'z'
	if !startsWithLetter || len(name) < minUsernameLength {
		return escapePrefix + name, nil
	}
	return name, nil
}

// render is headscale's configuration file. The metrics and gRPC
// listeners are of no use to the gate, but headscale opens both, so each
// gets a loopback address of its own.
func (c Config) render(metricsAddr, grpcAddr string) string {
	timeout := c.EphemeralTimeout
	if timeout == 0 {
		timeout = defaultEphemeralTimeout
	}

	lines := []string{
		"# Written by tabnet each time it starts. Edits are lost.",
		"server_url: " + c.PublicURL,
		"listen_addr: " + c.ListenAddr,
		"metrics_listen_addr: " + metricsAddr,
		"grpc_listen_addr: " + grpcAddr,
		"grpc_allow_insecure: false",
		"unix_socket: " + c.socketPath,
		`unix_socket_permission: "0700"`,
		"noise:",
		"  private_key_path: " + filepath.Join(c.Dir, noiseKeyFile),
		"prefixes:",
		"  v4: 100.64.0.0/10",
		"  v6: fd7a:115c:a1e0::/48",
		"  allocation: sequential",
		// The relay is the gate's own (internal/relay), named by the map
		// file. Tailscale's public relays are not used.
		"derp:",
		"  server:",
		"    enabled: false",
		"  urls: []",
		"  paths:",
		"    - " + filepath.Join(c.Dir, relayMapFile),
		"  auto_update_enabled: false",
		"disable_check_updates: true",
		"node:",
		"  ephemeral:",
		"    inactivity_timeout: " + timeout.String(),
		"database:",
		"  type: sqlite",
		"  sqlite:",
		"    path: " + filepath.Join(c.Dir, databaseFile),
		"    write_ahead_log: true",
		"log:",
		"  level: info",
		"  format: text",
		// No policy file: every member may reach every other.
		"policy:",
		"  mode: file",
		`  path: ""`,
		"dns:",
		"  magic_dns: true",
		"  base_domain: " + baseDomain,
		"  override_local_dns: false",
		"  nameservers:",
		"    global: []",
		"    split: {}",
		"  search_domains: []",
		"  extra_records: []",
		"logtail:",
		"  enabled: false",
		"taildrop:",
		"  enabled: false",
		"",
	}
	return strings.Join(lines, "\n")
}

// renderRelayMap is the relay map headscale gives every node: one
// region, which is the gate at its public address. STUN is off because
// the only clients are browsers, which have no UDP.
func renderRelayMap(publicURL string) (string, error) {
	parsed, err := url.Parse(publicURL)
	if err != nil {
		return "", fmt.Errorf("headscale: public URL: %w", err)
	}
	if parsed.Hostname() == "" {
		return "", fmt.Errorf("headscale: public URL %q has no host", publicURL)
	}

	port := parsed.Port()
	if port == "" {
		port = httpsPort
		if parsed.Scheme == "http" {
			port = httpPort
		}
	}

	lines := []string{
		"# Written by tabnet each time it starts. Edits are lost.",
		"regions:",
		fmt.Sprintf("  %d:", relayRegionID),
		fmt.Sprintf("    regionid: %d", relayRegionID),
		"    regioncode: " + relayRegionCode,
		"    regionname: tabnet's own relay",
		"    nodes:",
		fmt.Sprintf("      - name: %da", relayRegionID),
		fmt.Sprintf("        regionid: %d", relayRegionID),
		"        hostname: " + parsed.Hostname(),
		"        stunport: -1",
		"        stunonly: false",
		"        derpport: " + port,
		"",
	}
	return strings.Join(lines, "\n"), nil
}
