package gate

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/fzakaria/tabnet/internal/headscale"
)

// fakeCoordinator stands in for headscale: it remembers the users it
// was asked for and hands out numbered keys.
type fakeCoordinator struct {
	users []string
	keys  int
	nodes []headscale.Node
}

func (f *fakeCoordinator) EnsureUser(ctx context.Context, name, displayName string) (headscale.User, error) {
	f.users = append(f.users, name)
	return headscale.User{ID: uint64(len(f.users)), Name: name}, nil
}

func (f *fakeCoordinator) CreateKey(ctx context.Context, user headscale.User, lifetime time.Duration) (string, error) {
	f.keys++
	return "key-for-" + user.Name, nil
}

func (f *fakeCoordinator) Nodes(ctx context.Context) ([]headscale.Node, error) {
	return f.nodes, nil
}

// fixedDoor is a door that knows one identity from a request header,
// the way exe.dev's door does.
type fixedDoor struct{}

const fixedDoorHeader = "X-Test-Login"

// testBuild is the build the gate under test is told it is.
const testBuild = "/nix/store/abc-tabnet-0.1.0"

func (fixedDoor) Kind() string { return "fixed" }

func (fixedDoor) Identify(r *http.Request) (Identity, bool) {
	login := r.Header.Get(fixedDoorHeader)
	return Identity{Login: login}, login != ""
}

func (fixedDoor) Register(mux *http.ServeMux, signedIn SignedIn) {}

// newForTest is a gate over a fake coordinator, with limits small
// enough to reach.
func newForTest(t *testing.T, coordinator Coordinator) http.Handler {
	t.Helper()

	gate, err := New(Config{
		PublicURL:       "https://tabnet.example",
		Build:           testBuild,
		Door:            fixedDoor{},
		Coordinator:     coordinator,
		SessionKey:      []byte("a key for the test"),
		MaxNodes:        3,
		MaxNodesPerUser: 2,
		Control:         http.NotFoundHandler(),
		Relay:           http.NotFoundHandler(),
		Files:           http.NotFoundHandler(),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return gate
}

// join posts to the join endpoint as a login (or as nobody, if login is
// empty) and returns the answer.
func join(handler http.Handler, login string, withGuard bool) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, joinPath, nil)
	if login != "" {
		request.Header.Set(fixedDoorHeader, login)
	}
	if withGuard {
		request.Header.Set(guardHeader, guardValue)
	}

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

// TestJoin checks the join endpoint end to end over a fake coordinator:
// a signed-in visitor gets a key for their own user and the address to
// join at.
func TestJoin(t *testing.T) {
	coordinator := &fakeCoordinator{}
	handler := newForTest(t, coordinator)

	recorder := join(handler, "Alice", true)
	if recorder.Code != http.StatusOK {
		t.Fatalf("join = %d: %s", recorder.Code, recorder.Body)
	}

	var answer joinAnswer
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode: %v", err)
	}

	want := joinAnswer{
		ControlURL: "https://tabnet.example",
		AuthKey:    "key-for-alice",
		Hostname:   "alice",
		Login:      "alice",
	}
	if answer != want {
		t.Errorf("join answered %+v, want %+v", answer, want)
	}
}

// TestJoinRefused checks who the join endpoint turns away, by asking as
// each of them: a visitor who has not signed in, a request without the
// header a cross-site form cannot set, a user with too many tabs, and
// anyone once the network is full.
func TestJoinRefused(t *testing.T) {
	alice := headscale.Node{User: "alice", Online: true}
	bob := headscale.Node{User: "bob", Online: true}

	cases := []struct {
		name      string
		login     string
		withGuard bool
		nodes     []headscale.Node
		want      int
	}{
		{"not signed in", "", true, nil, http.StatusUnauthorized},
		{"no guard header", "alice", false, nil, http.StatusForbidden},
		{"too many tabs", "alice", true, []headscale.Node{alice, alice}, http.StatusTooManyRequests},
		{"network full", "carol", true, []headscale.Node{alice, bob, bob}, http.StatusServiceUnavailable},
	}

	for _, c := range cases {
		coordinator := &fakeCoordinator{nodes: c.nodes}
		recorder := join(newForTest(t, coordinator), c.login, c.withGuard)

		if recorder.Code != c.want {
			t.Errorf("%s: join = %d, want %d", c.name, recorder.Code, c.want)
		}
		if coordinator.keys != 0 {
			t.Errorf("%s: a key was made", c.name)
		}
	}
}

// TestJoinIgnoresOfflineNodes checks that nodes whose tabs have gone do
// not count against the limits while headscale still lists them.
func TestJoinIgnoresOfflineNodes(t *testing.T) {
	gone := headscale.Node{User: "alice", Online: false}
	coordinator := &fakeCoordinator{nodes: []headscale.Node{gone, gone, gone, gone}}

	recorder := join(newForTest(t, coordinator), "alice", true)
	if recorder.Code != http.StatusOK {
		t.Fatalf("join = %d: %s", recorder.Code, recorder.Body)
	}
}

// TestNodeName checks the node name made from a login: what a DNS label
// allows, and the part of an email address before the @.
func TestNodeName(t *testing.T) {
	cases := []struct {
		login string
		want  string
	}{
		{"alice", "alice"},
		{"farid.m.zakaria@gmail.com", "farid-m-zakaria"},
		{"x.0day", "x-0day"},
		{"under_score", "under-score"},
		{"--", defaultNodeName},
	}

	for _, c := range cases {
		if got := nodeName(c.login); got != c.want {
			t.Errorf("nodeName(%q) = %q, want %q", c.login, got, c.want)
		}
	}
}

