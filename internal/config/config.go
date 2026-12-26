// Package config loads the list of devkit targets (Steam Machines, Steam
// Decks, etc.) that lazydeck manages, from a TOML file the user maintains.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"text/template"
	"unicode"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
	"gopkg.in/yaml.v3"
)

// Device is one paired (or pairable) devkit target.
type Device struct {
	Name    string `toml:"name"`    // display name, e.g. "steam-machine-livingroom"
	Machine string `toml:"machine"` // hostname / IP / mDNS service name passed to the client
	Login   string `toml:"login"`   // optional remote username override

	// Origin records where this entry came from once a shared registry
	// is merged in (see LoadWithOptions). It is never written to TOML.
	Origin Origin `toml:"-"`
}

type Config struct {
	Devices []Device `toml:"device"`

	// RefreshIntervalSeconds, when > 0, enables periodic background
	// refresh of every device's status on that interval. 0 (the
	// default) disables auto-refresh; status is only refreshed on
	// startup and on the manual 's' keybinding.
	RefreshIntervalSeconds int `toml:"refresh_interval_seconds"`

	// Webhooks are incoming-webhook URLs notified when a deploy or
	// logs-sync job finishes (success or failure). Discord and Slack
	// webhook URLs are detected and formatted natively; any other URL
	// gets a generic JSON body, for a custom bridge (e.g. IRC).
	Webhooks []string `toml:"webhooks"`

	// Registry is the path of a shared, read-only device registry (issue
	// #48), e.g. a file on a network share or in a team's git checkout.
	// Relative paths resolve against this file's directory. The
	// LAZYDECK_REGISTRY environment variable, and `serve --registry`,
	// override it. See registry.go.
	Registry string `toml:"registry,omitempty"`

	// RegistryMode is "merge" (the default: shared devices plus local
	// ones, a local entry overriding a shared one of the same name) or
	// "replace" (shared devices only; local [[device]] entries are
	// ignored). LAZYDECK_REGISTRY_MODE overrides it.
	RegistryMode string `toml:"registry_mode,omitempty"`

	// shared is set when a shared registry was merged into Devices. It
	// keeps the local-only device list so Save never copies shared
	// entries into the local file.
	shared *sharedState
}

// MaxRefreshIntervalSeconds caps refresh_interval_seconds at a week: the
// TUI clamps a longer interval to this.
const MaxRefreshIntervalSeconds = 7 * 24 * 60 * 60

// DefaultPath returns ~/.config/lazydeck/devices.toml (honoring
// $XDG_CONFIG_HOME), creating the parent directory if needed and migrating
// any pre-existing config from the OS-native directory Go's
// os.UserConfigDir() resolves to (see resolvePath).
func DefaultPath() (string, error) {
	return resolvePath("devices.toml")
}

// Load reads the config at path, creating a starter file with inline
// documentation if it does not exist yet.
//
// If a shared registry is configured (see LoadWithOptions), it is merged
// in; Load is LoadWithOptions with no command-line override.
func Load(path string) (*Config, error) {
	return LoadWithOptions(path, LoadOptions{})
}

// loadLocal reads only the local devices.toml at path.
func loadLocal(path string) (*Config, error) {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if err := writeStarter(path); err != nil {
			return nil, err
		}
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	var cfg Config
	if _, err := toml.Decode(string(data), &cfg); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	if conflict := caseConflict(string(data)); conflict != "" {
		return nil, fmt.Errorf("parsing %s: %s", path, conflict)
	}
	return &cfg, nil
}

// caseConflict reports two keys of one table that fold to the same key under
// strings.EqualFold, such as `machine` and `Machine` in a [[device]] or
// `webhooks` and `"webhook\u017f"`, or "" if there are none.
//
// The TOML decoder matches keys to fields with strings.EqualFold, so both
// spellings fill the same field, in map order: which machine such a device
// gets changed from one load to the next, and a deploy could go to either.
// Likewise [[device]] and [[Device]] each replaced the other's whole list.
// Walking the decoded table tree scopes checks to each table independently,
// including elements of inline-table arrays.
func caseConflict(data string) string {
	var raw any
	if _, err := toml.Decode(data, &raw); err != nil {
		return ""
	}
	return caseConflictInValue(raw, nil)
}

