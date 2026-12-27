package config

import (
	"net/http"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"gopkg.in/yaml.v3"
)

// FuzzCheckDevices runs CheckDevices on arbitrary devices.toml contents.
// It must not panic; it reports a parse error exactly when Load's decoder
// rejects the file; and a file it passes without errors has what lazydeck
// serve needs: every device named, with a machine, and no name twice.
func FuzzCheckDevices(f *testing.F) {
	f.Add([]byte(""))
	f.Add([]byte("[[device]]\nname = \"deck\"\nmachine = \"steamdeck.local\"\nlogin = \"deck\"\n"))
	f.Add([]byte("[[device]]\nname = \"a\"\nmachine = \"x\"\n[[device]]\nname = \"a\"\nmachine = \"y\"\n"))
	f.Add([]byte("refresh_interval_seconds = -3\nwebhooks = [\"http://h.test/t\", \"::\", \"https://a.test/x\", \"https://a.test/x\"]\nregistry_mode = \"x\"\n"))
	f.Add([]byte("[[device]]\nname = \" \\u0000\"\nmachine = \"-o\"\nlogn = \"d e\"\n[extra.deep]\nk = 1\n"))
	f.Add([]byte("x = \"\"\"\nopen"))
	f.Add([]byte("[[device]]\nname = \"deck\"\nMachine = \"10.0.0.1\"\nmachine = \"10.0.0.2\"\n"))
	f.Add([]byte("[[device]]\nname = \"a\"\nmachine = \"x\"\n[[Device]]\nname = \"b\"\nmachine = \"y\"\n"))
	f.Add([]byte("webhooks = [\" https://example.test/h\", \"https://example.test/h\\n\", \"https://:8080/h\"]\n"))

	f.Fuzz(func(t *testing.T, data []byte) {
		cfg, findings := CheckDevices(data)
		var want Config
		_, decodeErr := toml.Decode(string(data), &want)
		if (decodeErr != nil) != (cfg == nil) {
			t.Fatalf("decode error %v, but CheckDevices config nil = %v", decodeErr, cfg == nil)
		}
		for _, f := range findings {
			if f.Severity != SeverityError && f.Severity != SeverityWarning {
				t.Fatalf("bad severity %q", f.Severity)
			}
			if f.Message == "" {
				t.Fatal("empty finding")
			}
		}
		if cfg == nil || countSeverity(findings, SeverityError) > 0 {
			return
		}
		// A file with no errors reads the same every time. (Two keys of a
		// table differing only by case used to set one field in map order.)
		for range 4 {
			again, _ := CheckDevices(data)
			if len(again.Devices) != len(cfg.Devices) {
				t.Fatalf("no errors, but %d devices on one read and %d on another", len(cfg.Devices), len(again.Devices))
			}
			for i := range cfg.Devices {
				if again.Devices[i] != cfg.Devices[i] {
					t.Fatalf("no errors, but device %d reads as %+v and as %+v", i, cfg.Devices[i], again.Devices[i])
				}
			}
		}
		seen := map[string]bool{}
		for _, d := range cfg.Devices {
			if strings.TrimSpace(d.Name) == "" || strings.TrimSpace(d.Machine) == "" {
				t.Fatalf("no errors, but device %+v is incomplete", d)
			}
			if seen[d.Name] {
				t.Fatalf("no errors, but %q is a duplicate name", d.Name)
			}
			seen[d.Name] = true
		}
		for i, raw := range cfg.Webhooks {
			if checkWebhook(i, raw) != nil && countSeverity(checkWebhook(i, raw), SeverityError) > 0 {
				t.Fatalf("no errors, but webhook %d is invalid", i)
			}
			req, reqErr := http.NewRequest(http.MethodPost, raw, nil)
			if reqErr != nil || req.URL.Hostname() == "" {
				t.Fatalf("no errors, but webhook %d (%q) cannot build a valid HTTP request: %v", i, raw, reqErr)
			}
		}
	})
}

// FuzzCheckUserConfig runs CheckUserConfig on arbitrary config.yml
// contents. It must not panic; it reports a parse error exactly when
// LoadUserConfig's decoder rejects the file; and every bound command in a
// file it passes without errors expands.
func FuzzCheckUserConfig(f *testing.F) {
	f.Add([]byte(""))
	f.Add([]byte("customCommands:\n  - key: p\n    name: ping\n    command: ping {{.Machine}}\n"))
	f.Add([]byte("customCommands:\n  - key: s\n    command: \"{{.Host}}\"\n  - key: p\n    command: \"{{\"\n"))
	f.Add([]byte("customCommand: [\n"))
	f.Add([]byte("customCommands:\n  - key: p\n    comand: x\n    extra: {a: 1}\n"))

	reserved := func(k string) bool { return k == "s" }
	f.Fuzz(func(t *testing.T, data []byte) {
		cfg, findings := CheckUserConfig(data, reserved)
		var want UserConfig
		decodeErr := yaml.Unmarshal(data, &want)
		if (decodeErr != nil) != (cfg == nil) {
			t.Fatalf("decode error %v, but CheckUserConfig config nil = %v", decodeErr, cfg == nil)
		}
		if cfg == nil || countSeverity(findings, SeverityError) > 0 {
			return
		}
		for _, c := range cfg.CustomCommands {
			if strings.TrimSpace(c.Command) == "" {
				continue
			}
			if _, err := c.Expand(Device{}); err != nil {
				t.Fatalf("no errors, but %+v does not expand: %v", c, err)
			}
		}
	})
}
