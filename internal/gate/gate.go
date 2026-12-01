// Package gate is the one public server of the network: the front door.
//
// A visitor signs in at the gate's door and the gate gives their tab a
// single-use key for the network. Everything a tab needs after that is
// also behind the gate's one address: the page, the coordination
// server's node protocol, and the relay.
package gate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/fzakaria/tabnet/internal/headscale"
)

const (
	// The gate's own API.
	sessionPath = "/api/session"
	joinPath    = "/api/join"
	signOutPath = "/api/sign-out"

	// The node protocol's two paths, which go to the coordination
	// server: its public key, and the connection every node holds.
	controlKeyPath     = "/key"
	controlUpgradePath = "/ts2021"

	// The relay's paths: the relay itself, and the checks nodes time to
	// pick a relay.
	relayPath        = "/derp"
	relayProbePath   = "/derp/probe"
	relayLatencyPath = "/derp/latency-check"

	// guardHeader has to be on every request that changes something. A
	// page of another site cannot add a header to a request it sends
	// here, so the header tells the gate's own page from a forged form.
	guardHeader = "X-Tabnet"
	guardValue  = "1"

	// keyLifetime is how long a tab has to use the key it was given.
	keyLifetime = 2 * time.Minute

	// defaultNodeName is the node name of a login with nothing in it that
	// a DNS label allows.
	defaultNodeName = "tab"

	// maxNodeNameLength keeps a node name within a DNS label, with room
	// for the suffix the coordination server adds to a name that is
	// taken.
	maxNodeNameLength = 40

	// contentPolicy is what the page may load and run: its own files and
	// WebAssembly, and connections to the gate. A script injected into
	// the page could take the node's key, and the policy is what stands
	// in the way of one.
	contentPolicy = "default-src 'self'; " +
		"script-src 'self' 'wasm-unsafe-eval'; " +
		"style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data: blob:; " +
		"connect-src 'self' ws: wss:; " +
		"frame-ancestors 'none'; " +
		"base-uri 'none'; " +
		"form-action 'self'"
)

// Coordinator is what the gate asks of the coordination server.
type Coordinator interface {
	// EnsureUser returns the user with a name, making one if there is
	// none.
	EnsureUser(ctx context.Context, name, displayName string) (headscale.User, error)

	// CreateKey makes a key that registers one node for a user.
	CreateKey(ctx context.Context, user headscale.User, lifetime time.Duration) (string, error)

	// Nodes lists every node of the network.
	Nodes(ctx context.Context) ([]headscale.Node, error)
}

// Config is what a gate is made of.
type Config struct {
	// PublicURL is the address browsers reach the gate at.
	PublicURL string

	// Doors are the ways a visitor may prove who they are, in the order
	// the page offers them. There has to be one at least, and no two of
	// one kind.
	Doors []Door

	// Coordinator is the coordination server's API.
	Coordinator Coordinator

	// SessionKey signs the sessions.
	SessionKey []byte

	// MaxNodes is the most tabs the network takes at once, and
	// MaxNodesPerUser the most of one visitor's.
	MaxNodes        int
	MaxNodesPerUser int

	// Control serves the node protocol, Relay the relay, and Files the
	// page.
	Control http.Handler
	Relay   http.Handler
	Files   http.Handler

	// Build names the build the gate is, for the foot of the page, and
	// is empty for a build that does not know.
	Build string

	// Now is the clock. Nil is the real one.
	Now func() time.Time
}

// sessionAnswer is what the page learns about its visitor.
type sessionAnswer struct {
	// Doors is the kind of each of the gate's doors, in the order the
	// page should offer them.
	Doors []string `json:"doors"`

	// Login and Name are the visitor's, and empty if nobody is signed in.
	Login string `json:"login"`
	Name  string `json:"name"`

	// Build names the build the gate is, for the foot of the page.
	Build string `json:"build"`
}

// joinAnswer is what a tab needs to become a node.
type joinAnswer struct {
	// ControlURL is where the node finds the coordination server.
	ControlURL string `json:"controlURL"`

	// AuthKey registers one node, once.
	AuthKey string `json:"authKey"`

	// Hostname is the name the node should ask for.
	Hostname string `json:"hostname"`

	// Login is the name the network will report for the node.
	Login string `json:"login"`
}

// gate is the http.Handler New returns.
type gate struct {
	config   Config
	sessions sessions
	mux      *http.ServeMux
}