func caseConflictInValue(v any, prefix toml.Key) string {
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		seen := make(map[string]string, len(keys))
		for _, k := range keys {
			folded := foldKey(k)
			if prev, dup := seen[folded]; dup {
				prevKey := append(slices.Clone(prefix), prev).String()
				curKey := append(slices.Clone(prefix), k).String()
				return fmt.Sprintf("keys %q and %q differ only by case, so they set the same value and which one wins is not defined; keep one", prevKey, curKey)
			}
			seen[folded] = k
		}
		for _, k := range keys {
			if conflict := caseConflictInValue(x[k], append(slices.Clone(prefix), k)); conflict != "" {
				return conflict
			}
		}
	case []map[string]any:
		for _, elem := range x {
			if conflict := caseConflictInValue(elem, prefix); conflict != "" {
				return conflict
			}
		}
	case []any:
		for _, elem := range x {
			if conflict := caseConflictInValue(elem, prefix); conflict != "" {
				return conflict
			}
		}
	}
	return ""
}

// foldKey maps each rune of s to the smallest rune in its unicode.SimpleFold
// equivalence class, so foldKey(a) == foldKey(b) iff strings.EqualFold(a, b).
func foldKey(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		best := r
		for cur := unicode.SimpleFold(r); cur != r; cur = unicode.SimpleFold(cur) {
			if cur < best {
				best = cur
			}
		}
		b.WriteRune(best)
	}
	return b.String()
}

// Save writes cfg to path as TOML, overwriting any existing contents. The
// write is atomic and durable: it encodes to a temporary file in the same
// directory, fsyncs it, then renames it over path, so a crash or a
// concurrent reader never observes a truncated or partially written config.
// Because it re-encodes the whole file, it drops comments: AddDevice only
// uses it for a file that doesn't exist yet and appends to one that does.
//
// When cfg has a shared registry merged in, only the local devices are
// written: lazydeck never copies shared entries into devices.toml, and never
// writes to the shared registry itself.
func Save(path string, cfg *Config) error {
	out := cfg
	if cfg.shared != nil {
		local := *cfg
		local.Devices = cfg.shared.local
		local.shared = nil
		out = &local
	}
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(out); err != nil {
		return fmt.Errorf("encoding config: %w", err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("creating config dir: %w", err)
	}
	if err := writeFileAtomic(path, buf.Bytes(), 0o644); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	return nil
}

// writeFileAtomic writes data to a uniquely-named temporary file in the same
// directory as path (so os.Rename stays within one filesystem), flushes it to
// disk, and atomically renames it into place. The temp file is cleaned up on
// any error before the rename. Keeping the temp file in the same directory is
// what makes the final rename atomic on POSIX filesystems.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	// Write through a symlink (a dotfiles-managed devices.toml) to its
	// target: renaming over the link would replace it with a regular file.
	// The temp file then lands beside the target, keeping the rename on
	// one filesystem.
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	dirFile, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = dirFile.Close() }()
	if err := dirFile.Sync(); err != nil && !errors.Is(err, syscall.EINVAL) && !errors.Is(err, syscall.ENOTSUP) {
		return err
	}
	return nil
}

