package tui

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kevintcoughlin/lazydeck/internal/client"
)

// TestSSHArgsTimeoutsWithRealSSH asks the local ssh client (ssh -G, which
// never connects) how it reads the connect timeout and keepalives.
func TestSSHArgsTimeoutsWithRealSSH(t *testing.T) {
	sshPath, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("no ssh client")
	}
	info := client.ConnectionInfo{Address: "192.0.2.1", Login: "deck", KeyPath: "/nonexistent", KnownHostsPath: "/kh"}
	args := append([]string{"-G", "-F", "/dev/null"}, sshArgs(&info)...)
	out, err := exec.Command(sshPath, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("ssh -G: %v: %s", err, out)
	}
	for _, want := range []string{"connecttimeout 10", "serveraliveinterval 15", "serveralivecountmax 3"} {
		if !strings.Contains(string(out), "\n"+want+"\n") {
			t.Errorf("ssh -G output lacks %q", want)
		}
	}
}

// TestSSHGivesUpOnSilentDevkit points the real ssh client, with sshArgs,
// at a fake devkit on 127.0.0.1 that accepts the TCP connection and then
// never says anything: the failure mode of a devkit that is wedged or half
// asleep. ssh must fail within the connect timeout instead of holding the
// suspended TUI's terminal indefinitely.
func TestSSHGivesUpOnSilentDevkit(t *testing.T) {
	sshPath, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("no ssh client")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c) // held open, silent
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	})

	old := sshConnectTimeoutSeconds
	sshConnectTimeoutSeconds = 1
	t.Cleanup(func() { sshConnectTimeoutSeconds = old })

	dir := t.TempDir()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	info := client.ConnectionInfo{
		Address:        "127.0.0.1",
		Login:          "deck",
		KeyPath:        filepath.Join(dir, "no-such-key"),
		KnownHostsPath: filepath.Join(dir, "known_hosts"),
	}
	args := append([]string{"-F", "/dev/null", "-o", "BatchMode=yes", "-p", port}, sshArgs(&info)...)
	args = append(args, "true")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, sshPath, args...)
	cmd.Env = append(os.Environ(), "HOME="+dir)
	start := time.Now()
	out, err := cmd.CombinedOutput()
	elapsed := time.Since(start)
	if ctx.Err() != nil {
		t.Fatalf("ssh still waiting on a silent devkit after %v", elapsed)
	}
	if err == nil {
		t.Fatalf("ssh succeeded against a silent server: %s", out)
	}
	if elapsed > 10*time.Second {
		t.Errorf("ssh took %v to give up; the connect timeout is %ds", elapsed, sshConnectTimeoutSeconds)
	}
	if !strings.Contains(strings.ToLower(string(out)), "timed out") {
		t.Errorf("ssh output = %q, want a timeout", out)
	}
}