// TestSessionEndpoint checks what the page learns about its visitor and
// about the gate: the door's kind and the gate's build either way, and
// the login once signed in. It asks the endpoint as nobody and as alice.
func TestSessionEndpoint(t *testing.T) {
	handler := newForTest(t, &fakeCoordinator{})

	for _, login := range []string{"", "alice"} {
		request := httptest.NewRequest(http.MethodGet, sessionPath, nil)
		if login != "" {
			request.Header.Set(fixedDoorHeader, login)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)

		var answer sessionAnswer
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if answer.Door != "fixed" || answer.Login != login {
			t.Errorf("session for %q answered %+v", login, answer)
		}
		if answer.Build != testBuild {
			t.Errorf("session for %q said the build is %q, want %q", login, answer.Build, testBuild)
		}
	}
}

// TestDevDoor checks the door for a developer's own machine: posting a
// name signs in as that name, and the door refuses to exist anywhere
// but on loopback.
func TestDevDoor(t *testing.T) {
	if _, err := NewDevDoor("https://tabnet.example"); err == nil {
		t.Error("the dev door was made for a public address")
	}

	door, err := NewDevDoor("http://localhost:8080")
	if err != nil {
		t.Fatalf("NewDevDoor: %v", err)
	}

	var got Identity
	mux := http.NewServeMux()
	door.Register(mux, func(w http.ResponseWriter, r *http.Request, identity Identity) {
		got = identity
	})

	form := url.Values{devLoginField: {"alice"}}
	request := httptest.NewRequest(http.MethodPost, devDoorPath, strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(httptest.NewRecorder(), request)

	if got.Login != "alice" {
		t.Errorf("the dev door signed in %+v", got)
	}
}

// TestExeDoor checks the door that trusts exe.dev's proxy: the proxy's
// two headers are the identity, and a request without them is nobody.
func TestExeDoor(t *testing.T) {
	door := ExeDoor{}

	request := httptest.NewRequest(http.MethodGet, "/", nil)
	if _, ok := door.Identify(request); ok {
		t.Error("a request without the proxy's headers was identified")
	}

	request.Header.Set(exeEmailHeader, "Alice@Example.com")
	request.Header.Set(exeUserHeader, "usr1234")
	identity, ok := door.Identify(request)
	if !ok || identity.Login != "alice@example.com" {
		t.Errorf("Identify = %+v, %v", identity, ok)
	}
}

// TestGitHubDoor checks the GitHub sign-in against a fake GitHub: the
// door sends the browser to the authorize page with a state, takes the
// code back, trades it for a token and signs in as the token's user. A
// callback whose state does not match the browser's cookie is refused.
func TestGitHubDoor(t *testing.T) {
	// The fake GitHub: a token for the right code, a user for the token.
	github := http.NewServeMux()
	github.HandleFunc("POST /login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("code") != "good-code" || r.FormValue("client_secret") != "secret" {
			http.Error(w, "bad code", http.StatusBadRequest)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"access_token": "token-1"})
	})
	github.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer token-1" {
			http.Error(w, "bad token", http.StatusUnauthorized)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"login": "Octocat", "name": "The Octocat"})
	})
	fake := httptest.NewServer(github)
	defer fake.Close()

	door := &GitHubDoor{
		ClientID:     "client",
		ClientSecret: "secret",
		PublicURL:    "https://tabnet.example",
		AuthorizeURL: fake.URL + "/login/oauth/authorize",
		TokenURL:     fake.URL + "/login/oauth/access_token",
		UserURL:      fake.URL + "/user",
	}

	var got Identity
	var signedInErr error = errors.New("signedIn was not called")
	mux := http.NewServeMux()
	door.Register(mux, func(w http.ResponseWriter, r *http.Request, identity Identity) {
		got, signedInErr = identity, nil
	})

	// The start: a redirect to GitHub and a state cookie.
	start := httptest.NewRecorder()
	mux.ServeHTTP(start, httptest.NewRequest(http.MethodGet, githubStartPath, nil))
	if start.Code != http.StatusFound {
		t.Fatalf("start = %d", start.Code)
	}
	location, err := url.Parse(start.Header().Get("Location"))
	if err != nil {
		t.Fatalf("start location: %v", err)
	}
	state := location.Query().Get("state")
	stateCookies := start.Result().Cookies()
	if state == "" || len(stateCookies) != 1 {
		t.Fatalf("start gave state %q and %d cookies", state, len(stateCookies))
	}

	// A callback with someone else's state.
	wrong := httptest.NewRequest(http.MethodGet, githubCallbackPath+"?code=good-code&state=not-the-state", nil)
	wrong.AddCookie(stateCookies[0])
	refused := httptest.NewRecorder()
	mux.ServeHTTP(refused, wrong)
	if refused.Code != http.StatusBadRequest || signedInErr == nil {
		t.Fatalf("a callback with the wrong state = %d", refused.Code)
	}

	// The real callback.
	callback := httptest.NewRequest(http.MethodGet, githubCallbackPath+"?code=good-code&state="+state, nil)
	callback.AddCookie(stateCookies[0])
	mux.ServeHTTP(httptest.NewRecorder(), callback)
	if signedInErr != nil {
		t.Fatal(signedInErr)
	}
	if got.Login != "octocat" || got.Name != "The Octocat" {
		t.Errorf("signed in %+v", got)
	}
}
