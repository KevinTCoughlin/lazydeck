//go:build unix

package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kevintcoughlin/lazydeck/internal/server"
)

// fakeServeBin writes a stand-in for `lazydeck` that records its argv and,
// like a real `lazydeck serve`, writes the connection file pointing at
// baseURL. It never starts a real server or touches devices.
func fakeServeBin(t *testing.T, connPath, baseURL string) (bin, argsFile string) {
	t.Helper()
	dir := t.TempDir()
	argsFile = filepath.Join(dir, "args")
	info, err := json.Marshal(server.ConnectionInfo{PID: 1, BaseURL: baseURL, Token: "spawned", APIVersion: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	infoFile := filepath.Join(dir, "info.json")
	if err := os.WriteFile(infoFile, info, 0o600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"printf '%s ' \"$@\" > '" + argsFile + "'\n" +
		"mkdir -p '" + filepath.Dir(connPath) + "'\n" +
		"cp '" + infoFile + "' '" + connPath + "'\n"
	bin = filepath.Join(dir, "lazydeck")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, argsFile
}

func healthServer(t *testing.T) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/health" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","api_version":"v1"}`))
	}))
	t.Cleanup(ts.Close)
	return ts
}

// TestEnsureServingSpawnsServe covers the auto-start path: with no
// connection file, EnsureServing runs LAZYDECK_BIN as `serve` (plus
// `--fixture` when asked) and returns once the file it writes answers
// /v1/health.
func TestEnsureServingSpawnsServe(t *testing.T) {
	for _, tc := range []struct {
		name     string
		fixture  bool
		wantArgs string
	}{
		{"real backend", false, "serve "},
		{"fixture backend", true, "serve --fixture "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			connPath := withConnectionFileDir(t)
			t.Setenv("LAZYDECK_AUTOSTART", "")
			ts := healthServer(t)
			bin, argsFile := fakeServeBin(t, connPath, ts.URL)
			t.Setenv("LAZYDECK_BIN", bin)

			info, err := EnsureServing(t.Context(), tc.fixture)
			if err != nil {
				t.Fatalf("EnsureServing: %v", err)
			}
			if info.BaseURL != ts.URL || info.Token != "spawned" {
				t.Errorf("info = %+v, want the spawned server's %s", info, ts.URL)
			}
			args, err := os.ReadFile(argsFile)
			if err != nil {
				t.Fatalf("spawned binary did not run: %v", err)
			}
			if string(args) != tc.wantArgs {
				t.Errorf("spawned with %q, want %q", args, tc.wantArgs)
			}
		})
	}
}

func TestEnsureServingSpawnFailure(t *testing.T) {
	withConnectionFileDir(t)
	t.Setenv("LAZYDECK_AUTOSTART", "1")
	missing := filepath.Join(t.TempDir(), "no-such-lazydeck")
	t.Setenv("LAZYDECK_BIN", missing)

	_, err := EnsureServing(t.Context(), false)
	if err == nil || !strings.Contains(err.Error(), "auto-starting") {
		t.Fatalf("EnsureServing with a missing binary = %v, want an auto-starting error", err)
	}
}

// TestEnsureServingSpawnHonorsContext: a spawned serve that never becomes
// healthy must not hold the caller past its own cancellation.
func TestEnsureServingSpawnHonorsContext(t *testing.T) {
	withConnectionFileDir(t)
	t.Setenv("LAZYDECK_AUTOSTART", "")
	bin := filepath.Join(t.TempDir(), "lazydeck")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LAZYDECK_BIN", bin)

	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := EnsureServing(ctx, false)
	if err == nil {
		t.Fatal("want an error when serve never writes its connection file")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("EnsureServing took %s after its context ended, want it to return promptly", elapsed)
	}
}

func TestExecutablePath(t *testing.T) {
	t.Setenv("LAZYDECK_BIN", "/opt/custom/lazydeck")
	if got, err := executablePath(); err != nil || got != "/opt/custom/lazydeck" {
		t.Errorf("executablePath() with LAZYDECK_BIN = %q, %v; want the override", got, err)
	}
	t.Setenv("LAZYDECK_BIN", "")
	self, _ := os.Executable()
	if got, err := executablePath(); err != nil || got != self {
		t.Errorf("executablePath() = %q, %v; want this binary %q", got, err, self)
	}
}

func TestRunFailsWithoutServe(t *testing.T) {
	withConnectionFileDir(t)
	t.Setenv("LAZYDECK_AUTOSTART", "0")
	err := Run(t.Context(), Options{Version: "test"})
	if err == nil || !strings.Contains(err.Error(), "connecting to lazydeck serve") {
		t.Fatalf("Run = %v, want a connecting-to-serve error", err)
	}
}
