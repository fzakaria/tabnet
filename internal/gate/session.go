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
	// sessionCookie is the name of the cookie that holds a session.
	sessionCookie = "tabnet_session"

	// sessionSeparator is between a session's payload and its signature.
	// The character is not in the alphabet either part is encoded in.
	sessionSeparator = "."

	// sessionLifetime is how long a sign-in lasts.
	sessionLifetime = 7 * 24 * time.Hour
)

// Identity is who a visitor is, as a door established it.
type Identity struct {
	// Login is the visitor's unique name at the door: a GitHub login, or
	// an email address.
	Login string `json:"login"`

	// Name is what the visitor is called, which may be empty.
	Name string `json:"name"`
}

// sessions signs and checks session cookies. A session is the identity
// and an expiry, signed with the gate's key: the gate keeps no table of
// who is signed in.
type sessions struct {
	// key signs the sessions. Whoever has the key can sign in as anyone.
	key []byte

	// secure marks the cookie for HTTPS only, which is every gate but a
	// developer's own.
	secure bool
}

// sessionPayload is what a session cookie carries.
type sessionPayload struct {
	Identity Identity `json:"identity"`

	// Expires is in seconds since the epoch.
	Expires int64 `json:"expires"`
}

// issue signs a visitor in: it sets the session cookie for an identity.
func (s sessions) issue(w http.ResponseWriter, identity Identity, now time.Time) {
	expires := now.Add(sessionLifetime)

	payload, err := json.Marshal(sessionPayload{Identity: identity, Expires: expires.Unix()})
	if err != nil {
		// An identity is two strings and always encodes.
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

// read is the identity of a request's session, if the request has one
// that the gate signed and that has not expired.
func (s sessions) read(r *http.Request, now time.Time) (Identity, bool) {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return Identity{}, false
	}

	encoded, signature, found := strings.Cut(cookie.Value, sessionSeparator)
	if !found {
		return Identity{}, false
	}

	// The signature is checked before the payload is looked at.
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

// clear signs a visitor out.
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

// sign is the signature of an encoded payload.
func (s sessions) sign(encoded string) string {
	mac := hmac.New(sha256.New, s.key)
	mac.Write([]byte(encoded))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
