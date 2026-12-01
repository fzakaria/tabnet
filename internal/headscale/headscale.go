// Package headscale supervises headscale as a child process and wraps the
// subset of its HTTP API used by tabnet (users, preauth keys, and nodes).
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
	readyTimeout    = 30 * time.Second
	readyInterval   = 100 * time.Millisecond
	apiTimeout      = 10 * time.Second
	apiKeyLifetime  = "8760h"
	stopGrace       = 5 * time.Second
	dirMode         = 0o700
	fileMode        = 0o600
	loopbackAnyPort = "127.0.0.1:0"

	healthPath = "/health"
	userPath   = "/api/v1/user"
	keyPath    = "/api/v1/preauthkey"
	nodePath   = "/api/v1/node"
)

// User represents a headscale user record.
type User struct {
	ID   uint64
	Name string
}

// Node represents a node registered in headscale.
type Node struct {
	User   string
	Online bool
}

// Server manages a running headscale child process and its REST client.
type Server struct {
	// URL is headscale's loopback HTTP base URL.
	URL string

	config Config
	cmd    *exec.Cmd
	apiKey string
	client *http.Client
	exited chan struct{}
}

// Start writes headscale configuration files, starts the child process, waits
// for /health, and loads or creates an API key.
func Start(ctx context.Context, config Config) (*Server, error) {
	if config.Logf == nil {
		config.Logf = func(string, ...any) {}
	}
	if err := os.MkdirAll(config.Dir, dirMode); err != nil {
		return nil, fmt.Errorf("headscale: %w", err)
	}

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

// Exited returns a channel closed when the headscale process exits.
func (s *Server) Exited() <-chan struct{} {
	return s.exited
}

// Close sends SIGINT to headscale and falls back to SIGKILL after stopGrace.
func (s *Server) Close() {
	s.cmd.Process.Signal(os.Interrupt)

	select {
	case <-s.exited:
	case <-time.After(stopGrace):
		s.cmd.Process.Kill()
		<-s.exited
	}
}

// EnsureUser returns the existing headscale user with name, or creates one.
func (s *Server) EnsureUser(ctx context.Context, name, displayName string) (User, error) {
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

	var created struct {
		User apiUser `json:"user"`
	}
	body := map[string]string{"name": name, "displayName": displayName}
	if err := s.call(ctx, http.MethodPost, userPath, body, &created); err != nil {
		return User{}, err
	}
	return created.User.user()
}

// CreateKey creates a single-use, ephemeral preauth key for user.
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
		return "", errors.New("headscale: response missing preauth key")
	}
	return created.PreAuthKey.Key, nil
}

// Nodes returns all nodes registered with headscale.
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

// apiUser matches headscale's JSON representation where numeric IDs are strings.
type apiUser struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (u apiUser) user() (User, error) {
	id, err := strconv.ParseUint(u.ID, 10, 64)
	if err != nil {
		return User{}, fmt.Errorf("headscale: user id %q: %w", u.ID, err)
	}
	return User{ID: id, Name: u.Name}, nil
}

var errUnauthorized = errors.New("headscale: unauthorized API key")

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
			return errors.New("headscale: exited during startup")
		case <-time.After(readyInterval):
		}
	}

	return errors.New("headscale: timed out waiting for health check")
}

// loadAPIKey reuses the cached API key if valid, or creates a new one via the
// headscale CLI over its Unix socket.
func (s *Server) loadAPIKey(ctx context.Context) error {
	path := filepath.Join(s.config.Dir, apiKeyFile)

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

	command := exec.CommandContext(ctx, s.config.Binary,
		"apikeys", "create",
		"--expiration", apiKeyLifetime,
		"--config", filepath.Join(s.config.Dir, configFile))
	output, err := command.Output()
	if err != nil {
		return fmt.Errorf("headscale: create API key: %w", err)
	}

	// Headscale may print warnings before the key, so take the last non-empty line.
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	s.apiKey = strings.TrimSpace(lines[len(lines)-1])

	return os.WriteFile(path, []byte(s.apiKey+"\n"), fileMode)
}

// freeAddr reserves and releases an ephemeral loopback TCP port. There is a
// small TOCTOU window before headscale binds it; startup fails and systemd
// retries if another process grabs the port in between.
func freeAddr() (string, error) {
	listener, err := net.Listen("tcp", loopbackAnyPort)
	if err != nil {
		return "", fmt.Errorf("headscale: %w", err)
	}
	defer listener.Close()

	return listener.Addr().String(), nil
}
