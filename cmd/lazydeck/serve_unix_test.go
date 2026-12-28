//go:build unix

package main

import (
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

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

// TestServeOutlivesItsStderrReader guards the engine plugins' auto-start:
// Unity starts serve with stderr on a pipe it reads, and serve outlives
// the editor. With Go's default SIGPIPE handling, serve's next log line
// after the editor exited killed it, leaving serve.json behind, so the
// plugin would not start it again. Here the corrupt key store makes a
// key-shaped bearer log a line once the pipe's reader is gone.
func TestServeOutlivesItsStderrReader(t *testing.T) {
	if os.Getenv("LAZYDECK_TEST_MAIN") == "1" {
		return
	}
	root := t.TempDir()
	keyStore := filepath.Join(root, "config", "lazydeck", "api-keys.json")
	if err := os.MkdirAll(filepath.Dir(keyStore), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyStore, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestMainHelper$", "--", "serve", "--fixture")
	cmd.Env = append(os.Environ(),
		"LAZYDECK_TEST_MAIN=1",
		"HOME="+root,
		"XDG_CONFIG_HOME="+filepath.Join(root, "config"),
		"XDG_STATE_HOME="+filepath.Join(root, "state"),
		"XDG_RUNTIME_DIR="+filepath.Join(root, "run"),
		"LAZYDECK_AUTOSTART=0",
	)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })

	connPath := filepath.Join(root, "run", "lazydeck", "serve.json")
	var info server.ConnectionInfo
	deadline := time.Now().Add(10 * time.Second)
	for {
		if info, err = server.ReadConnectionInfo(connPath); err == nil && info.BaseURL != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("serve did not write its connection file within 10s")
		}
		time.Sleep(20 * time.Millisecond)
	}

	_ = stderr.Close() // the editor has gone

	for range 3 {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, info.BaseURL+"/v1/devices", nil)
		req.Header.Set("Authorization", "Bearer ldk_000000000000_00")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("serve stopped answering after its stderr reader went away: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("GET /v1/devices = %d, want 401", resp.StatusCode)
		}
	}

	select {
	case err := <-exited:
		t.Fatalf("serve exited after its stderr reader went away: %v", err)
	default:
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			t.Fatalf("serve exited with %v after SIGTERM, want a clean shutdown", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not shut down within 15s of SIGTERM")
	}
	if _, err := os.Stat(connPath); !os.IsNotExist(err) {
		t.Errorf("connection file still present after shutdown (stat err %v)", err)
	}
}

