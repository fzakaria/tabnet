// Package node wraps tsnet for a single tabnet member: joining with a preauth
// key, serving authenticated peer HTTP requests, fetching from peers, and
// watching peer status.
//
// Compiles both for WebAssembly (GOOS=js, wrapped by cmd/node) and native Go
// for integration tests.
package node

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/envknob"
	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/ipn/store/mem"
	"tailscale.com/tsnet"
)

const (
	// ServicePort is the HTTP port every node listens on inside WireGuard.
	ServicePort = 80

	// Polling interval for Watch.
	statusInterval = 2 * time.Second

	headerTimeout = 10 * time.Second
)

// Config configures a node joining the tailnet.
type Config struct {
	ControlURL string
	AuthKey    string
	Hostname   string

	// Dir is required by tsnet on startup even though state is kept in memory.
	Dir string

	// Store keeps the node's state, its keys among them. A node started
	// over a store that already holds a node's state is that node again,
	// with the address it had. Nil keeps the state in memory, and every
	// start is then a new node.
	Store ipn.StateStore

	// Logf receives tsnet logs; nil discards output.
	Logf func(format string, args ...any)
}

// Identity is the peer identity reported by Tailscale WhoIs for an incoming request.
type Identity struct {
	Login string `json:"login"`
	Name  string `json:"name"`
	Node  string `json:"node"`

	// Addr is the peer's bare tailnet IP (without port), matching Peer.Addr.
	Addr string `json:"addr"`
}

// Peer describes a single node in the tailnet.
type Peer struct {
	Node   string `json:"node"`
	Login  string `json:"login"`
	Addr   string `json:"addr"`
	Online bool   `json:"online"`
}

// Status is a snapshot of the local node and its peers.
type Status struct {
	State string `json:"state"`
	Self  Peer   `json:"self"`
	Peers []Peer `json:"peers"`
}

// Handler handles an authenticated peer HTTP request.
type Handler func(w http.ResponseWriter, r *http.Request, from Identity)

// Node is a running ephemeral tsnet node.
type Node struct {
	server *tsnet.Server
	client *local.Client
}

// Start joins the tailnet and blocks until the node is up.
func Start(ctx context.Context, cfg Config) (*Node, error) {
	if cfg.ControlURL == "" || cfg.AuthKey == "" {
		return nil, errors.New("node: ControlURL and AuthKey are required")
	}

	// Tailscale's client uploads its own log to Tailscale's log service
	// unless told not to. A tabnet node is nobody's Tailscale customer,
	// and its log names the members it meets, so no build uploads one.
	envknob.SetNoLogsNoSupport()

	// A node whose state is kept only in memory tells the client that the
	// node is ephemeral. The client then logs the node out when the node
	// is closed, which removes the node from the network at once.
	//
	// A node with a store of its own must not say so: the store is there
	// for the node to come back, and logging out would throw the node's
	// place away. The network still removes such a node once it has been
	// gone a while, because the key the gate gives is for an ephemeral
	// node, and that is the network's decision whatever the client says.
	store := cfg.Store
	ephemeral := store == nil
	if store == nil {
		store = new(mem.Store)
	}

	server := &tsnet.Server{
		ControlURL: cfg.ControlURL,
		AuthKey:    cfg.AuthKey,
		Hostname:   cfg.Hostname,
		Dir:        cfg.Dir,
		Store:      store,
		Ephemeral:  ephemeral,
		Logf:       cfg.Logf,
		UserLogf:   cfg.Logf,
	}

	if _, err := server.Up(ctx); err != nil {
		server.Close()
		return nil, fmt.Errorf("node: join: %w", err)
	}

	client, err := server.LocalClient()
	if err != nil {
		server.Close()
		return nil, fmt.Errorf("node: local client: %w", err)
	}

	return &Node{server: server, client: client}, nil
}

// Serve listens on ServicePort inside the tailnet, resolves each caller via
// WhoIs, and dispatches to handler. Requests with no valid WhoIs identity are
// rejected with 403.
func (n *Node) Serve(handler Handler) error {
	listener, err := n.server.Listen("tcp", fmt.Sprintf(":%d", ServicePort))
	if err != nil {
		return fmt.Errorf("node: listen: %w", err)
	}

	httpServer := &http.Server{
		ReadHeaderTimeout: headerTimeout,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			from, err := n.WhoIs(r.Context(), r.RemoteAddr)
			if err != nil {
				http.Error(w, "unknown peer", http.StatusForbidden)
				return
			}

			handler(w, r, from)
		}),
	}

	err = httpServer.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// WhoIs looks up the tailnet identity for remoteAddr.
func (n *Node) WhoIs(ctx context.Context, remoteAddr string) (Identity, error) {
	who, err := n.client.WhoIs(ctx, remoteAddr)
	if err != nil {
		return Identity{}, err
	}
	if who.UserProfile == nil || who.Node == nil {
		return Identity{}, errors.New("node: whois missing user profile")
	}

	// Strip the ephemeral source port so Addr matches Peer.Addr.
	addr := remoteAddr
	if host, _, err := net.SplitHostPort(remoteAddr); err == nil {
		addr = host
	}

	return Identity{
		Login: who.UserProfile.LoginName,
		Name:  who.UserProfile.DisplayName,
		Node:  shortName(who.Node.Name),
		Addr:  addr,
	}, nil
}

// Client returns an HTTP client that dials peers over WireGuard.
func (n *Node) Client() *http.Client {
	return n.server.HTTPClient()
}

// Status returns the current node and sorted peer list.
func (n *Node) Status(ctx context.Context) (Status, error) {
	st, err := n.client.Status(ctx)
	if err != nil {
		return Status{}, err
	}

	status := Status{State: st.BackendState}
	if st.Self != nil {
		status.Self = peerOf(st, st.Self)
	}

	for _, ps := range st.Peer {
		status.Peers = append(status.Peers, peerOf(st, ps))
	}
	sort.Slice(status.Peers, func(i, j int) bool {
		a, b := status.Peers[i], status.Peers[j]
		if a.Login != b.Login {
			return a.Login < b.Login
		}
		return a.Node < b.Node
	})

	return status, nil
}

// Watch polls Status and invokes fn immediately and whenever it changes.
func (n *Node) Watch(ctx context.Context, fn func(Status)) {
	ticker := time.NewTicker(statusInterval)
	defer ticker.Stop()

	var last string
	for {
		status, err := n.Status(ctx)
		if err == nil {
			printed := fmt.Sprintf("%+v", status)
			if printed != last {
				last = printed
				fn(status)
			}
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Close shuts down the tsnet server and disconnects from the tailnet.
func (n *Node) Close() error {
	return n.server.Close()
}

func peerOf(st *ipnstate.Status, ps *ipnstate.PeerStatus) Peer {
	peer := Peer{
		Node:   shortName(ps.DNSName),
		Online: ps.Online,
	}
	if peer.Node == "" {
		peer.Node = ps.HostName
	}

	if profile, ok := st.User[ps.UserID]; ok {
		peer.Login = profile.LoginName
	}

	// Prefer the tailnet IPv4 address for consistency with WhoIs lookups.
	for _, ip := range ps.TailscaleIPs {
		if ip.Is4() {
			peer.Addr = ip.String()
			break
		}
	}

	return peer
}

// shortName strips the domain suffix from a MagicDNS name ("alice.tabnet.internal." -> "alice").
func shortName(dnsName string) string {
	name, _, _ := strings.Cut(dnsName, ".")
	return name
}
