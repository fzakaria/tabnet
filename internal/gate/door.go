package gate

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// A Door is one way of proving who a visitor is. The gate has exactly
// one door, and everything behind the gate trusts the door's answer.
type Door interface {
	// Kind names the door for the page, which shows the matching sign-in
	// control: "dev", "exe" or "github".
	Kind() string

	// Identify says who a request is from, for a door that can tell from
	// the request alone. Doors that sign in through a page of their own
	// answer false, and the gate looks for a session.
	Identify(r *http.Request) (Identity, bool)

	// Register adds the door's own pages to the gate. A door calls
	// signedIn once the visitor has proved who they are.
	Register(mux *http.ServeMux, signedIn SignedIn)
}

// SignedIn is what a door calls when a visitor has proved who they are.
// The gate starts a session and sends the visitor back to the page.
type SignedIn func(w http.ResponseWriter, r *http.Request, identity Identity)

const (
	// DoorDev, DoorExe and DoorGitHub are the kinds of door.
	DoorDev    = "dev"
	DoorExe    = "exe"
	DoorGitHub = "github"

	// maxLoginLength bounds a login from any door. GitHub's limit is 39
	// and an email address's is 254.
	maxLoginLength = 254
)

// ---------------------------------------------------------------------
// The dev door: whoever you say you are. For a developer's own machine.
// ---------------------------------------------------------------------

const (
	// devDoorPath is where the dev door's form posts.
	devDoorPath = "/door/dev"

	// devLoginField is the form field with the name to sign in as.
	devLoginField = "login"
)

// DevDoor signs a visitor in as whatever name they type. It proves
// nothing, so it exists only for a gate on a loopback address.
type DevDoor struct{}

// NewDevDoor is the dev door for a gate at publicURL, and an error for
// any address that is not this machine's own.
func NewDevDoor(publicURL string) (DevDoor, error) {
	parsed, err := url.Parse(publicURL)
	if err != nil {
		return DevDoor{}, err
	}

	host := parsed.Hostname()
	ip := net.ParseIP(host)
	isLoopback := host == "localhost" || (ip != nil && ip.IsLoopback())
	if !isLoopback {
		return DevDoor{}, fmt.Errorf("the dev door lets anyone be anyone, and %q is not a loopback address", host)
	}

	return DevDoor{}, nil
}

func (DevDoor) Kind() string { return DoorDev }

func (DevDoor) Identify(r *http.Request) (Identity, bool) { return Identity{}, false }

func (DevDoor) Register(mux *http.ServeMux, signedIn SignedIn) {
	mux.HandleFunc("POST "+devDoorPath, func(w http.ResponseWriter, r *http.Request) {
		login := strings.TrimSpace(r.FormValue(devLoginField))
		if login == "" || len(login) > maxLoginLength {
			http.Error(w, "a name is needed", http.StatusBadRequest)
			return
		}

		signedIn(w, r, Identity{Login: strings.ToLower(login), Name: login})
	})
}

// ---------------------------------------------------------------------
// The exe.dev door: the proxy in front of the gate has signed the
// visitor in already.
// ---------------------------------------------------------------------

const (
	// exeEmailHeader and exeUserHeader are what exe.dev's proxy adds to a
	// request from a signed-in visitor.
	exeEmailHeader = "X-ExeDev-Email"
	exeUserHeader  = "X-ExeDev-UserID"

	// ExeLoginPath is exe.dev's own sign-in page, which the proxy serves
	// on every site. The page links to it.
	ExeLoginPath = "/__exe.dev/login?redirect=/"
)

// ExeDoor trusts exe.dev's proxy: a request with the proxy's identity
// headers is from that visitor. The door is only safe where every
// request comes through the proxy, which is the case for a VM on
// exe.dev and nowhere else.
type ExeDoor struct{}

func (ExeDoor) Kind() string { return DoorExe }

func (ExeDoor) Identify(r *http.Request) (Identity, bool) {
	email := strings.ToLower(strings.TrimSpace(r.Header.Get(exeEmailHeader)))
	user := r.Header.Get(exeUserHeader)
	if email == "" || user == "" || len(email) > maxLoginLength {
		return Identity{}, false
	}

	return Identity{Login: email}, true
}

func (ExeDoor) Register(mux *http.ServeMux, signedIn SignedIn) {}

// ---------------------------------------------------------------------
// The GitHub door: OAuth's web flow, and the login GitHub reports.
// ---------------------------------------------------------------------

