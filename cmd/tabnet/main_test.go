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
	// joinTimeout bounds how long one node may take to join in the test.
	joinTimeout = 60 * time.Second

	// greetingPath is the one path the test's serving node answers.
	greetingPath = "/greeting"
)

// signInAndJoin goes through the gate as a browser would: it signs in at
// the dev door as a name, asks for a key, and starts a node with it.
func signInAndJoin(t *testing.T, gateURL, login string) *node.Node {
	t.Helper()

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	browser := &http.Client{Jar: jar}

	// The dev door's form.
	response, err := browser.PostForm(gateURL+"/door/dev", url.Values{"login": {login}})
	if err != nil {
		t.Fatalf("sign in as %s: %v", login, err)
	}
	response.Body.Close()

	// The key.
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

	// The node.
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

	// The node is not closed when the test ends. With the relay-only
	// setting TestTwoNodes makes, tsnet's Close does not return (seen
	// with tailscale v1.106.1: it waits on the WireGuard device). The
	// node goes with the test's process, and headscale with the gate.
	return joined
}

// TestTwoNodes checks the whole network with a real headscale: two
// visitors sign in at the gate and join, one serves a greeting, and the
// other fetches it over the gate's relay. The greeting has to name the
// fetcher by the login they signed in with, which the fetcher never
// sent: the serving node learned it from the network. The greeting also
// has to give the fetcher's address as the fetcher's own node reports
// that address, with no port, since an app answers a member at the
// address a request came from.
func TestTwoNodes(t *testing.T) {
	binary, err := exec.LookPath("headscale")
	if err != nil {
		t.Skip("no headscale on PATH")
	}

	// The gate has no TLS here, so the nodes are told to reach the relay
	// without TLS, and to use the relay even though two nodes on one
	// machine could reach each other directly: a tab never can.
	envknob.Setenv("TS_DEBUG_USE_DERP_HTTP", "true")
	envknob.Setenv("TS_DEBUG_ALWAYS_USE_DERP", "true")

	// The gate's address has to be known before the gate starts, since
	// headscale is told the address.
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

	// Alice serves a greeting to whoever the network says is asking.
	go alice.Serve(func(w http.ResponseWriter, r *http.Request, from node.Identity) {
		if r.URL.Path != greetingPath {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, "hello %s at %s", from.Login, from.Addr)
	})

	// Bob finds Alice among his peers.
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

	// Bob asks, and is greeted by name and address.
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
		t.Errorf("alice answered %q, want %q", got, want)
	}
}

// TestNewDoors checks how the --door setting becomes the gate's doors:
// one kind or several with commas between, kept in the order given, and
// an error for no kind, an unknown kind, or a GitHub door without its
// OAuth app. It parses each setting and compares the kinds that result.
func TestNewDoors(t *testing.T) {
	const local = "http://localhost:8080"

	cases := []struct {
		name     string
		setting  string
		clientID string
		want     []string
	}{
		{"one door", "exe", "", []string{gate.DoorExe}},
		{"two doors, in order", "github,exe", "client", []string{gate.DoorGitHub, gate.DoorExe}},
		{"spaces around a kind", "dev , exe", "", []string{gate.DoorDev, gate.DoorExe}},
		{"no door", "", "", nil},
		{"an unknown kind", "exe,nope", "", nil},
		{"github without its app", "github", "", nil},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv(githubClientIDEnv, test.clientID)
			t.Setenv(githubClientSecretEnv, test.clientID)

			doors, err := newDoors(test.setting, local)
			if test.want == nil {
				if err == nil {
					t.Fatalf("newDoors(%q) made %d doors, want an error", test.setting, len(doors))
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
