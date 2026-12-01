package gate

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

const (
	sessionCookie    = "tabnet_session"
	sessionSeparator = "." // not present in RawURLEncoding
	sessionLifetime  = 7 * 24 * time.Hour
)

// Identity holds the authenticated user's login and optional display name.
type Identity struct {
	Login string `json:"login"`
	Name  string `json:"name"`
}

// sessions issues and verifies stateless HMAC-SHA256 session cookies.
type sessions struct {
	key    []byte
	secure bool
}

type sessionPayload struct {
	Identity Identity `json:"identity"`
	Expires  int64    `json:"expires"` // Unix timestamp (seconds)
}

func (s sessions) issue(w http.ResponseWriter, identity Identity, now time.Time) {
	expires := now.Add(sessionLifetime)

	payload, err := json.Marshal(sessionPayload{Identity: identity, Expires: expires.Unix()})
	if err != nil {
		panic(err)
	}
	encoded := base64.RawURLEncoding.EncodeToString(payload)

	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    encoded + sessionSeparator + s.sign(encoded),
		Path:     "/",
		Expires:  expires,
		HttpOnly: true,
		Secure:   s.secure,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s sessions) read(r *http.Request, now time.Time) (Identity, bool) {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return Identity{}, false
	}

	encoded, signature, found := strings.Cut(cookie.Value, sessionSeparator)
	if !found {
		return Identity{}, false
	}

	// Verify signature before decoding payload.
	if !hmac.Equal([]byte(signature), []byte(s.sign(encoded))) {
		return Identity{}, false
	}

	decoded, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return Identity{}, false
	}
	var payload sessionPayload
	if err := json.Unmarshal(decoded, &payload); err != nil {
		return Identity{}, false
	}

	if now.Unix() > payload.Expires {
		return Identity{}, false
	}
	return payload.Identity, true
}

func (s sessions) clear(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   s.secure,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s sessions) sign(encoded string) string {
	mac := hmac.New(sha256.New, s.key)
	mac.Write([]byte(encoded))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
