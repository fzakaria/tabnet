// Command tabnet runs the tabnet server ("the gate"): static web UI, auth,
// embedded DERP relay, and a supervised headscale child process.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"html"
	"io/fs"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/fzakaria/tabnet/internal/gate"
	"github.com/fzakaria/tabnet/internal/headscale"
	"github.com/fzakaria/tabnet/internal/relay"
	"github.com/fzakaria/tabnet/web"
)

// version and build are injected via -ldflags in nix/package.nix.
var (
	version = "dev"
	build   = ""
)

const (
	// sessionKeyFile stores the HMAC key for session cookies under dataDir
	// so restarts don't invalidate active sessions.
	sessionKeyFile = "session.key"

	sessionKeyBytes = 32
	keyFileMode     = 0o600

	// verifyPath is headscale's DERP client verification endpoint.
	verifyPath = "/verify"

	// Embedded Wasm binary filename and public URL path.
	nodeFile = "node.wasm.gz"
	nodePath = "/node.wasm"

	// pageFile is the embedded page and pagePath where the page is served.
	// publicURLPlaceholder is what the page has where the gate's public
	// address goes.
	pageFile             = "index.html"
	pagePath             = "/"
	publicURLPlaceholder = "{{PUBLIC_URL}}"

	// Excluded from static serving (web/embed.go sits in the embedded FS).
	goSourceSuffix = ".go"

	doorSeparator = ","

	headerTimeout = 10 * time.Second
	shutdownGrace = 5 * time.Second

	githubClientIDEnv     = "GITHUB_CLIENT_ID"
	githubClientSecretEnv = "GITHUB_CLIENT_SECRET"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8080", "listen address")
	publicURL := flag.String("public-url", "http://localhost:8080", "public URL browsers use to reach tabnet")
	dataDir := flag.String("data", "data", "state directory for tabnet and headscale")
	headscaleBinary := flag.String("headscale", "headscale", "path to headscale binary")
	doorKinds := flag.String("door", gate.DoorDev, "comma-separated auth doors: dev, exe, github")
	maxNodes := flag.Int("max-nodes", 200, "max concurrent online tabs across the network")
	maxNodesPerUser := flag.Int("max-nodes-per-user", 4, "max concurrent online tabs per user")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println(version, build)
		return
	}

	if err := run(options{
		listen:          *listen,
		publicURL:       strings.TrimRight(*publicURL, "/"),
		dataDir:         *dataDir,
		headscaleBinary: *headscaleBinary,
		doorKinds:       *doorKinds,
		maxNodes:        *maxNodes,
		maxNodesPerUser: *maxNodesPerUser,
	}); err != nil {
		log.Fatalf("tabnet: %v", err)
	}
}

type options struct {
	listen          string
	publicURL       string
	dataDir         string
	headscaleBinary string
	doorKinds       string
	maxNodes        int
	maxNodesPerUser int
}

// run starts tabnet and serves until interrupted or headscale exits.
func run(opts options) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	network, err := start(ctx, opts)
	if err != nil {
		return err
	}
	defer network.close()

	server := &http.Server{
		Addr:              opts.listen,
		Handler:           network.handler,
		ReadHeaderTimeout: headerTimeout,
	}

	// Exit if headscale dies so the supervisor (e.g. systemd) restarts both together.
	failed := make(chan error, 1)
	go func() { failed <- server.ListenAndServe() }()
	log.Printf("tabnet %s: serving %s on %s, door %q", version, opts.publicURL, opts.listen, opts.doorKinds)

	select {
	case err := <-failed:
		return err
	case <-network.coordinator.Exited():
		return errors.New("headscale exited")
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	return server.Shutdown(shutdownCtx)
}

type network struct {
	handler     http.Handler
	coordinator *headscale.Server
	relay       *relay.Relay
}

func (n *network) close() {
	n.relay.Close()
	n.coordinator.Close()
}

