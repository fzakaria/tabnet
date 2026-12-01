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

// Door represents an authentication method for the gate.
//
// Multiple doors can be enabled at once, so their login namespaces must not
// overlap: ExeDoor always emits email addresses (containing '@') and GitHubDoor
// rejects any login containing '@'.
type Door interface {
	// Kind returns the identifier sent to the frontend ("dev", "exe", or "github").
	Kind() string

	// Register mounts the door's HTTP routes on mux and invokes signedIn after
	// authentication succeeds.
	Register(mux *http.ServeMux, signedIn SignedIn)
}

// SignedIn is called by a Door once authentication succeeds. The gate sets a
// signed session cookie and redirects to "/".
type SignedIn func(w http.ResponseWriter, r *http.Request, identity Identity)

const (
	DoorDev    = "dev"
	DoorExe    = "exe"
	DoorGitHub = "github"

	// maxLoginLength bounds logins across all doors (GitHub max is 39; email max is 254).
	maxLoginLength = 254
)

// ---------------------------------------------------------------------
// DevDoor: accepts any username (local development only)
// ---------------------------------------------------------------------

const (
	devDoorPath   = "/door/dev"
	devLoginField = "login"
)

// DevDoor accepts any submitted username without verification. Only allowed on
// loopback URLs.
type DevDoor struct{}

// NewDevDoor constructs a DevDoor if publicURL points to a loopback host.
func NewDevDoor(publicURL string) (DevDoor, error) {
	parsed, err := url.Parse(publicURL)
	if err != nil {
		return DevDoor{}, err
	}

	host := parsed.Hostname()
	ip := net.ParseIP(host)
	isLoopback := host == "localhost" || (ip != nil && ip.IsLoopback())
	if !isLoopback {
		return DevDoor{}, fmt.Errorf("dev door is only allowed on loopback addresses, got %q", host)
	}

	return DevDoor{}, nil
}

func (DevDoor) Kind() string { return DoorDev }

func (DevDoor) Register(mux *http.ServeMux, signedIn SignedIn) {
	mux.HandleFunc("POST "+devDoorPath, func(w http.ResponseWriter, r *http.Request) {
		login := strings.TrimSpace(r.FormValue(devLoginField))
		if login == "" || len(login) > maxLoginLength {
			http.Error(w, "username is required", http.StatusBadRequest)
			return
		}

		signedIn(w, r, Identity{Login: strings.ToLower(login), Name: login})
	})
}

// ---------------------------------------------------------------------
// ExeDoor: trusts identity headers set by the exe.dev reverse proxy
// ---------------------------------------------------------------------

const (
	exeEmailHeader = "X-ExeDev-Email"
	exeUserHeader  = "X-ExeDev-UserID"

	exeDoorPath   = "/door/exe"
	exeReturnPath = "/door/exe/return"

	exeLoginPath     = "/__exe.dev/login"
	exeRedirectParam = "redirect"

	emailSeparator = "@"
)

// ExeDoor authenticates users via the X-ExeDev-Email and X-ExeDev-UserID
// headers added by exe.dev's proxy. Only safe when the server is unreachable
// except through that proxy.
//
// Headers are only inspected on /door/exe and /door/exe/return (after which a
// normal tabnet session cookie is used), so users signed in to exe.dev can
// still sign out or choose a different door.
type ExeDoor struct{}

func (ExeDoor) Kind() string { return DoorExe }

func (ExeDoor) Register(mux *http.ServeMux, signedIn SignedIn) {
	// Sign in immediately if proxy headers are present; otherwise send the user
	// through exe.dev's login page and back to exeReturnPath.
	mux.HandleFunc("GET "+exeDoorPath, func(w http.ResponseWriter, r *http.Request) {
		if identity, ok := exeIdentity(r); ok {
			signedIn(w, r, identity)
			return
		}

		query := url.Values{exeRedirectParam: {exeReturnPath}}
		http.Redirect(w, r, exeLoginPath+"?"+query.Encode(), http.StatusFound)
	})

	// Return endpoint after exe.dev login. Returns 401 instead of redirecting
	// again to avoid a redirect loop if proxy headers aren't configured.
	mux.HandleFunc("GET "+exeReturnPath, func(w http.ResponseWriter, r *http.Request) {
		identity, ok := exeIdentity(r)
		if !ok {
			http.Error(w, "missing exe.dev identity headers", http.StatusUnauthorized)
			return
		}

		signedIn(w, r, identity)
	})
}

