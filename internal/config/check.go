package config

// `lazydeck config check`: validate devices.toml, the shared registry and
// config.yml without starting the TUI or serve, and without touching a
// device.
//
// Loading is deliberately lenient: an unknown key (a typo such as `logn`),
// a custom command bound to a built-in key, or a negative refresh interval
// is silently ignored, so a mistake shows up only as lazydeck not doing
// what the file says. Check reports those, plus the problems that do stop
// lazydeck (TOML/YAML syntax, duplicate device names, which `serve`
// refuses), with the file and device they're in.
//
// Check never writes anything: unlike Load, it doesn't create a starter
// file, the config directory, or migrate a legacy file.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/BurntSushi/toml"
	"gopkg.in/yaml.v3"
)

// Severity says how bad a Finding is.
type Severity string

const (
	// SeverityError is a problem that stops lazydeck from starting, or a
	// setting that can never work.
	SeverityError Severity = "error"
	// SeverityWarning is a setting lazydeck ignores or adjusts.
	SeverityWarning Severity = "warning"
)

// Finding is one problem in a config file.
type Finding struct {
	Severity Severity
	Message  string
}

// FileReport is the result of checking one file.
type FileReport struct {
	Label    string // "devices.toml", "shared registry" or "config.yml"
	Path     string
	Summary  string // what the file holds, e.g. "3 devices"; empty if unreadable
	Findings []Finding
}

// CheckOptions selects what Check reads. Empty paths mean the default
// locations Load and LoadUserConfig use.
type CheckOptions struct {
	DevicesPath    string
	UserConfigPath string
	// Registry overrides LAZYDECK_REGISTRY and devices.toml's registry,
	// like LoadOptions.Registry (`serve --registry`).
	Registry string
	// ReservedKey reports whether a key is one of the TUI's built-in
	// keys, which a custom command can't rebind. Nil means none are.
	ReservedKey func(key string) bool
}

// Check validates the local devices.toml, the shared registry it (or the
// environment) points at, and config.yml.
func Check(opts CheckOptions) ([]FileReport, error) {
	// Only the default locations have a legacy copy to fall back on, and a
	// file named on the command line must exist.
	defaultDevices, defaultUser := opts.DevicesPath == "", opts.UserConfigPath == ""
	if defaultDevices || defaultUser {
		dir, err := configDir()
		if err != nil {
			return nil, err
		}
		if opts.DevicesPath == "" {
			opts.DevicesPath = filepath.Join(dir, "devices.toml")
		}
		if opts.UserConfigPath == "" {
			opts.UserConfigPath = filepath.Join(dir, "config.yml")
		}
	}

	devices := FileReport{Label: "devices.toml", Path: opts.DevicesPath}
	cfg := &Config{}
	data, note, err := readForCheck(opts.DevicesPath, "devices.toml", defaultDevices)
	switch {
	case err != nil:
		devices.Findings = append(devices.Findings, Finding{SeverityError, err.Error()})
		cfg = nil
	case data == nil:
		devices.Findings = append(devices.Findings, Finding{SeverityWarning, note})
	default:
		if note != "" {
			devices.Findings = append(devices.Findings, Finding{SeverityWarning, note})
		}
		var findings []Finding
		cfg, findings = CheckDevices(data)
		devices.Findings = append(devices.Findings, findings...)
		if cfg != nil {
			devices.Summary = plural(len(cfg.Devices), "device")
		}
	}
	var registry *FileReport
	if cfg != nil {
		if r, ok := checkRegistry(opts.DevicesPath, cfg, opts.Registry); ok {
			registry = &r
		} else if cfg.RegistryMode == RegistryMerge || cfg.RegistryMode == RegistryReplace {
			devices.Findings = append(devices.Findings, Finding{SeverityWarning,
				fmt.Sprintf("registry_mode = %q has no effect: no shared registry is configured", cfg.RegistryMode)})
		}
	}
	reports := []FileReport{devices}
	if registry != nil {
		reports = append(reports, *registry)
	}

	user := FileReport{Label: "config.yml", Path: opts.UserConfigPath}
	data, note, err = readForCheck(opts.UserConfigPath, "config.yml", defaultUser)
	switch {
	case err != nil:
		user.Findings = append(user.Findings, Finding{SeverityError, err.Error()})
	case data == nil:
		// config.yml is optional and lazydeck runs fine without it.
		user.Summary = "not present (optional)"
	default:
		if note != "" {
			user.Findings = append(user.Findings, Finding{SeverityWarning, note})
		}
		userCfg, findings := CheckUserConfig(data, opts.ReservedKey)
		user.Findings = append(user.Findings, findings...)
		if userCfg != nil {
			user.Summary = plural(len(userCfg.CustomCommands), "custom command")
		}
	}
	return append(reports, user), nil
}

