package main

import (
	"bytes"
	"errors"
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// sandboxEnv points every directory lazydeck reads or writes (config, state,
// runtime, cache, home) at a fresh temp dir, so CLI tests never see the
// developer's real devices.toml, API keys, audit log or a running serve.
func sandboxEnv(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, kv := range [][2]string{
		{"HOME", root},
		{"XDG_CONFIG_HOME", filepath.Join(root, "config")},
		{"XDG_STATE_HOME", filepath.Join(root, "state")},
		{"XDG_RUNTIME_DIR", filepath.Join(root, "run")},
		{"XDG_CACHE_HOME", filepath.Join(root, "cache")},
		{"XDG_DATA_HOME", filepath.Join(root, "data")},
		{"LAZYDECK_REGISTRY", ""},
		{"LAZYDECK_AUDIT_LOG", ""},
		{"LAZYDECK_AUTOSTART", "0"},
		{"LAZYDECK_BIN", ""},
	} {
		t.Setenv(kv[0], kv[1])
	}
	return root
}

// captureStdout runs fn with os.Stdout redirected and returns what it wrote.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() {
		data, _ := io.ReadAll(r)
		done <- string(data)
	}()
	defer func() { os.Stdout = old }()
	fn()
	_ = w.Close()
	os.Stdout = old
	return <-done
}

// runMain calls main() in-process with the given arguments. Only use it for
// paths that return normally; exit paths go through runMainSubprocess.
func runMain(t *testing.T, args ...string) string {
	t.Helper()
	oldArgs := os.Args
	t.Cleanup(func() { os.Args = oldArgs })
	os.Args = append([]string{"lazydeck"}, args...)
	return captureStdout(t, main)
}

