// Package node is one member of the network: it joins with a key from
// the gate, serves requests from other members, makes requests to them,
// and says who each one is.
//
// The package builds for a browser (GOOS=js), where cmd/node wraps it
// for the page, and for an ordinary machine, where the tests run it.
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
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/ipn/store/mem"
	"tailscale.com/tsnet"
)

const (
	// ServicePort is the one port every member serves on. The network
	// carries the request encrypted, so the port is plain HTTP.
	ServicePort = 80

	// statusInterval is how often Watch asks the node for its view of the
	// network.
	statusInterval = 2 * time.Second

	// headerTimeout bounds how long a peer may take to send a request's
	// headers.
	headerTimeout = 10 * time.Second
)

// Config is what a node needs to join.
type Config struct {
	// ControlURL is the gate's address, which is also the coordination
	// server's.
	ControlURL string

	// AuthKey is the single-use key the gate gave after a sign-in.
	AuthKey string

	// Hostname is the name the node asks for. The coordination server may
	// add a suffix to keep names unique.
	Hostname string

	// Dir is a directory tsnet insists on, although the node keeps its
	// state in memory and writes nothing there.
	Dir string

	// Logf receives the node's own logging. Nil discards it.
	Logf func(format string, args ...any)
}

// Identity is who a request came from, as the network reports it. The
// peer cannot choose any of these fields.
type Identity struct {
	// Login is the name the peer signed in with at the gate.
	Login string `json:"login"`

	// Name is the display name of that sign-in, which may be empty.
	Name string `json:"name"`

	// Node is the name of the peer's node.
	Node string `json:"node"`

	// Addr is the peer's address on the network, without a port: the
	// same address the peer is listed under among the members.
	Addr string `json:"addr"`
}

// Peer is one member of the network as this node sees it.
type Peer struct {
	// Node is the member's node name, without the network's domain.
	Node string `json:"node"`

	// Login is the name the member signed in with.
	Login string `json:"login"`

	// Addr is the member's IPv4 address on the network.
	Addr string `json:"addr"`

	// Online says whether the coordination server has a connection from
	// the member.
	Online bool `json:"online"`
}

// Status is the node's view of the network.
type Status struct {
	// State is the node's own state: "Starting", "Running" and so on.
	State string `json:"state"`

	// Self is this node.
	Self Peer `json:"self"`

	// Peers are the other members, sorted by login and then node.
	Peers []Peer `json:"peers"`
}

// Handler answers one request from a peer.
type Handler func(w http.ResponseWriter, r *http.Request, from Identity)

// Node is a member of the network.
type Node struct {
	server *tsnet.Server
	client *local.Client
}

// Start joins the network and returns once the node is running.
func Start(ctx context.Context, cfg Config) (*Node, error) {
	if cfg.ControlURL == "" || cfg.AuthKey == "" {
		return nil, errors.New("node: ControlURL and AuthKey are required")
	}

	// The node is ephemeral and its key lives in memory: closing the tab
	// is leaving the network, and the next visit is a new node.
	server := &tsnet.Server{
		ControlURL: cfg.ControlURL,
		AuthKey:    cfg.AuthKey,
		Hostname:   cfg.Hostname,
		Dir:        cfg.Dir,
		Store:      new(mem.Store),
		Ephemeral:  true,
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

// Serve answers peers' requests on ServicePort until the node closes.
// Each request is handed over with the identity of its sender; a request
// whose sender the network cannot name is refused.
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
				http.Error(w, "the network does not know you", http.StatusForbidden)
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

// WhoIs names the member behind an address of the network.
func (n *Node) WhoIs(ctx context.Context, remoteAddr string) (Identity, error) {
	who, err := n.client.WhoIs(ctx, remoteAddr)
	if err != nil {
		return Identity{}, err
	}
	if who.UserProfile == nil || who.Node == nil {
		return Identity{}, errors.New("node: whois has no user")
	}

	// The address without the port a request happened to leave from, so
	// that the address is the one the peer is listed under and the one
	// to answer the peer at.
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

// Client makes requests to peers, by their address on the network.
func (n *Node) Client() *http.Client {
	return n.server.HTTPClient()
}

// Status is the node's current view of the network.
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

// Watch calls fn with the status now, and again each time the status is
// seen to have changed, until ctx is done.
func (n *Node) Watch(ctx context.Context, fn func(Status)) {
	ticker := time.NewTicker(statusInterval)
	defer ticker.Stop()

	var last string
	for {
		status, err := n.Status(ctx)
		if err == nil {
			// The status is small, so its printed form is the cheapest
			// way to tell two of them apart.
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

// Close leaves the network.
func (n *Node) Close() error {
	return n.server.Close()
}

// peerOf is one member of a tailscale status as a Peer.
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

	// The first IPv4 address is the one the pages use: every member has
	// one, and it is the form WhoIs is asked about.
	for _, ip := range ps.TailscaleIPs {
		if ip.Is4() {
			peer.Addr = ip.String()
			break
		}
	}

	return peer
}

// shortName is a node's name without the network's domain: "alice" of
// "alice.tabnet.internal.".
func shortName(dnsName string) string {
	name, _, _ := strings.Cut(dnsName, ".")
	return name
}