// maxCheckFileSize bounds how much of a config file Check reads; a real one
// is a few kilobytes.
const maxCheckFileSize = 4 << 20

// readForCheck reads path. A missing default file (isDefault) returns nil
// data and a note, unless the legacy OS-native location still has one,
// which lazydeck moves into place on its next launch: then that file is
// read instead. A missing file named on the command line is an error.
func readForCheck(path, filename string, isDefault bool) (data []byte, note string, err error) {
	data, err = readBounded(path)
	if err == nil {
		return data, "", nil
	}
	if !errors.Is(err, os.ErrNotExist) || !isDefault {
		return nil, "", err
	}
	if legacy := legacyPathFor(path, filename); legacy != "" {
		if data, lerr := readBounded(legacy); lerr == nil {
			return data, fmt.Sprintf("not found here yet; lazydeck moves %s here on its next launch (checked that file)", legacy), nil
		}
	}
	return nil, "not found; lazydeck writes a documented starter file here on its first launch", nil
}

func readBounded(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxCheckFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxCheckFileSize {
		return nil, fmt.Errorf("%s is larger than %d MiB; not a lazydeck config file", path, maxCheckFileSize>>20)
	}
	return data, nil
}

// ServeMux treats even an escaped slash on its own as a subtree marker.
// Embedded slashes are fine when the client escapes the whole identifier.
func checkDeviceRoute(d Device) []Finding {
	if d.Name != "/" {
		return nil
	}
	return []Finding{{SeverityWarning, `device "/": the API cannot route this name, choose another name to use it with lazydeck serve`}}
}

func deviceLabel(i int, d Device) string {
	label := fmt.Sprintf("device #%d", i+1)
	if strings.TrimSpace(d.Name) != "" {
		label += fmt.Sprintf(" (%q)", d.Name)
	}
	return label
}

func checkDeviceFields(label string, d Device) []Finding {
	var findings []Finding
	add := func(sev Severity, format string, args ...any) {
		findings = append(findings, Finding{sev, fmt.Sprintf(format, args...)})
	}
	for _, f := range [...]struct{ field, value string }{{"name", d.Name}, {"machine", d.Machine}} {
		switch {
		case strings.IndexFunc(f.value, unicode.IsControl) >= 0:
			add(SeverityError, "%s: %s contains a control character", label, f.field)
		case strings.TrimSpace(f.value) != "" && strings.TrimSpace(f.value) != f.value:
			add(SeverityWarning, "%s: %s has leading or trailing whitespace", label, f.field)
		}
	}
	if strings.HasPrefix(strings.TrimSpace(d.Machine), "-") {
		add(SeverityError, "%s: machine %q starts with '-'; no host name does", label, d.Machine)
	}
	if d.Login != "" && !plainLogin(d.Login) {
		add(SeverityError, "%s: login %q is not a plain user name, so the devkit bridge refuses it", label, d.Login)
	}
	return findings
}

// checkRegistry reports on the shared registry, if one is configured.
func checkRegistry(devicesPath string, cfg *Config, override string) (FileReport, bool) {
	report := FileReport{Label: "shared registry"}
	// An invalid registry_mode is already reported against devices.toml;
	// don't report it twice. LAZYDECK_REGISTRY_MODE is still checked.
	sel := *cfg
	if sel.RegistryMode != RegistryMerge && sel.RegistryMode != RegistryReplace {
		sel.RegistryMode = ""
	}
	regPath, mode, err := selectRegistry(devicesPath, &sel, LoadOptions{Registry: override})
	if err != nil {
		report.Findings = append(report.Findings, Finding{SeverityError, err.Error()})
		return report, true
	}
	if regPath == "" {
		return report, false
	}
	report.Path = regPath
	shared, err := loadRegistry(regPath)
	if err != nil {
		report.Findings = append(report.Findings, Finding{SeverityError, err.Error()})
		return report, true
	}
	for i, d := range shared {
		report.Findings = append(report.Findings, checkDeviceRoute(d)...)
		report.Findings = append(report.Findings, checkDeviceFields(deviceLabel(i, d), d)...)
	}
	_, state := mergeDevices(shared, cfg.Devices, mode)
	report.Summary = fmt.Sprintf("%s, %s mode", plural(len(shared), "shared device"), mode)
	switch {
	case mode == RegistryMerge && state.overrides > 0:
		report.Summary += fmt.Sprintf(", %d overridden by devices.toml", state.overrides)
	case mode == RegistryReplace && state.localIgnored > 0:
		report.Findings = append(report.Findings, Finding{SeverityWarning, fmt.Sprintf(
			"%s in devices.toml ignored: replace mode uses only the shared registry", plural(state.localIgnored, "device"))})
	}
	return report, true
}

