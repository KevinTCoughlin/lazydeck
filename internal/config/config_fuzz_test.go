package config

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/BurntSushi/toml"
)

// FuzzAddDevice checks AddDevice against arbitrary existing devices.toml
// contents and arbitrary device fields. The name and machine of a device
// added from the discovery wizard come from mDNS, so they are untrusted.
//
// Either AddDevice fails and leaves the file exactly as it was, or the file
// still loads, holds the old devices followed by the new one, and (when it
// already existed) keeps every byte it had before.
func FuzzAddDevice(f *testing.F) {
	f.Add([]byte(""), false, "deck", "steamdeck.local", "")
	f.Add([]byte("[[device]]\nname = \"a\"\nmachine = \"1.2.3.4\"\n"), true, "b", "10.0.0.2", "deck")
	f.Add([]byte("# only a comment"), true, "x\ny", "host\"]]\n[x]", "\x00")
	f.Add([]byte("refresh_interval_seconds = 5\nwebhooks = [\"https://example.test/h\"]\n"), true, "a'''b", "m\\u0000", "\u2028")
	f.Add([]byte("[other]\nkey = 1"), true, "a", "b", "c")
	f.Add([]byte("x = \"\"\"\nopen"), true, "a", "b", "c")
	f.Add([]byte("Device = []\n"), true, "b", "10.0.0.2", "")

	f.Fuzz(func(t *testing.T, existing []byte, exists bool, name, machine, login string) {
		var before Config
		if exists {
			if _, err := toml.Decode(string(existing), &before); err != nil || caseConflict(string(existing)) != "" {
				return // loadLocal would have refused it already
			}
			// A registry setting makes Load resolve another file; AddDevice
			// with a merged registry is covered by the registry tests.
			if before.Registry != "" || before.RegistryMode != "" {
				return
			}
		}
		for _, existing := range before.Devices {
			if existing.Name == name {
				return // rejected as a duplicate before anything is written
			}
		}

		path := filepath.Join(t.TempDir(), "devices.toml")
		if exists {
			if err := os.WriteFile(path, existing, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		cfg := &Config{Devices: append([]Device(nil), before.Devices...)}
		d := Device{Name: name, Machine: machine, Login: login}

		err := AddDevice(path, cfg, d)

		after, readErr := os.ReadFile(path)
		if err != nil {
			if exists && !bytes.Equal(after, existing) {
				t.Fatalf("AddDevice failed (%v) but changed the file:\n%q\nto\n%q", err, existing, after)
			}
			if !exists && readErr == nil {
				t.Fatalf("AddDevice failed (%v) but created the file:\n%q", err, after)
			}
			return
		}
		if exists && !bytes.HasPrefix(after, existing) {
			t.Fatalf("AddDevice rewrote existing bytes:\n%q\nto\n%q", existing, after)
		}

		reloaded, loadErr := loadLocal(path)
		if loadErr != nil {
			t.Fatalf("devices.toml no longer loads after adding %#v: %v\n%q", d, loadErr, after)
		}
		want := append(append([]Device(nil), before.Devices...), d)
		if len(reloaded.Devices) != len(want) {
			t.Fatalf("reloaded %d devices, want %d:\n%q", len(reloaded.Devices), len(want), after)
		}
		for i := range want {
			if reloaded.Devices[i] != want[i] {
				t.Fatalf("device %d reloaded as %#v, want %#v:\n%q", i, reloaded.Devices[i], want[i], after)
			}
		}
	})
}

// FuzzLoadUserConfig loads arbitrary config.yml contents and expands every
// custom command they define. Loading may fail but must not panic, and an
// expanded command never contains a device's own values: those reach sh
// only as the positional parameters $1..$3.
func FuzzLoadUserConfig(f *testing.F) {
	f.Add([]byte("customCommands:\n  - key: p\n    name: ping\n    command: \"ping -c 3 {{.Machine}}\"\n"))
	f.Add([]byte("customCommands:\n  - key: u\n    command: \"ssh {{.Login}}@{{.Machine}} uptime {{.Name}}\"\n"))
	f.Add([]byte("customCommands:\n  - command: \"{{template \\\"command\\\"}}\"\n"))
	f.Add([]byte("customCommands:\n  - command: \"{{range .}}x{{end}}{{.Nope}}{{\"\n"))
	f.Add([]byte("a: &a [*a]\n"))
	f.Add([]byte("customCommands: 7\n"))
	f.Add([]byte(""))
	dev := Device{Name: "NAME-SENTINEL", Machine: "MACHINE-SENTINEL", Login: "LOGIN-SENTINEL"}
	f.Fuzz(func(t *testing.T, data []byte) {
		if bytes.Contains(data, []byte("SENTINEL")) {
			t.Skip("the template text itself may mention the sentinels")
		}
		path := filepath.Join(t.TempDir(), "config.yml")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadUserConfig(path)
		if err != nil {
			return
		}
		for _, c := range cfg.CustomCommands {
			out, err := c.Expand(dev)
			if err != nil {
				continue
			}
			if bytes.Contains([]byte(out), []byte("SENTINEL")) {
				t.Fatalf("Expand(%q) = %q leaks a device value into the shell text", c.Command, out)
			}
		}
	})
}