func TestRunVersionCommandArguments(t *testing.T) {
	oldV := version
	t.Cleanup(func() { version = oldV })
	version = "7.7.7"

	var stdout, stderr bytes.Buffer
	if err := runVersionCommand(nil, &stdout, &stderr); err != nil {
		t.Fatalf("runVersionCommand(nil) = %v", err)
	}
	if !strings.Contains(stdout.String(), "lazydeck 7.7.7 ") {
		t.Errorf("stdout = %q, want version line", stdout.String())
	}

	cases := []struct {
		name   string
		args   []string
		want   string
		wantIs error
	}{
		{name: "help", args: []string{"-h"}, wantIs: flag.ErrHelp},
		{name: "unknown flag", args: []string{"--bogus"}, want: "flag provided but not defined"},
		{name: "positional", args: []string{"extra"}, want: `unexpected argument "extra"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stdout.Reset()
			stderr.Reset()
			err := runVersionCommand(tc.args, &stdout, &stderr)
			if err == nil {
				t.Fatalf("runVersionCommand(%q) = nil, want an error", tc.args)
			}
			if tc.wantIs != nil && !errors.Is(err, tc.wantIs) {
				t.Errorf("runVersionCommand(%q) = %v, want %v", tc.args, err, tc.wantIs)
			}
			if tc.want != "" && !strings.Contains(err.Error(), tc.want) {
				t.Errorf("runVersionCommand(%q) = %v, want it to mention %q", tc.args, err, tc.want)
			}
		})
	}
}

func TestRunMCPCommandArguments(t *testing.T) {
	sandboxEnv(t)
	cases := []struct {
		name   string
		args   []string
		want   string
		wantIs error
	}{
		{name: "help", args: []string{"-h"}, wantIs: flag.ErrHelp},
		{name: "long help", args: []string{"--help"}, wantIs: flag.ErrHelp},
		{name: "unknown flag", args: []string{"--allow-mutation"}, want: "flag provided but not defined"},
		{name: "positional", args: []string{"extra"}, want: `unexpected argument "extra"`},
		{name: "equals form", args: []string{"--fixture=true", "--allow-mutations=true"}, want: "auto-start is disabled"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			err := runMCPCommand(tc.args, &stderr)
			if err == nil {
				t.Fatalf("runMCPCommand(%q) = nil, want an error", tc.args)
			}
			if tc.wantIs != nil && !errors.Is(err, tc.wantIs) {
				t.Errorf("runMCPCommand(%q) = %v, want %v", tc.args, err, tc.wantIs)
			}
			if tc.want != "" && !strings.Contains(err.Error(), tc.want) {
				t.Errorf("runMCPCommand(%q) = %v, want it to mention %q", tc.args, err, tc.want)
			}
		})
	}
}

func TestEffectiveVersion(t *testing.T) {
	oldV, oldC := version, commit
	t.Cleanup(func() { version, commit = oldV, oldC })

	version, commit = "1.4.0", "abc123"
	if got := effectiveVersion(); got != "1.4.0" {
		t.Errorf("effectiveVersion() = %q, want the ldflags version", got)
	}
	if v, c := effectiveBuild(); v != "1.4.0" || c != "abc123" {
		t.Errorf("effectiveBuild() = %q, %q; want ldflags values untouched", v, c)
	}

	// A dev build falls back to module build info; under `go test` the
	// main module version is "(devel)" or empty, never "dev" plus a blank.
	version = "dev"
	if got := effectiveVersion(); got == "" {
		t.Error("effectiveVersion() for a dev build is empty")
	}
}

// TestUsageDocumentsEveryCommandAndEnvVar keeps `lazydeck help` honest: each
// subcommand main() dispatches and each LAZYDECK_* variable the Go side reads
// must be described.
func TestUsageDocumentsEveryCommandAndEnvVar(t *testing.T) {
	out := captureStdout(t, printUsage)
	for _, want := range []string{
		"lazydeck serve", "--fixture", "--port N", "--listen HOST:PORT", "--registry PATH",
		"api-key create", "api-key list", "api-key revoke", "--scopes", "--expires-in", "--devices",
		"lazydeck mcp", "--allow-mutations", "lazydeck version", "version --check", "lazydeck help",
		"LAZYDECK_PYTHON_DIR", "LAZYDECK_UV", "LAZYDECK_SSH_STRICT", "LAZYDECK_AUTOSTART", "LAZYDECK_BIN",
		"LAZYDECK_REGISTRY", "LAZYDECK_REGISTRY_MODE", "LAZYDECK_AUDIT_LOG",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("usage does not mention %q", want)
		}
	}
	// Every scope `api-key create` accepts is listed.
	for _, scope := range []string{"read", "discover", "pair", "deploy", "logs:sync", "jobs:cancel"} {
		if !strings.Contains(out, scope) {
			t.Errorf("usage does not list scope %q", scope)
		}
	}
}

func TestMainDispatch(t *testing.T) {
	sandboxEnv(t)
	oldV := version
	t.Cleanup(func() { version = oldV })
	version = "7.7.7"

	cases := []struct {
		args []string
		want string
	}{
		{[]string{"version"}, "lazydeck 7.7.7 "},
		{[]string{"--version"}, "lazydeck 7.7.7 "},
		{[]string{"-v"}, "lazydeck 7.7.7 "},
		{[]string{"help"}, "Usage:"},
		{[]string{"--help"}, "Usage:"},
		{[]string{"-h"}, "Usage:"},
		{[]string{"api-key", "list"}, "No API keys."},
	}
	for _, tc := range cases {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			out := runMain(t, tc.args...)
			if !strings.Contains(out, tc.want) {
				t.Errorf("lazydeck %s printed %q, want it to contain %q", strings.Join(tc.args, " "), out, tc.want)
			}
		})
	}
}

func TestRunServeArgumentErrors(t *testing.T) {
	sandboxEnv(t)
	cases := []struct {
		name   string
		args   []string
		want   string
		wantIs error
	}{
		{name: "help", args: []string{"-h"}, wantIs: flag.ErrHelp},
		{name: "unknown flag", args: []string{"--bogus"}, want: "flag provided but not defined"},
		{name: "bad port", args: []string{"--port", "abc"}, want: "invalid value"},
		{name: "positional", args: []string{"extra"}, want: `unexpected argument "extra"`},
		{name: "missing registry", args: []string{"--fixture", "--registry", "/nonexistent/registry.toml"}, want: "/nonexistent/registry.toml"},
		// --listen refuses to start with no active API key, before binding.
		{name: "listen without keys", args: []string{"--fixture", "--listen", "127.0.0.1:47999"}, want: "no active API key"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var err error
			// flag's own usage goes to stderr; keep test output quiet.
			_ = captureStdout(t, func() { err = runServe(tc.args) })
			if err == nil {
				t.Fatalf("runServe(%q) = nil, want an error", tc.args)
			}
			if tc.wantIs != nil && !errors.Is(err, tc.wantIs) {
				t.Errorf("runServe(%q) = %v, want %v", tc.args, err, tc.wantIs)
			}
			if tc.want != "" && !strings.Contains(err.Error(), tc.want) {
				t.Errorf("runServe(%q) = %v, want it to mention %q", tc.args, err, tc.want)
			}
		})
	}
}

func TestRunMCPWithoutServe(t *testing.T) {
	sandboxEnv(t)
	err := runMCP(true, false)
	if err == nil || !strings.Contains(err.Error(), "auto-start is disabled") {
		t.Fatalf("runMCP with auto-start off = %v, want the auto-start-disabled error", err)
	}
}

func TestRunAPIKeyCommandUsesConfigDir(t *testing.T) {
	root := sandboxEnv(t)
	var err error
	out := captureStdout(t, func() {
		err = runAPIKeyCommand([]string{"create", "--name", "ci"})
	})
	if err != nil {
		t.Fatalf("api-key create: %v", err)
	}
	if !strings.HasPrefix(strings.TrimSpace(out), "ldk_") {
		t.Errorf("api-key create printed %q, want a key", out)
	}
	keys := filepath.Join(root, "config", "lazydeck", "api-keys.json")
	info, err := os.Stat(keys)
	if err != nil {
		t.Fatalf("key store not written under XDG_CONFIG_HOME: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("key store mode = %v, want 0600", info.Mode().Perm())
	}
}

func TestRunFailsWithoutUV(t *testing.T) {
	sandboxEnv(t)
	t.Setenv("LAZYDECK_UV", filepath.Join(t.TempDir(), "no-uv"))
	err := run()
	if err == nil || !strings.Contains(err.Error(), "uv is required") {
		t.Fatalf("run() with a missing uv = %v, want the uv-required error", err)
	}
}

// TestMainExitCodes re-runs this test binary as `lazydeck` to check the
// paths where main() prints an error and exits 1.
func TestMainExitCodes(t *testing.T) {
	if os.Getenv("LAZYDECK_TEST_MAIN") == "1" {
		return
	}
	cases := []struct {
		args       []string
		wantStderr string
		wantExit   int
	}{
		{[]string{"serve", "extra"}, `lazydeck: unexpected argument "extra"`, 1},
		{[]string{"serve", "-h"}, "Usage of serve", 0},
		{[]string{"api-key", "bogus"}, "lazydeck:", 1},
		{[]string{"api-key", "create", "-h"}, "", 0},
		{[]string{"mcp"}, "lazydeck: connecting to lazydeck serve", 1},
		{[]string{"mcp", "-h"}, "Usage of mcp", 0},
		{[]string{"mcp", "--allow-mutation"}, "flag provided but not defined: -allow-mutation", 1},
		{[]string{"mcp", "extra"}, `lazydeck: unexpected argument "extra"`, 1},
		{[]string{"version", "-h"}, "Usage of version", 0},
		{[]string{"version", "--bogus"}, "flag provided but not defined: -bogus", 1},
		{[]string{"version", "extra"}, `lazydeck: unexpected argument "extra"`, 1},
	}
	for _, tc := range cases {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			root := t.TempDir()
			cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestMainHelper$", "--"}, tc.args...)...)
			cmd.Env = append(os.Environ(),
				"LAZYDECK_TEST_MAIN=1",
				"HOME="+root,
				"XDG_CONFIG_HOME="+filepath.Join(root, "config"),
				"XDG_STATE_HOME="+filepath.Join(root, "state"),
				"XDG_RUNTIME_DIR="+filepath.Join(root, "run"),
				"LAZYDECK_AUTOSTART=0",
			)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			err := cmd.Run()
			code := 0
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				code = exitErr.ExitCode()
			} else if err != nil {
				t.Fatalf("running helper: %v", err)
			}
			if code != tc.wantExit {
				t.Errorf("exit code = %d, want %d (stderr %q)", code, tc.wantExit, stderr.String())
			}
			if !strings.Contains(stderr.String(), tc.wantStderr) {
				t.Errorf("stderr = %q, want it to contain %q", stderr.String(), tc.wantStderr)
			}
		})
	}
}

// TestMainHelper is the subprocess body for TestMainExitCodes: it runs
// main() with the arguments after "--".
func TestMainHelper(t *testing.T) {
	if os.Getenv("LAZYDECK_TEST_MAIN") != "1" {
		t.Skip("subprocess helper for TestMainExitCodes")
	}
	args := os.Args
	for i, a := range args {
		if a == "--" {
			args = args[i+1:]
			break
		}
	}
	os.Args = append([]string{"lazydeck"}, args...)
	main()
	os.Exit(0)
}