// knownDeviceKeys are the TOML keys Config and Device decode. Anything
// else in devices.toml is ignored by Load.
var (
	knownRootKeys   = []string{"refresh_interval_seconds", "webhooks", "registry", "registry_mode", "device"}
	knownDeviceKeys = []string{"name", "machine", "login"}
)

// CheckDevices validates the contents of a devices.toml. It returns the
// decoded config, or nil if data doesn't parse.
func CheckDevices(data []byte) (*Config, []Finding) {
	var findings []Finding
	add := func(sev Severity, format string, args ...any) {
		findings = append(findings, Finding{sev, fmt.Sprintf(format, args...)})
	}

	var cfg Config
	md, err := toml.Decode(string(data), &cfg)
	if err != nil {
		add(SeverityError, "does not parse: %v", err)
		return nil, findings
	}

	if conflict := caseConflict(md); conflict != "" {
		add(SeverityError, "%s", conflict)
	}

	for _, key := range undecodedKeys(md) {
		known := knownRootKeys
		if strings.HasPrefix(key, "device.") {
			known = knownDeviceKeys
		}
		add(SeverityWarning, "unknown key %q is ignored%s", key, suggest(key, known))
	}

	firstByName := make(map[string]int, len(cfg.Devices))
	for i, d := range cfg.Devices {
		findings = append(findings, checkDeviceRoute(d)...)
		label := deviceLabel(i, d)
		if strings.TrimSpace(d.Name) == "" {
			add(SeverityError, "%s has no name", label)
		}
		if strings.TrimSpace(d.Machine) == "" {
			add(SeverityError, "%s has no machine", label)
		}
		findings = append(findings, checkDeviceFields(label, d)...)
		if first, dup := firstByName[d.Name]; dup && strings.TrimSpace(d.Name) != "" {
			add(SeverityError, "%s has the same name as device #%d; lazydeck serve refuses to start with duplicate names", label, first+1)
		} else if !dup {
			firstByName[d.Name] = i
		}
	}

	switch r := cfg.RefreshIntervalSeconds; {
	case r < 0:
		add(SeverityWarning, "refresh_interval_seconds = %d is negative, so background refresh is off", r)
	case r > MaxRefreshIntervalSeconds:
		add(SeverityWarning, "refresh_interval_seconds = %d is longer than a week; lazydeck uses %d", r, MaxRefreshIntervalSeconds)
	}

	seenHook := make(map[string]int, len(cfg.Webhooks))
	for i, raw := range cfg.Webhooks {
		findings = append(findings, checkWebhook(i, raw)...)
		if first, dup := seenHook[raw]; dup {
			add(SeverityWarning, "webhooks[%d] repeats webhooks[%d], so every message is posted twice", i, first)
		} else {
			seenHook[raw] = i
		}
	}

	if m := cfg.RegistryMode; m != "" && m != RegistryMerge && m != RegistryReplace {
		add(SeverityError, "registry_mode = %q: want %q or %q", m, RegistryMerge, RegistryReplace)
	}
	return &cfg, findings
}

// plainLogin mirrors the vendored devkit_client's check_login, which
// refuses any other login before it reaches ssh or rsync: no leading '-',
// not "." or "..", and no whitespace, control characters, '@', ':' or '/'.
func plainLogin(login string) bool {
	if login == "" || login == "." || login == ".." || strings.HasPrefix(login, "-") {
		return false
	}
	return !strings.ContainsFunc(login, func(r rune) bool {
		return unicode.IsSpace(r) || r < 0x20 || r == 0x7f || r == '@' || r == ':' || r == '/'
	})
}