// New is the gate's handler.
func New(config Config) (http.Handler, error) {
	if len(config.Doors) == 0 || config.Coordinator == nil {
		return nil, errors.New("gate: a door and a coordinator are required")
	}
	if len(config.SessionKey) == 0 {
		return nil, errors.New("gate: a session key is required")
	}
	if config.Now == nil {
		config.Now = time.Now
	}

	g := &gate{
		config: config,
		sessions: sessions{
			key:    config.SessionKey,
			secure: strings.HasPrefix(config.PublicURL, "https://"),
		},
		mux: http.NewServeMux(),
	}

	// The gate's own API.
	g.mux.HandleFunc("GET "+sessionPath, g.handleSession)
	g.mux.HandleFunc("POST "+joinPath, g.handleJoin)
	g.mux.HandleFunc("POST "+signOutPath, g.handleSignOut)

	// Each door's pages, which end in a session and a return to the
	// page. Two doors of one kind would claim the same paths.
	kinds := make(map[string]bool)
	for _, door := range config.Doors {
		if kinds[door.Kind()] {
			return nil, fmt.Errorf("gate: two doors of the kind %q", door.Kind())
		}
		kinds[door.Kind()] = true

		door.Register(g.mux, func(w http.ResponseWriter, r *http.Request, identity Identity) {
			g.sessions.issue(w, identity, config.Now())
			http.Redirect(w, r, "/", http.StatusSeeOther)
		})
	}

	// The coordination server and the relay. No other path of the
	// coordination server is reachable from outside: its own API stays
	// on loopback.
	g.mux.Handle(controlKeyPath, config.Control)
	g.mux.Handle(controlUpgradePath, config.Control)
	g.mux.Handle(relayPath, config.Relay)
	g.mux.Handle(relayProbePath, config.Relay)
	g.mux.Handle(relayLatencyPath, config.Relay)

	// The page.
	g.mux.Handle("/", withContentPolicy(config.Files))

	return g.mux, nil
}

// identify is the visitor behind a request: whoever the request's
// session says, which is whoever a door signed in.
func (g *gate) identify(r *http.Request) (Identity, bool) {
	return g.sessions.read(r, g.config.Now())
}

// handleSession tells the page who its visitor is.
func (g *gate) handleSession(w http.ResponseWriter, r *http.Request) {
	answer := sessionAnswer{Build: g.config.Build}
	for _, door := range g.config.Doors {
		answer.Doors = append(answer.Doors, door.Kind())
	}

	if identity, ok := g.identify(r); ok {
		answer.Login = identity.Login
		answer.Name = identity.Name
	}

	writeJSON(w, http.StatusOK, answer)
}

// handleSignOut ends the visitor's session.
func (g *gate) handleSignOut(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(guardHeader) != guardValue {
		http.Error(w, "not from the page", http.StatusForbidden)
		return
	}

	g.sessions.clear(w)
	w.WriteHeader(http.StatusNoContent)
}

// handleJoin gives a signed-in visitor's tab a key for the network.
func (g *gate) handleJoin(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(guardHeader) != guardValue {
		http.Error(w, "not from the page", http.StatusForbidden)
		return
	}

	identity, ok := g.identify(r)
	if !ok {
		http.Error(w, "sign in first", http.StatusUnauthorized)
		return
	}

	username, err := headscale.Username(identity.Login)
	if err != nil {
		http.Error(w, "the network cannot name this login", http.StatusBadRequest)
		return
	}

	// The limits count tabs that are open now. A node whose tab has gone
	// stays listed for a minute or so and is not counted.
	nodes, err := g.config.Coordinator.Nodes(r.Context())
	if err != nil {
		http.Error(w, "the coordination server did not answer", http.StatusBadGateway)
		return
	}
	online, own := 0, 0
	for _, node := range nodes {
		if !node.Online {
			continue
		}
		online++
		if node.User == username {
			own++
		}
	}
	if own >= g.config.MaxNodesPerUser {
		http.Error(w, "you have too many tabs on the network", http.StatusTooManyRequests)
		return
	}
	if online >= g.config.MaxNodes {
		http.Error(w, "the network is full", http.StatusServiceUnavailable)
		return
	}

	// The visitor's user, and a key for one node of theirs.
	user, err := g.config.Coordinator.EnsureUser(r.Context(), username, identity.Name)
	if err != nil {
		http.Error(w, "the coordination server refused the user", http.StatusBadGateway)
		return
	}
	key, err := g.config.Coordinator.CreateKey(r.Context(), user, keyLifetime)
	if err != nil {
		http.Error(w, "the coordination server gave no key", http.StatusBadGateway)
		return
	}

	writeJSON(w, http.StatusOK, joinAnswer{
		ControlURL: g.config.PublicURL,
		AuthKey:    key,
		Hostname:   nodeName(username),
		Login:      username,
	})
}

// nodeName is the node name asked for on behalf of a login: the part of
// the login before any @, with what a DNS label does not allow turned
// into hyphens.
func nodeName(login string) string {
	local, _, _ := strings.Cut(login, "@")

	var name strings.Builder
	for _, char := range strings.ToLower(local) {
		isLabelChar := (char >= 'a' && char <= 'z') || (char >= '0' && char <= '9')
		if isLabelChar {
			name.WriteRune(char)
			continue
		}
		name.WriteByte('-')
	}

	trimmed := strings.Trim(name.String(), "-")
	if len(trimmed) > maxNodeNameLength {
		trimmed = strings.Trim(trimmed[:maxNodeNameLength], "-")
	}
	if trimmed == "" {
		return defaultNodeName
	}
	return trimmed
}

// withContentPolicy adds the page's content policy to every answer of a
// handler.
func withContentPolicy(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", contentPolicy)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// writeJSON answers with a value as JSON.
func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(value)
}