// startServeHelper runs `lazydeck serve --fixture` as a subprocess, through
// wrapper (e.g. nohup) if given, and waits for its connection file.
//
// It catches SIGHUP briefly around cmd.Start so the child always starts
// with SIGHUP at SIG_DFL (POSIX execve resets caught signals to SIG_DFL,
// whereas inherited SIG_IGN survives exec). Without this, running `go test`
// from a runner that ignores SIGHUP (e.g. nohup, cron, or headless CI)
// makes TestServeShutsDownCleanlyOnHangup time out because serveStopSignals
// sees signal.Ignored(syscall.SIGHUP), and masks whether nohup itself
// ignored SIGHUP in TestServeUnderNohupIgnoresHangup.
func startServeHelper(t *testing.T, wrapper ...string) (cmd *exec.Cmd, exited <-chan error, connPath string) {
	t.Helper()
	root := t.TempDir()
	argv := append(wrapper, os.Args[0], "-test.run=^TestMainHelper$", "--", "serve", "--fixture")
	cmd = exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(),
		"LAZYDECK_TEST_MAIN=1",
		"HOME="+root,
		"XDG_CONFIG_HOME="+filepath.Join(root, "config"),
		"XDG_STATE_HOME="+filepath.Join(root, "state"),
		"XDG_RUNTIME_DIR="+filepath.Join(root, "run"),
		"LAZYDECK_AUTOSTART=0",
	)
	guard := make(chan os.Signal, 1)
	signal.Notify(guard, syscall.SIGHUP)
	err := cmd.Start()
	signal.Stop(guard)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })

	connPath = filepath.Join(root, "run", "lazydeck", "serve.json")
	deadline := time.Now().Add(10 * time.Second)
	for {
		if info, err := server.ReadConnectionInfo(connPath); err == nil && info.BaseURL != "" {
			return cmd, done, connPath
		}
		if time.Now().After(deadline) {
			t.Fatal("serve did not write its connection file within 10s")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Closing the terminal serve runs in sends it SIGHUP. Go's default for that
// is to die on the spot, which left serve.json behind (so `lazydeck mcp`
// and the engine plugins refused to start serve again) and any deploy's
// uv/ssh/rsync children running.
func TestServeShutsDownCleanlyOnHangup(t *testing.T) {
	if os.Getenv("LAZYDECK_TEST_MAIN") == "1" {
		return
	}
	cmd, exited, connPath := startServeHelper(t)
	if err := cmd.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		if err != nil {
			t.Errorf("serve exited with %v after SIGHUP, want a clean shutdown", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not shut down within 15s of SIGHUP")
	}
	if _, err := os.Stat(connPath); !os.IsNotExist(err) {
		t.Errorf("connection file still present after shutdown (stat err %v)", err)
	}
}

// Regression guard: running `go test` under nohup or a headless runner that
// ignores SIGHUP must still exercise clean SIGHUP shutdown in the child.
func TestServeShutsDownCleanlyOnHangupWhenParentIgnoresSIGHUP(t *testing.T) {
	if os.Getenv("LAZYDECK_TEST_MAIN") == "1" {
		return
	}
	wasIgnored := signal.Ignored(syscall.SIGHUP)
	signal.Ignore(syscall.SIGHUP)
	t.Cleanup(func() {
		if !wasIgnored {
			signal.Reset(syscall.SIGHUP)
		}
	})
	TestServeShutsDownCleanlyOnHangup(t)
}

// `nohup lazydeck serve` asks to outlive the terminal: the SIGHUP it was
// started ignoring must stay ignored.
func TestServeUnderNohupIgnoresHangup(t *testing.T) {
	if os.Getenv("LAZYDECK_TEST_MAIN") == "1" {
		return
	}
	nohup, err := exec.LookPath("nohup")
	if err != nil {
		t.Skip("nohup not installed")
	}
	cmd, exited, _ := startServeHelper(t, nohup)
	if err := cmd.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		t.Fatalf("serve exited after SIGHUP under nohup: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		if err != nil {
			t.Errorf("serve exited with %v after SIGTERM, want a clean shutdown", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not shut down within 15s of SIGTERM")
	}
}

type idleModel struct{}

func (idleModel) Init() tea.Cmd                         { return nil }
func (m idleModel) Update(tea.Msg) (tea.Model, tea.Cmd) { return m, nil }
func (idleModel) View() string                          { return "" }

// The TUI has to return from Run on SIGHUP, so that run() reaches
// Model.Shutdown and stops the device commands still going.
func TestTUIQuitsOnHangup(t *testing.T) {
	// Keeps the signal from killing the test binary if quitOnHangup does
	// not ask for it.
	guard := make(chan os.Signal, 1)
	signal.Notify(guard, syscall.SIGHUP)
	defer signal.Stop(guard)

	p := tea.NewProgram(idleModel{}, tea.WithInput(nil), tea.WithOutput(io.Discard))
	stop := quitOnHangup(p)
	defer stop()
	done := make(chan error, 1)
	go func() {
		_, err := p.Run()
		done <- err
	}()
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run = %v, want a clean quit", err)
		}
	case <-time.After(10 * time.Second):
		p.Kill()
		t.Fatal("the TUI kept running after SIGHUP")
	}
}