// start launches headscale and the DERP relay, then wires up the gate handler.
func start(ctx context.Context, opts options) (*network, error) {
	dataDir, err := filepath.Abs(opts.dataDir)
	if err != nil {
		return nil, err
	}

	doors, err := newDoors(opts.doorKinds, opts.publicURL)
	if err != nil {
		return nil, err
	}

	files, err := siteFiles(opts.publicURL)
	if err != nil {
		return nil, err
	}

	coordinator, err := headscale.Start(ctx, headscale.Config{
		Binary:    opts.headscaleBinary,
		PublicURL: opts.publicURL,
		Dir:       dataDir,
		Logf:      log.Printf,
	})
	if err != nil {
		return nil, err
	}

	coordinatorURL, err := url.Parse(coordinator.URL)
	if err != nil {
		coordinator.Close()
		return nil, err
	}

	sessionKey, err := loadSessionKey(filepath.Join(dataDir, sessionKeyFile))
	if err != nil {
		coordinator.Close()
		return nil, err
	}

	relayServer := relay.New(coordinator.URL+verifyPath, log.Printf)

	handler, err := gate.New(gate.Config{
		PublicURL:       opts.publicURL,
		Doors:           doors,
		Coordinator:     coordinator,
		SessionKey:      sessionKey,
		MaxNodes:        opts.maxNodes,
		MaxNodesPerUser: opts.maxNodesPerUser,
		Control:         httputil.NewSingleHostReverseProxy(coordinatorURL),
		Relay:           relayServer.Handler(),
		Files:           files,
		Build:           build,
	})
	if err != nil {
		relayServer.Close()
		coordinator.Close()
		return nil, err
	}

	return &network{handler: handler, coordinator: coordinator, relay: relayServer}, nil
}

// newDoors parses the comma-separated --door flag into Door implementations,
// preserving order.
func newDoors(setting, publicURL string) ([]gate.Door, error) {
	var doors []gate.Door

	for _, kind := range strings.Split(setting, doorSeparator) {
		door, err := newDoor(strings.TrimSpace(kind), publicURL)
		if err != nil {
			return nil, err
		}
		doors = append(doors, door)
	}

	return doors, nil
}

func newDoor(kind, publicURL string) (gate.Door, error) {
	switch kind {
	case gate.DoorDev:
		return gate.NewDevDoor(publicURL)

	case gate.DoorExe:
		return gate.ExeDoor{}, nil

	case gate.DoorGitHub:
		clientID := os.Getenv(githubClientIDEnv)
		clientSecret := os.Getenv(githubClientSecretEnv)
		if clientID == "" || clientSecret == "" {
			return nil, fmt.Errorf("github door requires %s and %s", githubClientIDEnv, githubClientSecretEnv)
		}
		return &gate.GitHubDoor{
			ClientID:     clientID,
			ClientSecret: clientSecret,
			PublicURL:    publicURL,
			AuthorizeURL: gate.GitHubAuthorizeURL,
			TokenURL:     gate.GitHubTokenURL,
			UserURL:      gate.GitHubUserURL,
		}, nil
	}

	return nil, fmt.Errorf("unknown door %q", kind)
}

// loadSessionKey reads the session signing key from path, generating and
// saving a new 32-byte key on first run.
func loadSessionKey(path string) ([]byte, error) {
	if key, err := os.ReadFile(path); err == nil && len(key) == sessionKeyBytes {
		return key, nil
	}

	key := make([]byte, sessionKeyBytes)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, key, keyFileMode); err != nil {
		return nil, err
	}
	return key, nil
}

// siteFiles serves embedded static assets, returning node.wasm pre-compressed
// with gzip.
//
// The page is served with the gate's public address filled in. A link
// preview reads the address of the page's picture from the page and takes
// only a whole address, which the page cannot hold until the gate is told
// where it is.
func siteFiles(publicURL string) (http.Handler, error) {
	node, err := fs.ReadFile(web.Files, nodeFile)
	if err != nil {
		return nil, fmt.Errorf("missing embedded wasm node (%s): %w", nodeFile, err)
	}

	template, err := fs.ReadFile(web.Files, pageFile)
	if err != nil {
		return nil, fmt.Errorf("missing embedded page (%s): %w", pageFile, err)
	}
	address := html.EscapeString(strings.TrimRight(publicURL, "/"))
	page := bytes.ReplaceAll(template, []byte(publicURLPlaceholder), []byte(address))

	static := http.FileServerFS(web.Files)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Revalidate on each load since assets only change across builds.
		w.Header().Set("Cache-Control", "no-cache")

		switch {
		case r.URL.Path == pagePath:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write(page)

		case r.URL.Path == nodePath:
			w.Header().Set("Content-Type", "application/wasm")
			w.Header().Set("Content-Encoding", "gzip")
			w.Write(node)

		case strings.HasSuffix(r.URL.Path, goSourceSuffix), r.URL.Path == "/"+nodeFile:
			http.NotFound(w, r)

		default:
			static.ServeHTTP(w, r)
		}
	}), nil
}
