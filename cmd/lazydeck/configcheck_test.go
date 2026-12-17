package main

import (
	"bytes"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfigFiles(t *testing.T, devices, user string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "xdg"))
	t.Setenv("LAZYDECK_REGISTRY", "")
	t.Setenv("LAZYDECK_REGISTRY_MODE", "")
	devicesPath := filepath.Join(dir, "devices.toml")
	userPath := filepath.Join(dir, "config.yml")
	if err := os.WriteFile(devicesPath, []byte(devices), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(userPath, []byte(user), 0o644); err != nil {
		t.Fatal(err)
	}
	return devicesPath, userPath
}

func TestConfigCheckClean(t *testing.T) {
	devices, user := writeConfigFiles(t,
		"[[device]]\nname = \"deck\"\nmachine = \"steamdeck.local\"\n",
		"customCommands:\n  - key: p\n    name: ping\n    command: ping -c 1 {{.Machine}}\n")
	var out, errOut bytes.Buffer
	if err := runConfig([]string{"check", "--devices", devices, "--user-config", user}, &out, &errOut); err != nil {
		t.Fatalf("clean config: %v\n%s", err, out.String())
	}
	want := "devices.toml " + devices + ": 1 device\n  ok\nconfig.yml " + user + ": 1 custom command\n  ok\nno problems found\n"
	if out.String() != want {
		t.Errorf("output:\n%s\nwant:\n%s", out.String(), want)
	}
}

func TestConfigCheckErrorsAndWarnings(t *testing.T) {
	devices, user := writeConfigFiles(t,
		"[[device]]\nname = \"deck\"\nmachine = \"a\"\n[[device]]\nname = \"deck\"\nmachine = \"b\"\n",
		"customCommands:\n  - key: s\n    name: \"\\e]52;c;evil\\a\"\n    command: echo\n")
	var out, errOut bytes.Buffer
	err := runConfig([]string{"check", "--devices", devices, "--user-config", user}, &out, &errOut)
	if !errors.Is(err, errConfigProblems) {
		t.Fatalf("err = %v, want errConfigProblems", err)
	}
	got := out.String()
	for _, w := range []string{
		`error: device #2 ("deck") has the same name as device #1`,
		`"s" is a built-in key, so this command never runs`,
		"1 error, 1 warning\n",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q:\n%s", w, got)
		}
	}
	if strings.ContainsAny(got, "\x1b\x07") {
		t.Errorf("output carries raw control characters from the file: %q", got)
	}
}

func TestConfigCheckStrict(t *testing.T) {
	devices, user := writeConfigFiles(t,
		"refresh_interval_seconds = -1\n",
		"")
	var out, errOut bytes.Buffer
	if err := runConfig([]string{"check", "--devices", devices, "--user-config", user}, &out, &errOut); err != nil {
		t.Fatalf("warnings alone should pass: %v", err)
	}
	if !strings.HasSuffix(out.String(), "0 errors, 1 warning\n") {
		t.Errorf("tally: %q", out.String())
	}
	out.Reset()
	if err := runConfig([]string{"check", "--strict", "--devices", devices, "--user-config", user}, &out, &errOut); !errors.Is(err, errConfigProblems) {
		t.Fatalf("--strict with a warning: err = %v", err)
	}
}

func TestConfigCheckUsage(t *testing.T) {
	var out, errOut bytes.Buffer
	for _, args := range [][]string{nil, {"chek"}, {"check", "extra"}, {"check", "--nope"}} {
		if err := runConfig(args, &out, &errOut); err == nil || errors.Is(err, errConfigProblems) {
			t.Errorf("runConfig(%q) = %v, want a usage error", args, err)
		}
	}
	if err := runConfig([]string{"check", "-h"}, &out, &errOut); !errors.Is(err, flag.ErrHelp) {
		t.Errorf("-h: %v", err)
	}
	if !strings.Contains(errOut.String(), "-strict") {
		t.Errorf("help does not list flags:\n%s", errOut.String())
	}
}
