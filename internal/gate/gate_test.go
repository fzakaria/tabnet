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

// fixedDoor is a test Door that signs in using the ?login= query parameter.
type fixedDoor struct {
	kind string
}

const (
	fixedDoorKind   = "fixed"
	fixedLoginParam = "login"
	testBuild       = "/nix/store/abc-tabnet-0.1.0"
)

func (d fixedDoor) Kind() string { return d.kind }

func (d fixedDoor) path() string { return "/door/" + d.kind }

func (d fixedDoor) Register(mux *http.ServeMux, signedIn SignedIn) {
	mux.HandleFunc("GET "+d.path(), func(w http.ResponseWriter, r *http.Request) {
		// Store door kind in Name so tests can verify which door handled sign-in.
		login := r.URL.Query().Get(fixedLoginParam)
		signedIn(w, r, Identity{Login: login, Name: d.kind})
	})
}

func signIn(t *testing.T, handler http.Handler, door fixedDoor, login string) []*http.Cookie {
	t.Helper()

	target := door.path() + "?" + url.Values{fixedLoginParam: {login}}.Encode()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))

	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("sign in as %q via %s door = %d", login, door.kind, recorder.Code)
	}
	return recorder.Result().Cookies()
}

func sessionOf(t *testing.T, handler http.Handler, cookies []*http.Cookie) sessionAnswer {
	t.Helper()

	request := httptest.NewRequest(http.MethodGet, sessionPath, nil)
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	var answer sessionAnswer
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode session: %v", err)
	}
	return answer
}

