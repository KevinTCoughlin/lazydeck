package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// findingsText joins findings as "severity: message" lines for matching.
func findingsText(findings []Finding) string {
	var b strings.Builder
	for _, f := range findings {
		b.WriteString(string(f.Severity) + ": " + f.Message + "\n")
	}
	return b.String()
}

func countSeverity(findings []Finding, sev Severity) int {
	n := 0
	for _, f := range findings {
		if f.Severity == sev {
			n++
		}
	}
	return n
}

func TestCheckDevices(t *testing.T) {
	tests := []struct {
		name string
		toml string
		want []string // substrings of "severity: message" lines
		errs int
		warn int
	}{
		{
			name: "clean",
			toml: "refresh_interval_seconds = 30\nwebhooks = [\"https://hooks.slack.com/services/A/B/C\", \"http://127.0.0.1:8080/irc\"]\n\n[[device]]\nname = \"deck\"\nmachine = \"steamdeck.local\"\nlogin = \"deck\"\n",
		},
		{
			name: "starter file",
			toml: "# only comments\n# [[device]]\n",
		},
		{
			name: "syntax error",
			toml: "[[device]]\nname = \"deck\nmachine = \"x\"\n",
			want: []string{"error: does not parse: "},
			errs: 1,
		},
		{
			name: "typo in device key",
			toml: "[[device]]\nname = \"deck\"\nmachine = \"x\"\nlogn = \"deck\"\n",
			want: []string{`warning: unknown key "device.logn" is ignored (did you mean "login"?)`},
			warn: 1,
		},
		{
			name: "typo in root key",
			toml: "refresh_interval_second = 30\nwebhook = [\"https://x.test/h\"]\n",
			want: []string{
				`unknown key "refresh_interval_second" is ignored (did you mean "refresh_interval_seconds"?)`,
				`unknown key "webhook" is ignored (did you mean "webhooks"?)`,
			},
			warn: 2,
		},
		{
			name: "unrelated unknown key gets no suggestion",
			toml: "[extras]\ncolour = \"blue\"\n",
			want: []string{`unknown key "extras" is ignored` + "\n"},
			warn: 1,
		},
		{
			name: "incomplete and duplicate devices",
			toml: "[[device]]\nname = \"deck\"\nmachine = \"a\"\n[[device]]\nname = \"deck\"\nmachine = \"b\"\n[[device]]\nmachine = \"c\"\n[[device]]\nname = \"m\"\n",
			want: []string{
				`error: device #2 ("deck") has the same name as device #1`,
				"error: device #3 has no name",
				`error: device #4 ("m") has no machine`,
			},
			errs: 3,
		},
		{
			name: "two nameless devices are not duplicates of each other",
			toml: "[[device]]\nmachine = \"a\"\n[[device]]\nmachine = \"b\"\n",
			want: []string{"device #1 has no name", "device #2 has no name"},
			errs: 2,
		},
		{
			name: "bad field values",
			toml: "[[device]]\nname = \"deck \"\nmachine = \"-oProxyCommand=x\"\nlogin = \"de ck\"\n[[device]]\nname = \"b\\u001b[2J\"\nmachine = \"h\"\nlogin = \"-l\"\n",
			want: []string{
				`warning: device #1 ("deck "): name has leading or trailing whitespace`,
				`error: device #1 ("deck "): machine "-oProxyCommand=x" starts with '-'`,
				`error: device #1 ("deck "): login "de ck" is not a plain user name, so the devkit bridge refuses it`,
				`name contains a control character`,
				`error: device #2 ("b\x1b[2J"): login "-l" is not a plain user name`,
			},
			errs: 4,
			warn: 1,
		},
		{
			name: "logins the bridge refuses",
			toml: "[[device]]\nname = \"a\"\nmachine = \"h\"\nlogin = \"deck@x\"\n[[device]]\nname = \"b\"\nmachine = \"h\"\nlogin = \"..\"\n[[device]]\nname = \"c\"\nmachine = \"h\"\nlogin = \"a/b\"\n[[device]]\nname = \"d\"\nmachine = \"h\"\nlogin = \"deck \"\n[[device]]\nname = \"e\"\nmachine = \"h\"\nlogin = \"steam_dev-1\"\n",
			want: []string{`login "deck@x"`, `login ".."`, `login "a/b"`, `login "deck "`},
			errs: 4,
		},
		{
			name: "refresh interval out of range",
			toml: "refresh_interval_seconds = -1\n",
			want: []string{"warning: refresh_interval_seconds = -1 is negative"},
			warn: 1,
		},
		{
			name: "refresh interval capped",
			toml: "refresh_interval_seconds = 9999999999\n",
			want: []string{"is longer than a week; lazydeck uses 604800"},
			warn: 1,
		},
		{
			name: "bad webhooks",
			toml: "webhooks = [\"\", \"ftp://x.test/a\", \"hooks.slack.com/services/x\", \"http://hooks.example.test/T0/secret\", \"https://a.test/h\", \"https://a.test/h\", \"http://localhost:9/x\", \"http://[::1]/x\"]\n",
			want: []string{
				"error: webhooks[0] is not an http(s) URL",
				"error: webhooks[1] is not an http(s) URL",
				"error: webhooks[2] is not an http(s) URL",
				"warning: webhooks[3] (http://hooks.example.test/...) is plain http",
				"warning: webhooks[5] repeats webhooks[4]",
			},
			errs: 3,
			warn: 2,
		},
		{
			name: "bad registry mode",
			toml: "registry_mode = \"replce\"\n",
			want: []string{`error: registry_mode = "replce": want "merge" or "replace"`},
			errs: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, findings := CheckDevices([]byte(tt.toml))
			got := findingsText(findings)
			for _, w := range tt.want {
				if !strings.Contains(got, w) {
					t.Errorf("missing %q in findings:\n%s", w, got)
				}
			}
			if e, w := countSeverity(findings, SeverityError), countSeverity(findings, SeverityWarning); e != tt.errs || w != tt.warn {
				t.Errorf("got %d errors, %d warnings; want %d, %d:\n%s", e, w, tt.errs, tt.warn, got)
			}
		})
	}
}