// checkWebhook validates webhooks[i]. A webhook URL is a credential (its
// path holds the token), so findings name only its scheme and host.
func checkWebhook(i int, raw string) []Finding {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return []Finding{{SeverityError, fmt.Sprintf("webhooks[%d] is not an http(s) URL, so it can never be posted to", i)}}
	}
	if u.Scheme == "http" && !isLoopbackHost(u.Hostname()) {
		return []Finding{{SeverityWarning, fmt.Sprintf(
			"webhooks[%d] (http://%s/...) is plain http: the URL is a secret and is sent unencrypted", i, u.Host)}}
	}
	return nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func undecodedKeys(md toml.MetaData) []string {
	undecoded := md.Undecoded()
	keys := make([]string, 0, len(undecoded))
	seen := make(map[string]bool, len(undecoded))
	for _, k := range undecoded {
		s := k.String()
		if !seen[s] {
			seen[s] = true
			keys = append(keys, s)
		}
	}
	sort.Strings(keys)
	// An unknown table's own keys are unknown too; name only the table.
	out := keys[:0]
	for _, k := range keys {
		if !hasUndecodedParent(k, seen) {
			out = append(out, k)
		}
	}
	return out
}

func hasUndecodedParent(key string, undecoded map[string]bool) bool {
	for i := strings.LastIndex(key, "."); i > 0; i = strings.LastIndex(key[:i], ".") {
		if undecoded[key[:i]] {
			return true
		}
	}
	return false
}

// suggest returns ` (did you mean "x"?)` for the known key closest to the
// last component of key, if one is within two edits.
func suggest(key string, known []string) string {
	last := key[strings.LastIndex(key, ".")+1:]
	best, bestDist := "", 3
	for _, k := range known {
		if d := editDistance(strings.ToLower(last), k); d < bestDist {
			best, bestDist = k, d
		}
	}
	if best == "" || best == last {
		return ""
	}
	return fmt.Sprintf(" (did you mean %q?)", best)
}

// editDistance is the Levenshtein distance between a and b, by rune. Keys
// are short; anything long can't be a typo of one, so it gives up early.
func editDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	if len(ra) > 64 || len(rb) > 64 {
		return len(ra) + len(rb)
	}
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}

var (
	yamlUnknownField     = regexp.MustCompile(`^line (\d+): field (.*) not found in type \S+$`)
	templateUnknownField = regexp.MustCompile(`can't evaluate field (\w+) in type`)
)

// CheckUserConfig validates the contents of a config.yml. reserved reports
// the TUI's built-in keys (nil: none). It returns the decoded config, or
// nil if data doesn't parse.
func CheckUserConfig(data []byte, reserved func(string) bool) (*UserConfig, []Finding) {
	var findings []Finding
	add := func(sev Severity, format string, args ...any) {
		findings = append(findings, Finding{sev, fmt.Sprintf(format, args...)})
	}

	var cfg UserConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		add(SeverityError, "does not parse, so lazydeck won't start: %v", err)
		return nil, findings
	}

	// A second, strict decode finds keys the lenient one ignored.
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var strict UserConfig
	var typeErr *yaml.TypeError
	if err := dec.Decode(&strict); errors.As(err, &typeErr) {
		for _, msg := range typeErr.Errors {
			if m := yamlUnknownField.FindStringSubmatch(msg); m != nil {
				add(SeverityWarning, "line %s: unknown key %q is ignored", m[1], m[2])
			}
		}
	}

	firstByKey := make(map[string]int, len(cfg.CustomCommands))
	for i, c := range cfg.CustomCommands {
		label := fmt.Sprintf("custom command #%d", i+1)
		if c.Name != "" {
			label += fmt.Sprintf(" (%q)", c.Name)
		}
		switch first, dup := firstByKey[c.Key]; {
		case c.Key == "":
			add(SeverityWarning, "%s has no key, so it is never bound", label)
		case reserved != nil && reserved(c.Key):
			add(SeverityWarning, "%s: %q is a built-in key, so this command never runs", label, c.Key)
		case dup:
			add(SeverityWarning, "%s: key %q is already bound by custom command #%d, so this one never runs", label, c.Key, first+1)
		default:
			firstByKey[c.Key] = i
		}
		if strings.TrimSpace(c.Command) == "" {
			add(SeverityWarning, "%s has no command", label)
			continue
		}
		if _, err := c.Expand(Device{}); err != nil {
			if m := templateUnknownField.FindStringSubmatch(err.Error()); m != nil {
				add(SeverityError, "%s: unknown placeholder {{.%s}}; only {{.Name}}, {{.Machine}} and {{.Login}} exist", label, m[1])
			} else {
				add(SeverityError, "%s: %v", label, err)
			}
		}
	}
	return &cfg, findings
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}