func newForTest(t *testing.T, coordinator Coordinator) http.Handler {
	t.Helper()

	gate, err := New(Config{
		PublicURL:       "https://tabnet.example",
		Build:           testBuild,
		Doors:           []Door{fixedDoor{kind: fixedDoorKind}},
		Coordinator:     coordinator,
		SessionKey:      []byte("test-session-key"),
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

func join(t *testing.T, handler http.Handler, login string, withGuard bool) *httptest.ResponseRecorder {
	t.Helper()

	request := httptest.NewRequest(http.MethodPost, joinPath, nil)
	if login != "" {
		for _, cookie := range signIn(t, handler, fixedDoor{kind: fixedDoorKind}, login) {
			request.AddCookie(cookie)
		}
	}
	if withGuard {
		request.Header.Set(guardHeader, guardValue)
	}

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func TestJoin(t *testing.T) {
	coordinator := &fakeCoordinator{}
	handler := newForTest(t, coordinator)

	recorder := join(t, handler, "Alice", true)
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
		t.Errorf("join = %+v, want %+v", answer, want)
	}
}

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
		recorder := join(t, newForTest(t, coordinator), c.login, c.withGuard)

		if recorder.Code != c.want {
			t.Errorf("%s: join = %d, want %d", c.name, recorder.Code, c.want)
		}
		if coordinator.keys != 0 {
			t.Errorf("%s: unexpected key created", c.name)
		}
	}
}

func TestJoinIgnoresOfflineNodes(t *testing.T) {
	gone := headscale.Node{User: "alice", Online: false}
	coordinator := &fakeCoordinator{nodes: []headscale.Node{gone, gone, gone, gone}}

	recorder := join(t, newForTest(t, coordinator), "alice", true)
	if recorder.Code != http.StatusOK {
		t.Fatalf("join = %d: %s", recorder.Code, recorder.Body)
	}
}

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

func TestSessionEndpoint(t *testing.T) {
	handler := newForTest(t, &fakeCoordinator{})
	door := fixedDoor{kind: fixedDoorKind}

	for _, login := range []string{"", "alice"} {
		var cookies []*http.Cookie
		if login != "" {
			cookies = signIn(t, handler, door, login)
		}
		answer := sessionOf(t, handler, cookies)

		if len(answer.Doors) != 1 || answer.Doors[0] != fixedDoorKind || answer.Login != login {
			t.Errorf("session for %q = %+v", login, answer)
		}
		if answer.Build != testBuild {
			t.Errorf("session for %q build = %q, want %q", login, answer.Build, testBuild)
		}
	}
}

func TestSeveralDoors(t *testing.T) {
	front := fixedDoor{kind: "front"}
	back := fixedDoor{kind: "back"}

	config := Config{
		PublicURL:   "https://tabnet.example",
		Doors:       []Door{front, back},
		Coordinator: &fakeCoordinator{},
		SessionKey:  []byte("test-session-key"),
		Control:     http.NotFoundHandler(),
		Relay:       http.NotFoundHandler(),
		Files:       http.NotFoundHandler(),
	}
	handler, err := New(config)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	answer := sessionOf(t, handler, nil)
	if len(answer.Doors) != 2 || answer.Doors[0] != "front" || answer.Doors[1] != "back" {
		t.Errorf("session doors = %v", answer.Doors)
	}

	for _, door := range []fixedDoor{front, back} {
		answer := sessionOf(t, handler, signIn(t, handler, door, "alice"))
		if answer.Login != "alice" || answer.Name != door.kind {
			t.Errorf("sign in via %s door = %+v", door.kind, answer)
		}
	}

	// Reject empty or duplicate doors.
	config.Doors = nil
	if _, err := New(config); err == nil {
		t.Error("New succeeded with no doors")
	}
	config.Doors = []Door{front, front}
	if _, err := New(config); err == nil {
		t.Error("New succeeded with duplicate door kinds")
	}
}

func TestDevDoor(t *testing.T) {
	if _, err := NewDevDoor("https://tabnet.example"); err == nil {
		t.Error("NewDevDoor accepted a non-loopback URL")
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
		t.Errorf("dev door signed in %+v", got)
	}
}

func TestExeDoor(t *testing.T) {
	var got Identity
	mux := http.NewServeMux()
	ExeDoor{}.Register(mux, func(w http.ResponseWriter, r *http.Request, identity Identity) {
		got = identity
		w.WriteHeader(http.StatusNoContent)
	})

	cases := []struct {
		name         string
		path         string
		email        string
		wantStatus   int
		wantLogin    string
		wantLocation string
	}{
		{"start, already signed in at exe.dev", exeDoorPath, "Alice@Example.com", http.StatusNoContent, "alice@example.com", ""},
		{"start, not signed in", exeDoorPath, "", http.StatusFound, "", exeLoginPath + "?redirect=" + url.QueryEscape(exeReturnPath)},
		{"return, signed in at exe.dev", exeReturnPath, "bob@example.com", http.StatusNoContent, "bob@example.com", ""},
		{"return, missing headers", exeReturnPath, "", http.StatusUnauthorized, "", ""},
		{"non-email header rejected", exeDoorPath, "alice", http.StatusFound, "", exeLoginPath + "?redirect=" + url.QueryEscape(exeReturnPath)},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			got = Identity{}

			request := httptest.NewRequest(http.MethodGet, test.path, nil)
			if test.email != "" {
				request.Header.Set(exeEmailHeader, test.email)
				request.Header.Set(exeUserHeader, "usr1234")
			}
			recorder := httptest.NewRecorder()
			mux.ServeHTTP(recorder, request)

			if recorder.Code != test.wantStatus {
				t.Errorf("status = %d, want %d", recorder.Code, test.wantStatus)
			}
			if got.Login != test.wantLogin {
				t.Errorf("login = %q, want %q", got.Login, test.wantLogin)
			}
			if location := recorder.Header().Get("Location"); location != test.wantLocation {
				t.Errorf("location = %q, want %q", location, test.wantLocation)
			}
		})
	}
}

func TestGitHubLogin(t *testing.T) {
	cases := []struct {
		reported string
		want     string
		accepted bool
	}{
		{"Octocat", "octocat", true},
		{"a-b-1", "a-b-1", true},
		{"", "", false},
		{"alice@example.com", "", false},
		{strings.Repeat("a", maxLoginLength+1), "", false},
	}

	for _, test := range cases {
		got, ok := githubLogin(test.reported)
		if got != test.want || ok != test.accepted {
			t.Errorf("githubLogin(%q) = %q, %v, want %q, %v", test.reported, got, ok, test.want, test.accepted)
		}
	}
}

func TestGitHubDoor(t *testing.T) {
	// Mock GitHub OAuth endpoints.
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

	// Start flow: redirect to GitHub and set state cookie.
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
		t.Fatalf("start returned state %q and %d cookies", state, len(stateCookies))
	}

	// Mismatched state is rejected.
	wrong := httptest.NewRequest(http.MethodGet, githubCallbackPath+"?code=good-code&state=not-the-state", nil)
	wrong.AddCookie(stateCookies[0])
	refused := httptest.NewRecorder()
	mux.ServeHTTP(refused, wrong)
	if refused.Code != http.StatusBadRequest || signedInErr == nil {
		t.Fatalf("mismatched state status = %d", refused.Code)
	}

	// Valid callback completes sign-in.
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