// A webhook URL's path is its credential: findings must never print it.
func TestCheckDevicesNeverPrintsWebhookSecrets(t *testing.T) {
	toml := "webhooks = [\"http://hooks.example.test/T0/s3cr3t-token\", \"https://x.test/s3cr3t-dup\", \"https://x.test/s3cr3t-dup\", \"gopher://x.test/s3cr3t-scheme\"]\n"
	_, findings := CheckDevices([]byte(toml))
	if len(findings) != 3 {
		t.Fatalf("want 3 findings, got:\n%s", findingsText(findings))
	}
	if got := findingsText(findings); strings.Contains(got, "s3cr3t") {
		t.Fatalf("findings leak a webhook secret:\n%s", got)
	}
}

func TestCheckUserConfig(t *testing.T) {
	reserved := func(k string) bool { return k == "s" || k == "enter" }
	tests := []struct {
		name string
		yaml string
		want []string
		errs int
		warn int
		nilC bool
	}{
		{name: "empty", yaml: ""},
		{name: "starter (comments only)", yaml: "# customCommands:\n#   - key: p\n"},
		{
			name: "clean",
			yaml: "customCommands:\n  - key: p\n    name: ping\n    command: ping -c 3 {{.Machine}}\n  - key: u\n    name: uptime\n    command: ssh {{.Login}}@{{.Machine}} uptime\n",
		},
		{
			name: "syntax error",
			yaml: "customCommands:\n  - key: [p\n",
			want: []string{"error: does not parse, so lazydeck won't start: "},
			errs: 1,
			nilC: true,
		},
		{
			name: "unknown keys",
			yaml: "customCommand:\n  - key: p\ncustomCommands:\n  - key: q\n    comand: echo\n    command: echo {{.Name}}\n",
			want: []string{
				`warning: line 1: unknown key "customCommand" is ignored`,
				`warning: line 5: unknown key "comand" is ignored`,
			},
			warn: 2,
		},
		{
			name: "commands that never run",
			yaml: "customCommands:\n  - name: nokey\n    command: echo\n  - key: s\n    name: shadow\n    command: echo\n  - key: p\n    name: first\n    command: echo 1\n  - key: p\n    name: second\n    command: echo 2\n  - key: x2\n    command: \"   \"\n",
			want: []string{
				`warning: custom command #1 ("nokey") has no key`,
				`warning: custom command #2 ("shadow"): "s" is a built-in key`,
				`warning: custom command #4 ("second"): key "p" is already bound by custom command #3`,
				`warning: custom command #5 has no command`,
			},
			warn: 4,
		},
		{
			name: "broken templates",
			yaml: "customCommands:\n  - key: p\n    command: ping {{.Host}}\n  - key: q\n    command: echo {{.Name\n",
			want: []string{
				"error: custom command #1: unknown placeholder {{.Host}}; only {{.Name}}, {{.Machine}} and {{.Login}} exist",
				`error: custom command #2: parsing custom command "q" template`,
			},
			errs: 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, findings := CheckUserConfig([]byte(tt.yaml), reserved)
			if (cfg == nil) != tt.nilC {
				t.Errorf("config nil = %v, want %v", cfg == nil, tt.nilC)
			}
			got := findingsText(findings)
			for _, w := range tt.want {
				if !strings.Contains(got, w) {
					t.Errorf("missing %q in findings:\n%s", w, got)
				}
			}
			if e, w := countSeverity(findings, SeverityError), countSeverity(findings, SeverityWarning); e != tt.errs || w != tt.warn {
				t.Errorf("got %d errors, %d warnings; want %d, %d:\n%s", e, w, tt.errs, tt.warn, got)
			}
		})
	}
}

