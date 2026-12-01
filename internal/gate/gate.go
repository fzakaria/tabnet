// Package gate implements the public HTTP server for tabnet: auth doors,
// session cookies, preauth key issuance, static web UI, and reverse-proxying
// for headscale and the DERP relay.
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
	sessionPath = "/api/session"
	joinPath    = "/api/join"
	signOutPath = "/api/sign-out"

	// Headscale control-plane endpoints exposed to browser nodes.
	controlKeyPath     = "/key"
	controlUpgradePath = "/ts2021"

	// Embedded DERP relay endpoints.
	relayPath        = "/derp"
	relayProbePath   = "/derp/probe"
	relayLatencyPath = "/derp/latency-check"

	// Custom header required on state-changing API requests as a CSRF guard
	// (cross-origin HTML forms cannot set custom headers).
	guardHeader = "X-Tabnet"
	guardValue  = "1"

	// Preauth key TTL.
	keyLifetime = 2 * time.Minute

	// Fallback hostname when a login has no valid DNS label characters.
	defaultNodeName = "tab"

	// Leaves room within a 63-char DNS label for headscale's uniqueness suffix.
	maxNodeNameLength = 40

	// Strict CSP for the web UI: restricts scripts to same-origin + Wasm since
	// an XSS vulnerability would expose the node's in-memory Tailscale keys.
	contentPolicy = "default-src 'self'; " +
		"script-src 'self' 'wasm-unsafe-eval'; " +
		"style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data: blob:; " +
		"connect-src 'self' ws: wss:; " +
		"frame-ancestors 'none'; " +
		"base-uri 'none'; " +
		"form-action 'self'"
)

// Coordinator is the subset of headscale operations needed by the gate.
type Coordinator interface {
	EnsureUser(ctx context.Context, name, displayName string) (headscale.User, error)
	CreateKey(ctx context.Context, user headscale.User, lifetime time.Duration) (string, error)
	Nodes(ctx context.Context) ([]headscale.Node, error)
}

// Config configures a gate HTTP handler.
type Config struct {
	PublicURL string

	// Doors are the enabled auth providers, presented in order. Must be
	// non-empty and contain distinct kinds.
	Doors []Door

	Coordinator Coordinator
	SessionKey  []byte

	MaxNodes        int
	MaxNodesPerUser int

	// Upstream handlers for headscale control plane, DERP relay, and web UI.
	Control http.Handler
	Relay   http.Handler
	Files   http.Handler

	// Build is an optional build identifier (e.g. Nix store path) shown in the footer.
	Build string

	// Now overrides time.Now in tests; defaults to time.Now.
	Now func() time.Time
}

type sessionAnswer struct {
	Doors []string `json:"doors"`
	Login string   `json:"login"`
	Name  string   `json:"name"`
	Build string   `json:"build"`
}

type joinAnswer struct {
	ControlURL string `json:"controlURL"`
	AuthKey    string `json:"authKey"`
	Hostname   string `json:"hostname"`
	Login      string `json:"login"`
}

type gate struct {
	config   Config
	sessions sessions
	mux      *http.ServeMux
}

// New builds the gate HTTP handler.
func New(config Config) (http.Handler, error) {
	if len(config.Doors) == 0 || config.Coordinator == nil {
		return nil, errors.New("gate: at least one door and a coordinator are required")
	}
	if len(config.SessionKey) == 0 {
		return nil, errors.New("gate: session key is required")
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

	g.mux.HandleFunc("GET "+sessionPath, g.handleSession)
	g.mux.HandleFunc("POST "+joinPath, g.handleJoin)
	g.mux.HandleFunc("POST "+signOutPath, g.handleSignOut)

	kinds := make(map[string]bool)
	for _, door := range config.Doors {
		if kinds[door.Kind()] {
			return nil, fmt.Errorf("gate: duplicate door kind %q", door.Kind())
		}
		kinds[door.Kind()] = true

		door.Register(g.mux, func(w http.ResponseWriter, r *http.Request, identity Identity) {
			g.sessions.issue(w, identity, config.Now())
			http.Redirect(w, r, "/", http.StatusSeeOther)
		})
	}

	// Only expose Tailscale node protocol and DERP paths; headscale's admin API
	// stays bound to loopback.
	g.mux.Handle(controlKeyPath, config.Control)
	g.mux.Handle(controlUpgradePath, config.Control)
	g.mux.Handle(relayPath, config.Relay)
	g.mux.Handle(relayProbePath, config.Relay)
	g.mux.Handle(relayLatencyPath, config.Relay)

	g.mux.Handle("/", withContentPolicy(config.Files))

	return g.mux, nil
}

func (g *gate) identify(r *http.Request) (Identity, bool) {
	return g.sessions.read(r, g.config.Now())
}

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

func (g *gate) handleSignOut(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(guardHeader) != guardValue {
		http.Error(w, "missing required header", http.StatusForbidden)
		return
	}

	g.sessions.clear(w)
	w.WriteHeader(http.StatusNoContent)
}

func (g *gate) handleJoin(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(guardHeader) != guardValue {
		http.Error(w, "missing required header", http.StatusForbidden)
		return
	}

	identity, ok := g.identify(r)
	if !ok {
		http.Error(w, "not signed in", http.StatusUnauthorized)
		return
	}

	username, err := headscale.Username(identity.Login)
	if err != nil {
		http.Error(w, "invalid login for headscale", http.StatusBadRequest)
		return
	}

	// Only count online nodes; recently closed tabs stay listed briefly until
	// headscale's ephemeral inactivity timeout expires.
	nodes, err := g.config.Coordinator.Nodes(r.Context())
	if err != nil {
		http.Error(w, "coordination server unavailable", http.StatusBadGateway)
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
		http.Error(w, "too many active tabs for this user", http.StatusTooManyRequests)
		return
	}
	if online >= g.config.MaxNodes {
		http.Error(w, "network is at capacity", http.StatusServiceUnavailable)
		return
	}

	user, err := g.config.Coordinator.EnsureUser(r.Context(), username, identity.Name)
	if err != nil {
		http.Error(w, "failed to create user", http.StatusBadGateway)
		return
	}
	key, err := g.config.Coordinator.CreateKey(r.Context(), user, keyLifetime)
	if err != nil {
		http.Error(w, "failed to create auth key", http.StatusBadGateway)
		return
	}

	writeJSON(w, http.StatusOK, joinAnswer{
		ControlURL: g.config.PublicURL,
		AuthKey:    key,
		Hostname:   nodeName(username),
		Login:      username,
	})
}

// nodeName derives a DNS-safe node hostname from a login (taking the local
// part before '@' and replacing invalid characters with hyphens).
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

func withContentPolicy(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", contentPolicy)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(value)
}
