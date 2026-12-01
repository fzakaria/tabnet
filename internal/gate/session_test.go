package gate

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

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

func requestWith(cookie *http.Cookie) *http.Request {
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.AddCookie(cookie)
	return request
}

func TestSessionRoundTrip(t *testing.T) {
	s := sessions{key: []byte("test-session-key")}
	now := time.Unix(1_800_000_000, 0)
	want := Identity{Login: "alice", Name: "Alice A."}

	cookie := issueForTest(t, s, want, now)

	got, ok := s.read(requestWith(cookie), now.Add(time.Hour))
	if !ok || got != want {
		t.Fatalf("read = %+v, %v; want %+v", got, ok, want)
	}
}

func TestSessionRefused(t *testing.T) {
	s := sessions{key: []byte("test-session-key")}
	now := time.Unix(1_800_000_000, 0)
	cookie := issueForTest(t, s, Identity{Login: "alice"}, now)

	// Expired session.
	if _, ok := s.read(requestWith(cookie), now.Add(sessionLifetime+time.Second)); ok {
		t.Error("accepted expired session")
	}

	// Tampered payload with original signature.
	other := issueForTest(t, s, Identity{Login: "mallory"}, now)
	payload, _, _ := strings.Cut(other.Value, sessionSeparator)
	_, signature, _ := strings.Cut(cookie.Value, sessionSeparator)
	forged := &http.Cookie{Name: sessionCookie, Value: payload + sessionSeparator + signature}
	if _, ok := s.read(requestWith(forged), now); ok {
		t.Error("accepted tampered session")
	}

	// Signed with a different key.
	stranger := sessions{key: []byte("other-session-key")}
	if _, ok := stranger.read(requestWith(cookie), now); ok {
		t.Error("accepted session signed with wrong key")
	}
}
