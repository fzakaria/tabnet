package headscale

import (
	"context"
	"os/exec"
	"testing"
	"time"
)

// binaryName is the program the tests look for on PATH.
const binaryName = "headscale"

// startForTest runs a real headscale in a temporary directory, and
// skips the test on a machine that has no headscale.
func startForTest(t *testing.T) *Server {
	t.Helper()

	binary, err := exec.LookPath(binaryName)
	if err != nil {
		t.Skip("no headscale on PATH")
	}

	server, err := Start(context.Background(), Config{
		Binary:    binary,
		PublicURL: "http://localhost:8080",
		Dir:       t.TempDir(),
		Logf:      t.Logf,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(server.Close)

	return server
}

// TestServerUsersAndKeys checks the calls a sign-in makes against a real
// headscale: a user is created once and found the second time, and a key
// for the user comes back.
func TestServerUsersAndKeys(t *testing.T) {
	server := startForTest(t)
	ctx := context.Background()

	// The same name twice is one user.
	first, err := server.EnsureUser(ctx, "alice", "Alice")
	if err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}
	second, err := server.EnsureUser(ctx, "alice", "Alice")
	if err != nil {
		t.Fatalf("EnsureUser again: %v", err)
	}
	if first.ID == 0 || first != second {
		t.Fatalf("EnsureUser gave %+v and then %+v", first, second)
	}

	// A key for the user.
	key, err := server.CreateKey(ctx, first, time.Minute)
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}
	if key == "" {
		t.Fatal("CreateKey gave an empty key")
	}

	// No node has used the key yet.
	nodes, err := server.Nodes(ctx)
	if err != nil {
		t.Fatalf("Nodes: %v", err)
	}
	if len(nodes) != 0 {
		t.Fatalf("Nodes = %+v, want none", nodes)
	}
}

// TestServerEscapedUser checks that headscale accepts the names Username
// makes for logins it would refuse as they are.
func TestServerEscapedUser(t *testing.T) {
	server := startForTest(t)

	for _, login := range []string{"0day", "a", "farid@example.com"} {
		name, err := Username(login)
		if err != nil {
			t.Fatalf("Username(%q): %v", login, err)
		}
		if _, err := server.EnsureUser(context.Background(), name, login); err != nil {
			t.Errorf("EnsureUser(%q): %v", name, err)
		}
	}
}