// AddDevice appends d to cfg.Devices and persists the result to path. It
// returns an error if a device with the same Name already exists. The
// in-memory config is only mutated after the write succeeds, so a failed
// save never leaves cfg holding a device that isn't on disk.
//
// With a shared registry, d is written to the local file only (the
// registry is read-only), and a name already in the registry counts as
// existing. In "replace" mode local devices are ignored, so AddDevice
// refuses rather than saving a device that would vanish on the next load.
func AddDevice(path string, cfg *Config, d Device) error {
	// TOML text must be UTF-8. A field that isn't would be written as is
	// into a new devices.toml, which then fails to load at all.
	for _, f := range [...]struct{ field, value string }{{"name", d.Name}, {"machine", d.Machine}, {"login", d.Login}} {
		if !utf8.ValidString(f.value) {
			return fmt.Errorf("not adding device %q: its %s is not valid UTF-8", d.Name, f.field)
		}
	}
	for _, existing := range cfg.Devices {
		if existing.Name == d.Name {
			return fmt.Errorf("device %q already exists", d.Name)
		}
	}
	local := cfg.Devices
	if cfg.shared != nil {
		if cfg.shared.mode == RegistryReplace {
			return fmt.Errorf("the shared registry %s replaces local devices (registry_mode = %q); add %q to the registry instead", cfg.shared.path, RegistryReplace, d.Name)
		}
		local = cfg.shared.local
		d.Origin = OriginLocal
	}
	staged := &Config{
		Devices:                append(append([]Device(nil), local...), d),
		RefreshIntervalSeconds: cfg.RefreshIntervalSeconds,
		Webhooks:               cfg.Webhooks,
		Registry:               cfg.Registry,
		RegistryMode:           cfg.RegistryMode,
	}
	if err := persistNewDevice(path, staged, d); err != nil {
		return err
	}
	if cfg.shared != nil {
		cfg.shared.local = staged.Devices
		cfg.Devices = append(append([]Device(nil), cfg.Devices...), d)
		return nil
	}
	cfg.Devices = staged.Devices
	return nil
}

// persistNewDevice writes d to path. An existing file gets d appended as a
// new [[device]] block, leaving every byte already there untouched: a full
// re-encode would drop the starter file's documentation, the user's own
// comments, and any commented-out [[device]] blocks they keep for other
// machines. Only a file that doesn't exist yet is written whole, from staged.
//
// The appended result is decoded before it is written, and must parse to
// exactly the devices already on disk plus d. If it doesn't (say the file
// was hand-edited into invalid TOML since it was loaded), nothing is written.
func persistNewDevice(path string, staged *Config, d Device) error {
	existing, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Save(path, staged)
	}
	if err != nil {
		return fmt.Errorf("reading %s: %w", path, err)
	}
	var before Config
	if _, err := toml.Decode(string(existing), &before); err != nil {
		return fmt.Errorf("not adding %q: %s no longer parses: %w", d.Name, path, err)
	}
	if conflict := caseConflict(string(existing)); conflict != "" {
		return fmt.Errorf("not adding %q: %s: %s", d.Name, path, conflict)
	}

	d.Origin = ""
	var block bytes.Buffer
	if err := toml.NewEncoder(&block).Encode(struct {
		Devices []Device `toml:"device"`
	}{[]Device{d}}); err != nil {
		return fmt.Errorf("encoding device %q: %w", d.Name, err)
	}

	out := append([]byte(nil), existing...)
	if len(out) > 0 {
		if !bytes.HasSuffix(out, []byte("\n")) {
			out = append(out, '\n')
		}
		out = append(out, '\n')
	}
	out = append(out, block.Bytes()...)

	var after Config
	if _, err := toml.Decode(string(out), &after); err != nil {
		return fmt.Errorf("not adding %q: appending to %s would not parse: %w", d.Name, path, err)
	}
	if conflict := caseConflict(string(out)); conflict != "" {
		return fmt.Errorf("not adding %q: appending to %s: %s", d.Name, path, conflict)
	}
	want := append(append([]Device(nil), before.Devices...), d)
	if len(after.Devices) != len(want) {
		return fmt.Errorf("not adding %q: appending to %s would not add exactly one device", d.Name, path)
	}
	for i := range want {
		if after.Devices[i] != want[i] {
			return fmt.Errorf("not adding %q: appending to %s would change device %d", d.Name, path, i)
		}
	}

	perm := os.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		perm = info.Mode().Perm()
	}
	return writeFileAtomic(path, out, perm)
}