// snapshotDir returns every path under dir with its contents, to show that
// Check wrote nothing.
func snapshotDir(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			out[p] = "<dir>"
			return nil
		}
		b, err := os.ReadFile(p)
		out[p] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func isolateConfigEnv(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv(EnvRegistry, "")
	t.Setenv(EnvRegistryMode, "")
	return root
}

func TestCheckMissingFilesWritesNothing(t *testing.T) {
	root := isolateConfigEnv(t)
	before := snapshotDir(t, root)

	reports, err := Check(CheckOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if after := snapshotDir(t, root); len(after) != len(before) {
		t.Fatalf("Check created files: before %v, after %v", before, after)
	}
	if len(reports) != 2 {
		t.Fatalf("want devices.toml and config.yml reports, got %+v", reports)
	}
	wantDevices := filepath.Join(root, "config", "lazydeck", "devices.toml")
	if reports[0].Path != wantDevices || reports[0].Label != "devices.toml" {
		t.Errorf("devices report = %+v, want path %s", reports[0], wantDevices)
	}
	if got := findingsText(reports[0].Findings); !strings.Contains(got, "warning: not found; lazydeck writes a documented starter") {
		t.Errorf("missing devices.toml not reported:\n%s", got)
	}
	if reports[1].Summary != "not present (optional)" || len(reports[1].Findings) != 0 {
		t.Errorf("missing config.yml should be fine, got %+v", reports[1])
	}
}

func TestCheckStarterFilesAreClean(t *testing.T) {
	isolateConfigEnv(t)
	devicesPath, err := DefaultPath()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Load(devicesPath); err != nil {
		t.Fatal(err)
	}
	userPath, err := UserConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LoadUserConfig(userPath); err != nil {
		t.Fatal(err)
	}
	reports, err := Check(CheckOptions{ReservedKey: func(string) bool { return false }})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range reports {
		if len(r.Findings) > 0 {
			t.Errorf("%s starter file has findings:\n%s", r.Label, findingsText(r.Findings))
		}
	}
	if reports[0].Summary != "0 devices" || reports[1].Summary != "0 custom commands" {
		t.Errorf("summaries = %q, %q", reports[0].Summary, reports[1].Summary)
	}
}

func TestCheckSharedRegistry(t *testing.T) {
	root := isolateConfigEnv(t)
	dir := filepath.Join(root, "work")
	local := filepath.Join(dir, "devices.toml")
	shared := filepath.Join(dir, "team", "devices.toml")
	writeFile(t, shared, "[[device]]\nname = \"lab-1\"\nmachine = \"10.0.0.1\"\n[[device]]\nname = \"lab-2\"\nmachine = \"10.0.0.2\"\n")
	user := filepath.Join(dir, "config.yml")

	t.Run("merge with an override", func(t *testing.T) {
		writeFile(t, local, "registry = \"team/devices.toml\"\n[[device]]\nname = \"lab-1\"\nmachine = \"127.0.0.1\"\n")
		reports, err := Check(CheckOptions{DevicesPath: local, UserConfigPath: user})
		if err != nil {
			t.Fatal(err)
		}
		if len(reports) != 3 || reports[1].Label != "shared registry" {
			t.Fatalf("want a registry report, got %+v", reports)
		}
		if reports[1].Path != shared || reports[1].Summary != "2 shared devices, merge mode, 1 overridden by devices.toml" || len(reports[1].Findings) != 0 {
			t.Errorf("registry report = %+v", reports[1])
		}
	})

	t.Run("replace ignores local devices", func(t *testing.T) {
		writeFile(t, local, "registry = \"team/devices.toml\"\nregistry_mode = \"replace\"\n[[device]]\nname = \"mine\"\nmachine = \"127.0.0.1\"\n")
		reports, err := Check(CheckOptions{DevicesPath: local, UserConfigPath: user})
		if err != nil {
			t.Fatal(err)
		}
		if got := findingsText(reports[1].Findings); !strings.Contains(got, "warning: 1 device in devices.toml ignored: replace mode") {
			t.Errorf("replace mode not reported:\n%s", got)
		}
	})

	t.Run("missing registry", func(t *testing.T) {
		writeFile(t, local, "registry = \"team/nope.toml\"\n")
		reports, err := Check(CheckOptions{DevicesPath: local, UserConfigPath: user})
		if err != nil {
			t.Fatal(err)
		}
		if got := findingsText(reports[1].Findings); !strings.Contains(got, "error: shared registry") || !strings.Contains(got, "does not exist") {
			t.Errorf("missing registry not reported:\n%s", got)
		}
	})

	t.Run("registry with extra keys", func(t *testing.T) {
		bad := filepath.Join(dir, "bad.toml")
		writeFile(t, bad, "webhooks = [\"https://x.test/h\"]\n[[device]]\nname = \"a\"\nmachine = \"b\"\n")
		writeFile(t, local, "")
		reports, err := Check(CheckOptions{DevicesPath: local, UserConfigPath: user, Registry: bad})
		if err != nil {
			t.Fatal(err)
		}
		if got := findingsText(reports[1].Findings); !strings.Contains(got, "unsupported key(s) webhooks") {
			t.Errorf("registry keys not reported:\n%s", got)
		}
	})

	t.Run("env registry and mode", func(t *testing.T) {
		writeFile(t, local, "registry_mode = \"bogus\"\n")
		t.Setenv(EnvRegistry, shared)
		t.Setenv(EnvRegistryMode, "sideways")
		reports, err := Check(CheckOptions{DevicesPath: local, UserConfigPath: user})
		if err != nil {
			t.Fatal(err)
		}
		all := findingsText(reports[0].Findings) + findingsText(reports[1].Findings)
		if strings.Count(all, "bogus") != 1 || !strings.Contains(all, `LAZYDECK_REGISTRY_MODE = "sideways"`) {
			t.Errorf("want the file's bad mode once and the env's bad mode, got:\n%s", all)
		}
	})

	t.Run("registry_mode without a registry", func(t *testing.T) {
		writeFile(t, local, "registry_mode = \"replace\"\n")
		reports, err := Check(CheckOptions{DevicesPath: local, UserConfigPath: user})
		if err != nil {
			t.Fatal(err)
		}
		if len(reports) != 2 {
			t.Fatalf("no registry report expected, got %+v", reports)
		}
		if got := findingsText(reports[0].Findings); !strings.Contains(got, `warning: registry_mode = "replace" has no effect`) {
			t.Errorf("unused registry_mode not reported:\n%s", got)
		}
	})

	t.Run("unparseable devices.toml skips the registry", func(t *testing.T) {
		writeFile(t, local, "registry = [\n")
		reports, err := Check(CheckOptions{DevicesPath: local, UserConfigPath: user})
		if err != nil {
			t.Fatal(err)
		}
		if len(reports) != 2 || countSeverity(reports[0].Findings, SeverityError) != 1 {
			t.Errorf("want one parse error and no registry report, got %+v", reports)
		}
	})
}

func TestCheckNamedFileMustExist(t *testing.T) {
	root := isolateConfigEnv(t)
	reports, err := Check(CheckOptions{
		DevicesPath:    filepath.Join(root, "nope.toml"),
		UserConfigPath: filepath.Join(root, "nope.yml"),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range reports {
		if countSeverity(r.Findings, SeverityError) != 1 || !strings.Contains(findingsText(r.Findings), "no such file") {
			t.Errorf("%s: a missing named file should be an error, got %+v", r.Label, r)
		}
	}
}

func TestCheckUnreadableAndOversizeFiles(t *testing.T) {
	root := isolateConfigEnv(t)
	dir := filepath.Join(root, "work")
	asDir := filepath.Join(dir, "devices.toml")
	if err := os.MkdirAll(asDir, 0o755); err != nil {
		t.Fatal(err)
	}
	big := filepath.Join(dir, "config.yml")
	writeFile(t, big, strings.Repeat("#", maxCheckFileSize+1))
	reports, err := Check(CheckOptions{DevicesPath: asDir, UserConfigPath: big})
	if err != nil {
		t.Fatal(err)
	}
	if len(reports) != 2 {
		t.Fatalf("got %+v", reports)
	}
	if countSeverity(reports[0].Findings, SeverityError) != 1 {
		t.Errorf("a directory as devices.toml should be an error: %+v", reports[0])
	}
	if got := findingsText(reports[1].Findings); !strings.Contains(got, "larger than 4 MiB") {
		t.Errorf("oversize config.yml not reported:\n%s", got)
	}
}

func TestEditDistanceAndSuggest(t *testing.T) {
	for _, tt := range []struct {
		a, b string
		want int
	}{{"", "", 0}, {"login", "logn", 1}, {"machine", "machien", 2}, {"name", "", 4}, {"é", "e", 1}} {
		if got := editDistance(tt.a, tt.b); got != tt.want {
			t.Errorf("editDistance(%q, %q) = %d, want %d", tt.a, tt.b, got, tt.want)
		}
	}
	if got := suggest("device.Login", knownDeviceKeys); got != ` (did you mean "login"?)` {
		t.Errorf("case-only typo: %q", got)
	}
	if got := suggest(strings.Repeat("x", 100), knownRootKeys); got != "" {
		t.Errorf("long key: %q", got)
	}
}

func TestCheckDeviceRoute(t *testing.T) {
	const devices = `[[device]]
name = "/"
machine = "deck.local"
[[device]]
name = "team//deck"
machine = "other.local"
`
	_, local := CheckDevices([]byte(devices))
	path := filepath.Join(t.TempDir(), "registry.toml")
	writeFile(t, path, devices)
	t.Setenv(EnvRegistryMode, "")
	shared, ok := checkRegistry("", &Config{}, path)
	if !ok {
		t.Fatal("missing registry")
	}
	for _, findings := range [][]Finding{local, shared.Findings} {
		if len(findings) != 1 || !strings.Contains(findingsText(findings), `warning: device "/": the API cannot route`) {
			t.Errorf("unexpected findings: %+v", findings)
		}
	}
}

func TestCheckSharedRegistryValidatesDeviceFields(t *testing.T) {
	root := isolateConfigEnv(t)
	dir := filepath.Join(root, "work")
	local := filepath.Join(dir, "devices.toml")
	shared := filepath.Join(dir, "team", "devices.toml")
	user := filepath.Join(dir, "config.yml")

	writeFile(t, local, "registry = \"team/devices.toml\"\n")
	writeFile(t, shared, `[[device]]
name = "deck "
machine = "-oProxyCommand=x"
login = "de ck"

[[device]]
name = "b\u001b[2J"
machine = "10.0.0.2 "
login = "-l"
`)

	reports, err := Check(CheckOptions{DevicesPath: local, UserConfigPath: user})
	if err != nil {
		t.Fatal(err)
	}
	if len(reports) != 3 || reports[1].Label != "shared registry" {
		t.Fatalf("want a shared registry report, got %+v", reports)
	}
	findings := reports[1].Findings
	got := findingsText(findings)
	for _, want := range []string{
		`warning: device #1 ("deck "): name has leading or trailing whitespace`,
		`error: device #1 ("deck "): machine "-oProxyCommand=x" starts with '-'`,
		`error: device #1 ("deck "): login "de ck" is not a plain user name, so the devkit bridge refuses it`,
		`error: device #2 ("b\x1b[2J"): name contains a control character`,
		`warning: device #2 ("b\x1b[2J"): machine has leading or trailing whitespace`,
		`error: device #2 ("b\x1b[2J"): login "-l" is not a plain user name, so the devkit bridge refuses it`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in shared registry findings:\n%s", want, got)
		}
	}
	if e, w := countSeverity(findings, SeverityError), countSeverity(findings, SeverityWarning); e != 4 || w != 2 {
		t.Errorf("got %d errors, %d warnings; want 4, 2:\n%s", e, w, got)
	}
}
