package gate

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// issueForTest signs a session for an identity and returns the cookie a
// browser would send back.
func issueForTest(t *testing.T, s sessions, identity Identity, now time.Time) *http.Cookie {
	t.Helper()

	recorder := httptest.NewRecorder()
	s.issue(recorder, identity, now)

	cookies := recorder.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("issue set %d cookies, want 1", len(cookies))
	}
	return cookies[0]
}

// requestWith is a request that carries one cookie.
func requestWith(cookie *http.Cookie) *http.Request {
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.AddCookie(cookie)
	return request
}

// TestSessionRoundTrip checks that a session the gate issued reads back
// as the same identity.
func TestSessionRoundTrip(t *testing.T) {
	s := sessions{key: []byte("a key for the test")}
	now := time.Unix(1_800_000_000, 0)
	want := Identity{Login: "alice", Name: "Alice A."}

	cookie := issueForTest(t, s, want, now)

	got, ok := s.read(requestWith(cookie), now.Add(time.Hour))
	if !ok || got != want {
		t.Fatalf("read = %+v, %v; want %+v", got, ok, want)
	}
}

// TestSessionRefused checks the three ways a cookie is not a session:
// it is past its expiry, its content was changed after signing, or it
// was signed with another key.
func TestSessionRefused(t *testing.T) {
	s := sessions{key: []byte("a key for the test")}
	now := time.Unix(1_800_000_000, 0)
	cookie := issueForTest(t, s, Identity{Login: "alice"}, now)

	// Expired.
	if _, ok := s.read(requestWith(cookie), now.Add(sessionLifetime+time.Second)); ok {
		t.Error("an expired session was accepted")
	}

	// Changed: the payload is swapped for another identity's, and the
	// signature kept.
	other := issueForTest(t, s, Identity{Login: "mallory"}, now)
	payload, _, _ := strings.Cut(other.Value, sessionSeparator)
	_, signature, _ := strings.Cut(cookie.Value, sessionSeparator)
	forged := &http.Cookie{Name: sessionCookie, Value: payload + sessionSeparator + signature}
	if _, ok := s.read(requestWith(forged), now); ok {
		t.Error("a forged session was accepted")
	}

	// Another key.
	stranger := sessions{key: []byte("some other key")}
	if _, ok := stranger.read(requestWith(cookie), now); ok {
		t.Error("a session signed with another key was accepted")
	}
}
