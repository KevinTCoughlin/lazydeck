//go:build unix

package main

import (
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/kevintcoughlin/lazydeck/internal/server"
)

// TestRunServeFixtureLifecycle runs `lazydeck serve --fixture` in-process:
// it must write a connection file that answers /v1/health with its token,
// write the audit log under XDG_STATE_HOME, and on SIGINT shut down cleanly
// and remove the connection file.
func TestRunServeFixtureLifecycle(t *testing.T) {
	root := sandboxEnv(t)
	connPath := filepath.Join(root, "run", "lazydeck", "serve.json")

	done := make(chan error, 1)
	go func() { done <- runServe([]string{"--fixture"}) }()

	var info server.ConnectionInfo
	deadline := time.Now().Add(10 * time.Second)
	for {
		var err error
		if info, err = server.ReadConnectionInfo(connPath); err == nil && info.BaseURL != "" {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("serve exited before writing its connection file: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("serve did not write its connection file within 10s")
		}
		time.Sleep(20 * time.Millisecond)
	}

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, info.BaseURL+"/v1/health", nil)
	req.Header.Set("Authorization", "Bearer "+info.Token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /v1/health: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("/v1/health = %d, want 200", resp.StatusCode)
	}

	// runServe registered for SIGINT via signal.NotifyContext before it
	// wrote the connection file, so this is delivered to it, not fatal.
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serve returned %v after SIGINT, want a clean shutdown", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not shut down within 15s of SIGINT")
	}
	if _, err := os.Stat(connPath); !os.IsNotExist(err) {
		t.Errorf("connection file still present after shutdown (stat err %v)", err)
	}
	if _, err := os.Stat(filepath.Join(root, "state", "lazydeck", "audit.log")); err != nil {
		t.Errorf("audit log not under XDG_STATE_HOME: %v", err)
	}
}