const (
	// githubStartPath sends the visitor to GitHub, and
	// githubCallbackPath is where GitHub sends them back.
	githubStartPath    = "/door/github"
	githubCallbackPath = "/door/github/callback"

	// GitHub's own addresses, which the tests replace.
	GitHubAuthorizeURL = "https://github.com/login/oauth/authorize"
	GitHubTokenURL     = "https://github.com/login/oauth/access_token"
	GitHubUserURL      = "https://api.github.com/user"

	// githubStateCookie holds the state the callback has to bring back,
	// so that a callback is only good in the browser that started it.
	githubStateCookie = "tabnet_github_state"

	// githubStateBytes is how much randomness a state has.
	githubStateBytes = 24

	// githubStateLifetime is how long a visitor has to finish signing in
	// at GitHub.
	githubStateLifetime = 10 * time.Minute

	// githubTimeout bounds each of the two calls to GitHub.
	githubTimeout = 10 * time.Second

	// githubMaxAnswer bounds what is read of GitHub's answers.
	githubMaxAnswer = 1 << 20
)

// GitHubDoor signs a visitor in with their GitHub account. It asks for
// no scopes: the login and the public name are all it reads.
type GitHubDoor struct {
	// ClientID and ClientSecret are the OAuth app's.
	ClientID     string
	ClientSecret string

	// PublicURL is the gate's address, which the callback is under.
	PublicURL string

	// AuthorizeURL, TokenURL and UserURL are GitHub's addresses.
	AuthorizeURL string
	TokenURL     string
	UserURL      string
}

func (*GitHubDoor) Kind() string { return DoorGitHub }

func (*GitHubDoor) Identify(r *http.Request) (Identity, bool) { return Identity{}, false }

func (d *GitHubDoor) Register(mux *http.ServeMux, signedIn SignedIn) {
	secure := strings.HasPrefix(d.PublicURL, "https://")

	// The start: remember a random state in a cookie and send the
	// visitor to GitHub with it.
	mux.HandleFunc("GET "+githubStartPath, func(w http.ResponseWriter, r *http.Request) {
		random := make([]byte, githubStateBytes)
		if _, err := rand.Read(random); err != nil {
			http.Error(w, "no randomness", http.StatusInternalServerError)
			return
		}
		state := base64.RawURLEncoding.EncodeToString(random)

		http.SetCookie(w, &http.Cookie{
			Name:     githubStateCookie,
			Value:    state,
			Path:     githubStartPath,
			MaxAge:   int(githubStateLifetime.Seconds()),
			HttpOnly: true,
			Secure:   secure,
			SameSite: http.SameSiteLaxMode,
		})

		query := url.Values{
			"client_id":    {d.ClientID},
			"redirect_uri": {d.PublicURL + githubCallbackPath},
			"state":        {state},
		}
		http.Redirect(w, r, d.AuthorizeURL+"?"+query.Encode(), http.StatusFound)
	})

	// The callback: the state has to be this browser's, and then the
	// code is traded for the visitor's login.
	mux.HandleFunc("GET "+githubCallbackPath, func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(githubStateCookie)
		state := r.URL.Query().Get("state")
		if err != nil || state == "" || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(state)) != 1 {
			http.Error(w, "this sign-in was not started here", http.StatusBadRequest)
			return
		}

		identity, err := d.identify(r.URL.Query().Get("code"))
		if err != nil {
			http.Error(w, "GitHub did not confirm the sign-in", http.StatusBadGateway)
			return
		}

		signedIn(w, r, identity)
	})
}

// identify trades a callback's code for a token, and the token for the
// account's login and name.
func (d *GitHubDoor) identify(code string) (Identity, error) {
	if code == "" {
		return Identity{}, errors.New("github: no code")
	}
	client := &http.Client{Timeout: githubTimeout}

	// The token.
	form := url.Values{
		"client_id":     {d.ClientID},
		"client_secret": {d.ClientSecret},
		"code":          {code},
		"redirect_uri":  {d.PublicURL + githubCallbackPath},
	}
	tokenRequest, err := http.NewRequest(http.MethodPost, d.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return Identity{}, err
	}
	tokenRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tokenRequest.Header.Set("Accept", "application/json")

	var token struct {
		AccessToken string `json:"access_token"`
	}
	if err := doJSON(client, tokenRequest, &token); err != nil {
		return Identity{}, err
	}
	if token.AccessToken == "" {
		return Identity{}, errors.New("github: no token")
	}

	// The account.
	userRequest, err := http.NewRequest(http.MethodGet, d.UserURL, nil)
	if err != nil {
		return Identity{}, err
	}
	userRequest.Header.Set("Authorization", "Bearer "+token.AccessToken)
	userRequest.Header.Set("Accept", "application/json")

	var user struct {
		Login string `json:"login"`
		Name  string `json:"name"`
	}
	if err := doJSON(client, userRequest, &user); err != nil {
		return Identity{}, err
	}
	if user.Login == "" || len(user.Login) > maxLoginLength {
		return Identity{}, errors.New("github: no login")
	}

	// GitHub logins do not differ by case, so one spelling is kept.
	return Identity{Login: strings.ToLower(user.Login), Name: user.Name}, nil
}

// doJSON makes a request and decodes a successful answer's JSON.
func doJSON(client *http.Client, request *http.Request, result any) error {
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("github: %s", response.Status)
	}
	return json.NewDecoder(io.LimitReader(response.Body, githubMaxAnswer)).Decode(result)
}
