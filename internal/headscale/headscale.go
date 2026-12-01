// Package headscale runs headscale, the coordination server, as a child
// of the gate, and asks it for the two things a sign-in needs: a user
// and a single-use key for one node.
package headscale

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	// readyTimeout is how long headscale may take to answer its health
	// check after it is started.
	readyTimeout = 30 * time.Second

	// readyInterval is the pause between health checks while waiting.
	readyInterval = 100 * time.Millisecond

	// apiTimeout bounds one call to headscale's API.
	apiTimeout = 10 * time.Second

	// apiKeyLifetime is how long the gate's own API key is good for. The
	// gate makes a new one when headscale stops taking the old one.
	apiKeyLifetime = "8760h"

	// stopGrace is how long headscale has to exit after it is asked to.
	stopGrace = 5 * time.Second

	// dirMode and fileMode keep headscale's keys from other users.
	dirMode  = 0o700
	fileMode = 0o600

	// loopbackAnyPort asks the kernel for a free loopback port.
	loopbackAnyPort = "127.0.0.1:0"

	// API paths.
	healthPath = "/health"
	userPath   = "/api/v1/user"
	keyPath    = "/api/v1/preauthkey"
	nodePath   = "/api/v1/node"
)

// User is a headscale user: one sign-in's identity.
type User struct {
	// ID is headscale's number for the user.
	ID uint64

	// Name is the user's name, as Username made it.
	Name string
}

// Node is one node headscale knows.
type Node struct {
	// User is the name of the user the node belongs to.
	User string

	// Online says whether the node has a connection to headscale now.
	Online bool
}

// Server is a running headscale.
type Server struct {
	// URL is where headscale serves, on loopback.
	URL string

	config Config
	cmd    *exec.Cmd
	apiKey string
	client *http.Client

	// exited is closed when the process has gone, whatever the reason.
	exited chan struct{}
}

// Start writes headscale's configuration, starts headscale, waits until
// it answers, and makes sure the gate has an API key.
func Start(ctx context.Context, config Config) (*Server, error) {
	if config.Logf == nil {
		config.Logf = func(string, ...any) {}
	}
	if err := os.MkdirAll(config.Dir, dirMode); err != nil {
		return nil, fmt.Errorf("headscale: %w", err)
	}

	// Three loopback addresses: the one the gate forwards to, and the two
	// headscale opens that nothing uses.
	var err error
	if config.ListenAddr == "" {
		if config.ListenAddr, err = freeAddr(); err != nil {
			return nil, err
		}
	}
	metricsAddr, err := freeAddr()
	if err != nil {
		return nil, err
	}
	grpcAddr, err := freeAddr()
	if err != nil {
		return nil, err
	}

	if config.socketPath, err = socketPathFor(config.Dir); err != nil {
		return nil, err
	}

	// The configuration and the relay map it names.
	relayMap, err := renderRelayMap(config.PublicURL)
	if err != nil {
		return nil, err
	}
	files := map[string]string{
		configFile:   config.render(metricsAddr, grpcAddr),
		relayMapFile: relayMap,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(config.Dir, name), []byte(content), fileMode); err != nil {
			return nil, fmt.Errorf("headscale: %w", err)
		}
	}

	server := &Server{
		URL:    "http://" + config.ListenAddr,
		config: config,
		client: &http.Client{Timeout: apiTimeout},
		exited: make(chan struct{}),
	}

	// The process, with its output on the gate's log.
	server.cmd = exec.Command(config.Binary, "serve", "--config", filepath.Join(config.Dir, configFile))
	output, err := server.cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("headscale: %w", err)
	}
	server.cmd.Stderr = server.cmd.Stdout
	if err := server.cmd.Start(); err != nil {
		return nil, fmt.Errorf("headscale: start %s: %w", config.Binary, err)
	}

	go func() {
		scanner := bufio.NewScanner(output)
		for scanner.Scan() {
			config.Logf("headscale: %s", scanner.Text())
		}
		server.cmd.Wait()
		close(server.exited)
	}()

	if err := server.waitReady(ctx); err != nil {
		server.Close()
		return nil, err
	}
	if err := server.loadAPIKey(ctx); err != nil {
		server.Close()
		return nil, err
	}

	return server, nil
}

// Exited is closed when headscale is no longer running.
func (s *Server) Exited() <-chan struct{} {
	return s.exited
}

// Close stops headscale and waits for it to go.
func (s *Server) Close() {
	s.cmd.Process.Signal(os.Interrupt)

	select {
	case <-s.exited:
	case <-time.After(stopGrace):
		s.cmd.Process.Kill()
		<-s.exited
	}
}

// EnsureUser returns the user with a name, creating the user if
// headscale has none.
func (s *Server) EnsureUser(ctx context.Context, name, displayName string) (User, error) {
	// The user as headscale already has it.
	var listed struct {
		Users []apiUser `json:"users"`
	}
	query := url.Values{"name": {name}}
	if err := s.call(ctx, http.MethodGet, userPath+"?"+query.Encode(), nil, &listed); err != nil {
		return User{}, err
	}
	for _, user := range listed.Users {
		if user.Name == name {
			return user.user()
		}
	}

	// Otherwise a new one.
	var created struct {
		User apiUser `json:"user"`
	}
	body := map[string]string{"name": name, "displayName": displayName}
	if err := s.call(ctx, http.MethodPost, userPath, body, &created); err != nil {
		return User{}, err
	}
	return created.User.user()
}