func exeIdentity(r *http.Request) (Identity, bool) {
	email := strings.ToLower(strings.TrimSpace(r.Header.Get(exeEmailHeader)))
	user := r.Header.Get(exeUserHeader)

	isEmail := strings.Contains(email, emailSeparator)
	if !isEmail || user == "" || len(email) > maxLoginLength {
		return Identity{}, false
	}

	return Identity{Login: email}, true
}

// ---------------------------------------------------------------------
// GitHubDoor: GitHub OAuth web flow (no scopes)
// ---------------------------------------------------------------------

const (
	githubStartPath    = "/door/github"
	githubCallbackPath = "/door/github/callback"

	// Default GitHub OAuth endpoints (overridable in tests).
	GitHubAuthorizeURL = "https://github.com/login/oauth/authorize"
	GitHubTokenURL     = "https://github.com/login/oauth/access_token"
	GitHubUserURL      = "https://api.github.com/user"

	githubStateCookie   = "tabnet_github_state"
	githubStateBytes    = 24
	githubStateLifetime = 10 * time.Minute
	githubTimeout       = 10 * time.Second
	githubMaxAnswer     = 1 << 20
)

// GitHubDoor authenticates users via GitHub OAuth with no scopes, reading only
// the public login and display name.
type GitHubDoor struct {
	ClientID     string
	ClientSecret string
	PublicURL    string
	AuthorizeURL string
	TokenURL     string
	UserURL      string
}

func (*GitHubDoor) Kind() string { return DoorGitHub }

func (d *GitHubDoor) Register(mux *http.ServeMux, signedIn SignedIn) {
	secure := strings.HasPrefix(d.PublicURL, "https://")

	mux.HandleFunc("GET "+githubStartPath, func(w http.ResponseWriter, r *http.Request) {
		random := make([]byte, githubStateBytes)
		if _, err := rand.Read(random); err != nil {
			http.Error(w, "failed to generate oauth state", http.StatusInternalServerError)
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

	mux.HandleFunc("GET "+githubCallbackPath, func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(githubStateCookie)
		state := r.URL.Query().Get("state")
		if err != nil || state == "" || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(state)) != 1 {
			http.Error(w, "invalid oauth state", http.StatusBadRequest)
			return
		}

		identity, err := d.identify(r.URL.Query().Get("code"))
		if err != nil {
			http.Error(w, "github authentication failed", http.StatusBadGateway)
			return
		}

		signedIn(w, r, identity)
	})
}

// identify exchanges an OAuth code for an access token and fetches the user's
// login and display name from GitHub.
func (d *GitHubDoor) identify(code string) (Identity, error) {
	if code == "" {
		return Identity{}, errors.New("github: missing code")
	}
	client := &http.Client{Timeout: githubTimeout}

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
		return Identity{}, errors.New("github: empty access token")
	}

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
	login, ok := githubLogin(user.Login)
	if !ok {
		return Identity{}, errors.New("github: invalid login")
	}

	return Identity{Login: login, Name: user.Name}, nil
}

// githubLogin normalizes a GitHub username to lowercase and rejects anything
// containing '@' so GitHub logins can never collide with ExeDoor emails.
func githubLogin(reported string) (string, bool) {
	isEmailShaped := strings.Contains(reported, emailSeparator)
	if reported == "" || len(reported) > maxLoginLength || isEmailShaped {
		return "", false
	}

	return strings.ToLower(reported), true
}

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
