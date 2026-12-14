package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The API key store relies on WriteFileAtomic to land at 0600 even when it
// replaces a file that was created with looser permissions.
func TestWriteFileAtomicAppliesModeOnReplace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits")
	}
	path := filepath.Join(t.TempDir(), "api-keys.json")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(path, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("mode = %o, want 600", mode)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "new" {
		t.Fatalf("content = %q, want new", data)
	}
}

func TestWriteFileAtomicFailureLeavesNoTempFiles(t *testing.T) {
	dir := t.TempDir()
	// Renaming a file over a non-empty directory fails, which exercises the
	// post-write cleanup path.
	target := filepath.Join(dir, "occupied")
	if err := os.MkdirAll(filepath.Join(target, "child"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(target, []byte("x"), 0o600); err == nil {
		t.Fatal("expected an error renaming over a non-empty directory")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
}

func TestWriteFileAtomicMissingDirFails(t *testing.T) {
	if err := WriteFileAtomic(filepath.Join(t.TempDir(), "nope", "f"), []byte("x"), 0o600); err == nil {
		t.Fatal("expected an error writing into a missing directory")
	}
}

func TestAPIKeysAndUserConfigPathsHonorXDGConfigHome(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	keys, err := APIKeysPath()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(xdg, "lazydeck", "api-keys.json"); keys != want {
		t.Errorf("APIKeysPath = %q, want %q", keys, want)
	}
	user, err := UserConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(xdg, "lazydeck", "config.yml"); user != want {
		t.Errorf("UserConfigPath = %q, want %q", user, want)
	}
	if info, err := os.Stat(filepath.Dir(keys)); err != nil || !info.IsDir() {
		t.Errorf("config dir was not created: %v", err)
	}
}

// A devices.toml kept in a dotfiles repo is usually a symlink into it
// (stow, chezmoi, home-manager). Adding a device must write through the
// link, not rename a regular file over it: that would leave the dotfiles
// copy without the device and cut lazydeck off from later edits to it.
func TestAddDeviceWritesThroughSymlinkedConfig(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "dotfiles", "devices.toml")
	link := filepath.Join(dir, "config", "devices.toml")
	for _, d := range []string{filepath.Dir(target), filepath.Dir(link)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(target, []byte("# my fleet\n[[device]]\nname = \"a\"\nmachine = \"a.local\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(link)
	if err != nil {
		t.Fatal(err)
	}
	if err := AddDevice(link, cfg, Device{Name: "b", Machine: "b.local"}); err != nil {
		t.Fatal(err)
	}

	info, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("%s was replaced by a regular file (mode %v)", link, info.Mode())
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `name = "b"`) {
		t.Errorf("the link's target did not get the new device:\n%s", data)
	}
}