// CustomCommand binds a key to an arbitrary shell command run against the
// selected device(s), lazygit-style, without requiring the user to fork
// lazydeck. Command may reference {{.Name}}, {{.Machine}}, and {{.Login}}
// (see Expand), which are filled in from the Device the command targets.
type CustomCommand struct {
	Key     string `yaml:"key"`     // e.g. "p", matched against tea.KeyMsg.String()
	Name    string `yaml:"name"`    // short human label shown in the log and help screen
	Command string `yaml:"command"` // shell command template, run via `sh -c`
}

// Expand replaces device placeholders with positional shell parameters.
// customCommandCmd passes the actual values as separate sh arguments, so
// device names discovered over mDNS can never become shell syntax.
func (c CustomCommand) Expand(_ Device) (string, error) {
	tmpl, err := template.New("command").Parse(c.Command)
	if err != nil {
		return "", fmt.Errorf("parsing custom command %q template: %w", c.Key, err)
	}
	var buf bytes.Buffer
	data := struct{ Name, Machine, Login string }{
		Name:    "${1}",
		Machine: "${2}",
		Login:   "${3}",
	}
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("expanding custom command %q: %w", c.Key, err)
	}
	return buf.String(), nil
}

// UserConfig holds user-customizable settings (currently: custom
// keybindings/commands) loaded from config.yml. It composes with, rather
// than replaces, the device list in devices.toml.
type UserConfig struct {
	CustomCommands []CustomCommand `yaml:"customCommands"`
}

// UserConfigPath returns ~/.config/lazydeck/config.yml (honoring
// $XDG_CONFIG_HOME), migrating any pre-existing OS-native config the same
// way DefaultPath does.
func UserConfigPath() (string, error) {
	return resolvePath("config.yml")
}

// APIKeysPath returns ~/.config/lazydeck/api-keys.json (honoring
// $XDG_CONFIG_HOME): the store `lazydeck api-key` writes and `lazydeck
// serve` reads to authenticate long-lived, scoped API keys (issue #50).
// It holds only SHA-256 digests of keys, never the keys themselves.
func APIKeysPath() (string, error) {
	return resolvePath("api-keys.json")
}

// WriteFileAtomic is writeFileAtomic for other packages that keep their own
// files under the config directory (e.g. internal/apikey's key store).
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	return writeFileAtomic(path, data, perm)
}

// resolvePath returns the canonical, cross-platform path
// ~/.config/lazydeck/<filename> ($XDG_CONFIG_HOME/lazydeck/<filename> when
// set), creating the parent directory if needed.
//
// lazydeck used to rely on Go's os.UserConfigDir(), which resolves to an
// OS-native directory (e.g. "~/Library/Application Support" on macOS,
// "%AppData%" on Windows) that never matched the ~/.config path this
// project has always documented in README.md and its own starter-file
// comments. That mismatch meant a user hand-editing the documented path
// was silently ignored: lazydeck read/wrote a different, hidden file. See
// migrateLegacyPath, which moves any file already sitting at the old
// OS-native location into the documented one on first run, so existing
// devices.toml/config.yml content is preserved rather than shadowed by a
// blank starter.
func resolvePath(filename string) (string, error) {
	dir, err := configDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, filename)
	migrateLegacyPath(path, filename)
	return path, nil
}

// configDir returns $XDG_CONFIG_HOME/lazydeck if XDG_CONFIG_HOME is set,
// otherwise ~/.config/lazydeck, regardless of OS. This is the path
// lazydeck's docs and starter-file comments have always advertised.
func configDir() (string, error) {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "lazydeck"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "lazydeck"), nil
}

