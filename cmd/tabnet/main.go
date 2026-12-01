// Command tabnet is the gate: the one program a tabnet network runs.
//
// It serves the page, signs visitors in, runs headscale as its child for
// the coordination, and relays the nodes' traffic. See internal/gate.
package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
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

// version and build are set by the linker (nix/package.nix): tabnet's
// own version, and the path of the build in the Nix store, which the
// page shows at its foot. A plain `go build` has neither.
var (
	version = "dev"
	build   = ""
)

const (
	// sessionKeyFile holds the key sessions are signed with, under the
	// data directory, so that a restart signs nobody out.
	sessionKeyFile = "session.key"

	// sessionKeyBytes is the key's length.
	sessionKeyBytes = 32

	// keyFileMode keeps the key from other users.
	keyFileMode = 0o600

	// verifyPath is where the coordination server says whether a node is
	// one of the network's. The relay asks it about every connection.
	verifyPath = "/verify"

	// nodeFile is the node as it is embedded, and nodePath is where the
	// page fetches it.
	nodeFile = "node.wasm.gz"
	nodePath = "/node.wasm"

	// goSourceSuffix marks the one embedded file that is not the site's.
	goSourceSuffix = ".go"

	// doorSeparator is between the kinds of door in the --door setting.
	doorSeparator = ","

	// headerTimeout bounds how long a client may take to send a
	// request's headers.
	headerTimeout = 10 * time.Second

	// shutdownGrace is how long open requests have to finish when the
	// gate stops.
	shutdownGrace = 5 * time.Second

	// The environment variables the GitHub door reads its OAuth app from.
	githubClientIDEnv     = "GITHUB_CLIENT_ID"
	githubClientSecretEnv = "GITHUB_CLIENT_SECRET"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8080", "the address to serve on")
	publicURL := flag.String("public-url", "http://localhost:8080", "the address browsers reach the gate at")
	dataDir := flag.String("data", "data", "where the gate and headscale keep their state")
	headscaleBinary := flag.String("headscale", "headscale", "the headscale program")
	doorKinds := flag.String("door", gate.DoorDev, "how visitors sign in: dev, exe or github, or several with commas between")
	maxNodes := flag.Int("max-nodes", 200, "the most tabs on the network at once")
	maxNodesPerUser := flag.Int("max-nodes-per-user", 4, "the most tabs of one visitor at once")
	showVersion := flag.Bool("version", false, "print the version and exit")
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

// options are the command line's settings.
type options struct {
	listen          string
	publicURL       string
	dataDir         string
	headscaleBinary string
	doorKinds       string
	maxNodes        int
	maxNodesPerUser int
}

// run serves the gate until a signal arrives or headscale exits.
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

	// Serve until told to stop, or until headscale is gone: a gate
	// without a coordination server lets nobody in, and whatever runs the
	// gate should start both again.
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

// network is a started gate: its handler, and what the handler runs on.
type network struct {
	// handler serves everything the gate serves.
	handler http.Handler

	// coordinator is the headscale the gate started.
	coordinator *headscale.Server

	// relay carries the nodes' traffic.
	relay *relay.Relay
}

// close stops the relay and headscale.
func (n *network) close() {
	n.relay.Close()
	n.coordinator.Close()
}

// start brings up headscale and the relay, and makes the gate's handler
// over them. The caller serves the handler at opts.publicURL.
func start(ctx context.Context, opts options) (*network, error) {
	dataDir, err := filepath.Abs(opts.dataDir)
	if err != nil {
		return nil, err
	}

	doors, err := newDoors(opts.doorKinds, opts.publicURL)
	if err != nil {
		return nil, err
	}

	files, err := siteFiles()
	if err != nil {
		return nil, err
	}

	// The coordination server.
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

	// The relay, which asks the coordination server about each node.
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

// newDoors makes the gate's doors from the --door setting: one kind, or
// several with commas between, which the page offers in that order.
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

// newDoor is the door of a kind.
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
			return nil, fmt.Errorf("the github door needs %s and %s", githubClientIDEnv, githubClientSecretEnv)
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

	return nil, fmt.Errorf("no door of the kind %q", kind)
}

// loadSessionKey reads the key sessions are signed with, and makes one
// the first time.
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

// siteFiles serves the embedded site. The node is embedded compressed
// and served that way: every browser that can run it takes gzip.
func siteFiles() (http.Handler, error) {
	node, err := fs.ReadFile(web.Files, nodeFile)
	if err != nil {
		return nil, fmt.Errorf("this build has no node in it (%s): %w", nodeFile, err)
	}

	static := http.FileServerFS(web.Files)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The files change with the build and with nothing else, and the
		// page is small, so the browser asks each time.
		w.Header().Set("Cache-Control", "no-cache")

		switch {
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