// CreateKey makes a key that registers one ephemeral node for a user,
// and stops working after lifetime.
func (s *Server) CreateKey(ctx context.Context, user User, lifetime time.Duration) (string, error) {
	body := map[string]any{
		"user":       strconv.FormatUint(user.ID, 10),
		"reusable":   false,
		"ephemeral":  true,
		"expiration": time.Now().Add(lifetime).UTC().Format(time.RFC3339),
	}

	var created struct {
		PreAuthKey struct {
			Key string `json:"key"`
		} `json:"preAuthKey"`
	}
	if err := s.call(ctx, http.MethodPost, keyPath, body, &created); err != nil {
		return "", err
	}
	if created.PreAuthKey.Key == "" {
		return "", errors.New("headscale: no key in the answer")
	}
	return created.PreAuthKey.Key, nil
}

// Nodes lists every node headscale knows.
func (s *Server) Nodes(ctx context.Context) ([]Node, error) {
	var listed struct {
		Nodes []struct {
			User   apiUser `json:"user"`
			Online bool    `json:"online"`
		} `json:"nodes"`
	}
	if err := s.call(ctx, http.MethodGet, nodePath, nil, &listed); err != nil {
		return nil, err
	}

	nodes := make([]Node, 0, len(listed.Nodes))
	for _, node := range listed.Nodes {
		nodes = append(nodes, Node{User: node.User.Name, Online: node.Online})
	}
	return nodes, nil
}

// apiUser is a user as the API prints one: the number is a string.
type apiUser struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// user is the API's user with its number parsed.
func (u apiUser) user() (User, error) {
	id, err := strconv.ParseUint(u.ID, 10, 64)
	if err != nil {
		return User{}, fmt.Errorf("headscale: user id %q: %w", u.ID, err)
	}
	return User{ID: id, Name: u.Name}, nil
}

// errUnauthorized is headscale refusing the gate's API key.
var errUnauthorized = errors.New("headscale: the API key was refused")

// call makes one API request, with body as JSON if there is one, and
// decodes the answer into result.
func (s *Server) call(ctx context.Context, method, path string, body, result any) error {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(encoded)
	}

	request, err := http.NewRequestWithContext(ctx, method, s.URL+path, reader)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+s.apiKey)
	request.Header.Set("Content-Type", "application/json")

	response, err := s.client.Do(request)
	if err != nil {
		return fmt.Errorf("headscale: %s %s: %w", method, path, err)
	}
	defer response.Body.Close()

	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return fmt.Errorf("headscale: %s %s: %w", method, path, err)
	}
	if response.StatusCode == http.StatusUnauthorized {
		return errUnauthorized
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("headscale: %s %s: %s: %s", method, path, response.Status, strings.TrimSpace(string(answer)))
	}

	return json.Unmarshal(answer, result)
}

// waitReady returns once headscale answers its health check.
func (s *Server) waitReady(ctx context.Context) error {
	deadline := time.Now().Add(readyTimeout)

	for time.Now().Before(deadline) {
		response, err := s.client.Get(s.URL + healthPath)
		if err == nil {
			response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return nil
			}
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.exited:
			return errors.New("headscale: exited while starting")
		case <-time.After(readyInterval):
		}
	}

	return errors.New("headscale: not ready in time")
}

// loadAPIKey reads the gate's API key from the last run, and makes a new
// one if there is none or headscale no longer takes it.
func (s *Server) loadAPIKey(ctx context.Context) error {
	path := filepath.Join(s.config.Dir, apiKeyFile)

	// The key from the last run, tried with a call that changes nothing.
	if saved, err := os.ReadFile(path); err == nil {
		s.apiKey = strings.TrimSpace(string(saved))

		_, err := s.Nodes(ctx)
		if err == nil {
			return nil
		}
		if !errors.Is(err, errUnauthorized) {
			return err
		}
	}

	// A new key, from headscale's own command over its socket.
	command := exec.CommandContext(ctx, s.config.Binary,
		"apikeys", "create",
		"--expiration", apiKeyLifetime,
		"--config", filepath.Join(s.config.Dir, configFile))
	output, err := command.Output()
	if err != nil {
		return fmt.Errorf("headscale: create API key: %w", err)
	}

	// The key is the last line: headscale may print warnings before it.
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	s.apiKey = strings.TrimSpace(lines[len(lines)-1])

	return os.WriteFile(path, []byte(s.apiKey+"\n"), fileMode)
}

// freeAddr is a loopback address with a port nothing listens on. The
// port is free when asked and could be taken before headscale opens it;
// the gate then fails to start and is started again.
func freeAddr() (string, error) {
	listener, err := net.Listen("tcp", loopbackAnyPort)
	if err != nil {
		return "", fmt.Errorf("headscale: %w", err)
	}
	defer listener.Close()

	return listener.Addr().String(), nil
}
