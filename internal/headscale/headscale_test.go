package headscale

import (
	"context"
	"os/exec"
	"testing"
	"time"
)

const binaryName = "headscale"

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

func TestServerUsersAndKeys(t *testing.T) {
	server := startForTest(t)
	ctx := context.Background()

	// EnsureUser should be idempotent.
	first, err := server.EnsureUser(ctx, "alice", "Alice")
	if err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}
	second, err := server.EnsureUser(ctx, "alice", "Alice")
	if err != nil {
		t.Fatalf("EnsureUser (second call): %v", err)
	}
	if first.ID == 0 || first != second {
		t.Fatalf("EnsureUser returned %+v then %+v", first, second)
	}

	key, err := server.CreateKey(ctx, first, time.Minute)
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}
	if key == "" {
		t.Fatal("CreateKey returned empty key")
	}

	nodes, err := server.Nodes(ctx)
	if err != nil {
		t.Fatalf("Nodes: %v", err)
	}
	if len(nodes) != 0 {
		t.Fatalf("Nodes = %+v, want empty", nodes)
	}
}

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