// migrateLegacyPath moves a file from the OS-native directory
// os.UserConfigDir() resolves to (only different from configDir() on
// platforms like macOS/Windows) into newPath, if newPath doesn't already
// exist and a legacy file is present. It is a one-time, best-effort
// operation: any failure to read/write is silently ignored so a permission
// quirk on the legacy side never blocks startup, and the legacy file is
// only removed after the copy to newPath succeeds, so a crash mid-migration
// never loses the user's data.
func migrateLegacyPath(newPath, filename string) {
	if _, err := os.Stat(newPath); err == nil {
		return
	}
	legacyPath := legacyPathFor(newPath, filename)
	if legacyPath == "" {
		return
	}
	info, err := os.Stat(legacyPath)
	if err != nil {
		return
	}
	data, err := os.ReadFile(legacyPath)
	if err != nil {
		return
	}
	// Keep the legacy file's permissions: api-keys.json is 0600, and a
	// fixed 0644 would make the moved key store readable by other users.
	if err := writeFileAtomic(newPath, data, info.Mode().Perm()); err != nil {
		return
	}
	_ = os.Remove(legacyPath)
	fmt.Fprintf(os.Stderr, "lazydeck: migrated %s -> %s (see README.md for the current config location)\n", legacyPath, newPath)
}

// legacyPathFor is where filename sat in the OS-native config directory
// os.UserConfigDir() resolves to, or "" when that is newPath's own
// directory (e.g. on Linux) or can't be determined.
func legacyPathFor(newPath, filename string) string {
	legacyDir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	legacyDir = filepath.Join(legacyDir, "lazydeck")
	if legacyDir == filepath.Dir(newPath) {
		return ""
	}
	return filepath.Join(legacyDir, filename)
}

// LoadUserConfig reads the user config at path. Starter creation is
// best-effort because custom commands are optional and must not prevent
// startup from an otherwise readable, immutable configuration directory.
func LoadUserConfig(path string) (*UserConfig, error) {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if err := writeUserConfigStarter(path); err != nil {
			return &UserConfig{}, nil
		}
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	var cfg UserConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	return &cfg, nil
}

func writeUserConfigStarter(path string) error {
	const starter = `# lazydeck user config: custom keybindings/commands.
# Composes with devices.toml — this file does not replace it.
#
# customCommands lets you bind a key to an arbitrary shell command run
# against the currently selected device(s) (or all multi-selected devices),
# without forking lazydeck. Commands are run via "sh -c" and may reference:
#   {{.Name}}    - the device's configured name
#   {{.Machine}} - the device's hostname/IP/mDNS name
#   {{.Login}}   - the device's configured login (may be empty)
#
# customCommands:
#   - key: "p"
#     name: "ping device"
#     command: "ping -c 3 {{.Machine}}"
#   - key: "u"
#     name: "uptime"
#     command: "ssh {{.Login}}@{{.Machine}} uptime"
`
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return writeFileAtomic(path, []byte(starter), 0o644)
}

func writeStarter(path string) error {
	const starter = `# lazydeck device list.
# One [[device]] block per Steam Machine / Steam Deck devkit you deploy to.
# "machine" can be a hostname, IP address, or the mDNS service name shown
# by the official SteamOS Devkit Client during pairing.

# Uncomment to auto-refresh every device's status on an interval (seconds).
# Off by default; status still refreshes on startup and on the 's' key.
# refresh_interval_seconds = 30

# Uncomment to post to chat webhooks when a deploy or logs-sync job finishes.
# Discord and Slack incoming webhook URLs are detected automatically; any
# other URL gets a generic JSON body (e.g. for a custom IRC bridge).
# webhooks = ["https://discord.com/api/webhooks/...", "https://hooks.slack.com/services/..."]

# Uncomment to share one device list with your team (read-only; see the
# README's "Shared device registry" section). Local [[device]] entries below
# are merged in and override shared ones with the same name.
# registry = "/mnt/team-share/lazydeck/devices.toml"
# registry_mode = "merge"   # or "replace": use only the shared registry

# [[device]]
# name = "steam-machine"
# machine = "192.168.1.50"
# login = "deck"

# [[device]]
# name = "steam-deck"
# machine = "steamdeck.local"
`
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return writeFileAtomic(path, []byte(starter), 0o644)
}
