package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"strings"
	"testing"
	"time"

	"tailscale.com/envknob"

	"github.com/fzakaria/tabnet/internal/gate"
	"github.com/fzakaria/tabnet/internal/node"
)

const (
	joinTimeout  = 60 * time.Second
	greetingPath = "/greeting"
)

// signInAndJoin signs in via the dev door, requests a preauth key from
// /api/join, and starts a node with it.
func signInAndJoin(t *testing.T, gateURL, login string) *node.Node {
	t.Helper()

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	browser := &http.Client{Jar: jar}

	response, err := browser.PostForm(gateURL+"/door/dev", url.Values{"login": {login}})
	if err != nil {
		t.Fatalf("sign in as %s: %v", login, err)
	}
	response.Body.Close()

	request, err := http.NewRequest(http.MethodPost, gateURL+"/api/join", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Tabnet", "1")
	response, err = browser.Do(request)
	if err != nil {
		t.Fatalf("join as %s: %v", login, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("join as %s: %s: %s", login, response.Status, body)
	}

	var answer struct {
		ControlURL string `json:"controlURL"`
		AuthKey    string `json:"authKey"`
		Hostname   string `json:"hostname"`
	}
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		t.Fatalf("join as %s: %v", login, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), joinTimeout)
	defer cancel()

	joined, err := node.Start(ctx, node.Config{
		ControlURL: answer.ControlURL,
		AuthKey:    answer.AuthKey,
		Hostname:   answer.Hostname,
		Dir:        t.TempDir(),
	})
	if err != nil {
		t.Fatalf("start %s's node: %v", login, err)
	}

	// Intentionally skip joined.Close(): with TS_DEBUG_ALWAYS_USE_DERP set,
	// tsnet.Server.Close hangs waiting on WireGuard teardown (tailscale v1.106.1).
	return joined
}

// TestTwoNodes runs an end-to-end test against a real headscale instance:
// two users sign in and join, one serves /greeting, and the other fetches it
// over the DERP relay. Verifies that WhoIs reports the caller's verified login
// and bare tailnet IP (without port).
func TestTwoNodes(t *testing.T) {
	binary, err := exec.LookPath("headscale")
	if err != nil {
		t.Skip("no headscale on PATH")
	}

	// Use plain HTTP/WS for the local test server and force DERP to mirror
	// browser nodes, which can't make direct UDP connections.
	envknob.Setenv("TS_DEBUG_USE_DERP_HTTP", "true")
	envknob.Setenv("TS_DEBUG_ALWAYS_USE_DERP", "true")

	// Allocate the listener first so headscale receives the actual bound port.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gateURL := "http://" + listener.Addr().String()

	started, err := start(context.Background(), options{
		publicURL:       gateURL,
		dataDir:         t.TempDir(),
		headscaleBinary: binary,
		doorKinds:       gate.DoorDev,
		maxNodes:        10,
		maxNodesPerUser: 2,
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(started.close)

	server := httptest.NewUnstartedServer(started.handler)
	server.Listener.Close()
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)

	alice := signInAndJoin(t, gateURL, "alice")
	bob := signInAndJoin(t, gateURL, "bob")

	// A node must not upload its log to Tailscale's log service: the log
	// names the members the node meets, and a tabnet node is not a
	// Tailscale customer's. Starting a node has to have switched that off.
	if !envknob.NoLogsNoSupport() {
		t.Error("starting a node left Tailscale's log upload on")
	}

	go alice.Serve(func(w http.ResponseWriter, r *http.Request, from node.Identity) {
		if r.URL.Path != greetingPath {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, "hello %s at %s", from.Login, from.Addr)
	})

	// Wait until Bob sees Alice in his peer list.
	var aliceAddr string
	deadline := time.Now().Add(joinTimeout)
	for aliceAddr == "" && time.Now().Before(deadline) {
		status, err := bob.Status(context.Background())
		if err != nil {
			t.Fatalf("bob's status: %v", err)
		}
		for _, peer := range status.Peers {
			if peer.Login == "alice" {
				aliceAddr = peer.Addr
			}
		}
		if aliceAddr == "" {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if aliceAddr == "" {
		t.Fatal("bob never saw alice")
	}

	bobStatus, err := bob.Status(context.Background())
	if err != nil {
		t.Fatalf("bob's status: %v", err)
	}
	want := "hello bob at " + bobStatus.Self.Addr

	client := bob.Client()
	client.Timeout = joinTimeout
	response, err := client.Get("http://" + aliceAddr + greetingPath)
	if err != nil {
		t.Fatalf("bob's request to alice: %v", err)
	}
	defer response.Body.Close()

	greeting, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(greeting)); got != want {
		t.Errorf("alice returned %q, want %q", got, want)
	}
}

func TestNewDoors(t *testing.T) {
	const local = "http://localhost:8080"

	cases := []struct {
		name     string
		setting  string
		clientID string
		want     []string
	}{
		{"single door", "exe", "", []string{gate.DoorExe}},
		{"multiple doors preserve order", "github,exe", "client", []string{gate.DoorGitHub, gate.DoorExe}},
		{"whitespace trimmed", "dev , exe", "", []string{gate.DoorDev, gate.DoorExe}},
		{"empty setting", "", "", nil},
		{"unknown door", "exe,nope", "", nil},
		{"github missing env vars", "github", "", nil},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv(githubClientIDEnv, test.clientID)
			t.Setenv(githubClientSecretEnv, test.clientID)

			doors, err := newDoors(test.setting, local)
			if test.want == nil {
				if err == nil {
					t.Fatalf("newDoors(%q) returned %d doors, want error", test.setting, len(doors))
				}
				return
			}
			if err != nil {
				t.Fatalf("newDoors(%q): %v", test.setting, err)
			}

			var kinds []string
			for _, door := range doors {
				kinds = append(kinds, door.Kind())
			}
			if strings.Join(kinds, ",") != strings.Join(test.want, ",") {
				t.Errorf("newDoors(%q) = %v, want %v", test.setting, kinds, test.want)
			}
		})
	}
}
