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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tailscale.com/envknob"
	"tailscale.com/ipn"

	"github.com/fzakaria/tabnet/internal/gate"
	"github.com/fzakaria/tabnet/internal/node"
)

const (
	joinTimeout  = 60 * time.Second
	greetingPath = "/greeting"
)

// signInAndJoin signs in via the dev door, requests a preauth key from
// /api/join, and starts a node with it. The node keeps its state in store,
// or in memory if store is nil.
func signInAndJoin(t *testing.T, gateURL, login string, store ipn.StateStore) *node.Node {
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
		Store:      store,
	})
	if err != nil {
		t.Fatalf("start %s's node: %v", login, err)
	}

	// Intentionally skip joined.Close(): with TS_DEBUG_ALWAYS_USE_DERP set,
	// tsnet.Server.Close hangs waiting on WireGuard teardown (tailscale v1.106.1).
	return joined
}

// testGate is a gate started for a test, with what a test needs to reach
// the gate and the headscale behind it.
type testGate struct {
	// url is the gate's own address.
	url string

	// headscaleURL is headscale's address on loopback, and dataDir the
	// directory headscale keeps its state and its API key in.
	headscaleURL string
	dataDir      string
}

// startGate runs a gate with a real headscale on a loopback port, with the
// dev door.
func startGate(t *testing.T, headscaleBinary string) testGate {
	t.Helper()

	// Allocate the listener first so headscale receives the actual bound port.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gateURL := "http://" + listener.Addr().String()
	dataDir := t.TempDir()

	started, err := start(context.Background(), options{
		publicURL:       gateURL,
		dataDir:         dataDir,
		headscaleBinary: headscaleBinary,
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

	return testGate{url: gateURL, headscaleURL: started.coordinator.URL, dataDir: dataDir}
}

// removeNodes removes every node from the network through headscale's own
// API, as headscale does by itself to a node whose tab has been gone a
// while.
func (g testGate) removeNodes(t *testing.T) {
	t.Helper()

	key, err := os.ReadFile(filepath.Join(g.dataDir, "headscale.apikey"))
	if err != nil {
		t.Fatalf("headscale's API key: %v", err)
	}
	call := func(method, path string, result any) {
		request, err := http.NewRequest(method, g.headscaleURL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(key)))

		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("%s %s: %s", method, path, response.Status)
		}
		if result == nil {
			return
		}
		if err := json.NewDecoder(response.Body).Decode(result); err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
	}

	var listed struct {
		Nodes []struct {
			ID string `json:"id"`
		} `json:"nodes"`
	}
	call(http.MethodGet, "/api/v1/node", &listed)
	if len(listed.Nodes) == 0 {
		t.Fatal("headscale lists no node to remove")
	}
	for _, listedNode := range listed.Nodes {
		call(http.MethodDelete, "/api/v1/node/"+listedNode.ID, nil)
	}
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

	gateURL := startGate(t, binary).url

	alice := signInAndJoin(t, gateURL, "alice", nil)
	bob := signInAndJoin(t, gateURL, "bob", nil)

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

// tabStorage stands in for a tab's session storage: strings under string
// keys, which outlive one node and are there for the next.
type tabStorage map[string]string

func (s tabStorage) Get(key string) (string, bool) {
	value, ok := s[key]
	return value, ok
}

func (s tabStorage) Set(key, value string) { s[key] = value }

func (s tabStorage) Remove(key string) { delete(s, key) }

// addressOf is the address a node has on the network.
func addressOf(t *testing.T, joined *node.Node) string {
	t.Helper()

	status, err := joined.Status(context.Background())
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	return status.Self.Addr
}

// closeNode closes a node, and fails the test if closing does not return.
func closeNode(t *testing.T, joined *node.Node) {
	t.Helper()

	closed := make(chan struct{})
	go func() {
		joined.Close()
		close(closed)
	}()

	select {
	case <-closed:
	case <-time.After(joinTimeout):
		t.Fatal("closing a node did not return")
	}
}

// TestReloadKeepsNode checks what a reloaded tab relies on: a node started
// again over the store an earlier node left its state in is the same node,
// with the same address, although the gate gave the second start a new key
// as the gate does for every page load. It joins once, closes the node as a
// reload ends one, joins again over the same store against a real headscale,
// and compares the two addresses. It then removes the node from headscale
// and joins a third time over the same store, which has to succeed.
func TestReloadKeepsNode(t *testing.T) {
	binary, err := exec.LookPath("headscale")
	if err != nil {
		t.Skip("no headscale on PATH")
	}

	// Plain HTTP for the local gate. The relay-only setting stays off:
	// with it on, closing a node does not return (tailscale v1.106.1),
	// and this test has to close one.
	envknob.Setenv("TS_DEBUG_USE_DERP_HTTP", "true")
	envknob.Setenv("TS_DEBUG_ALWAYS_USE_DERP", "false")

	tested := startGate(t, binary)
	store := node.NewStore(tabStorage{})

	first := signInAndJoin(t, tested.url, "alice", store)
	before := addressOf(t, first)
	closeNode(t, first)

	second := signInAndJoin(t, tested.url, "alice", store)
	after := addressOf(t, second)
	closeNode(t, second)

	if after != before {
		t.Errorf("the node came back at %s, want its address from before, %s", after, before)
	}

	// A tab that stays away long enough finds its node removed. The state
	// the tab kept is then for a node the network no longer has, and the
	// tab must still get on, as a new node, with the key from the gate.
	tested.removeNodes(t)

	third := signInAndJoin(t, tested.url, "alice", store)
	if again := addressOf(t, third); again == "" {
		t.Error("a node whose earlier self was removed joined without an address")
	}
	closeNode(t, third)
}

// TestSiteNamesItsPicture checks what a link preview reads from the page: the
// picture's whole address, which the page cannot know until the gate is told
// its public address. It asks the site's files for the page as a gate at one
// address, looks for that address in the tags a preview reads, and asks for
// the picture itself.
func TestSiteNamesItsPicture(t *testing.T) {
	// A trailing slash on the public address must not double up.
	files, err := siteFiles("https://tabnet.example/")
	if err != nil {
		t.Fatalf("siteFiles: %v", err)
	}

	page := httptest.NewRecorder()
	files.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/", nil))
	if page.Code != http.StatusOK {
		t.Fatalf("the page = %d", page.Code)
	}

	body := page.Body.String()
	for _, want := range []string{
		`property="og:image" content="https://tabnet.example/card.png"`,
		`property="og:url" content="https://tabnet.example/"`,
		`name="twitter:card" content="summary_large_image"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page has no %s", want)
		}
	}
	if strings.Contains(body, publicURLPlaceholder) {
		t.Error("the page still has the placeholder for the public address")
	}

	picture := httptest.NewRecorder()
	files.ServeHTTP(picture, httptest.NewRequest(http.MethodGet, "/card.png", nil))
	if picture.Code != http.StatusOK || picture.Header().Get("Content-Type") != "image/png" {
		t.Errorf("the picture = %d, %q", picture.Code, picture.Header().Get("Content-Type"))
	}
}
