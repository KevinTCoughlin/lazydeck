package config

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// FuzzRegistryMerge loads arbitrary local and shared device files together,
// in merge or replace mode, and then adds a device the way the discovery
// wizard does.
//
// A load may fail, but when it succeeds every device says where it came
// from, each shared name appears exactly once and in registry order, a
// replace-mode list is the registry's alone, and local-only devices keep
// their file order after the shared ones. Adding a device never writes to
// the registry, never rewrites what the local file already held, is
// refused in replace mode, and leaves the list in memory identical to what
// a fresh load of the two files gives.
func FuzzRegistryMerge(f *testing.F) {
	const deck = "[[device]]\nname = \"deck\"\nmachine = \"10.0.0.2\"\n"
	const lab = "[[device]]\nname = \"lab-01\"\nmachine = \"10.0.0.11\"\nlogin = \"deck\"\n\n[[device]]\nname = \"lab-02\"\nmachine = \"10.0.0.12\"\n"
	f.Add([]byte(deck), []byte(lab), false, "new", "192.0.2.9")
	f.Add([]byte(deck+"[[device]]\nname = \"lab-02\"\nmachine = \"override.local\"\n"), []byte(lab), false, "new", "192.0.2.9")
	f.Add([]byte(deck+deck), []byte(lab), true, "new", "192.0.2.9")
	f.Add([]byte("refresh_interval_seconds = 5\n# mine\n"+deck), []byte(lab+"webhooks = []\n"), false, "lab-01", "x")
	f.Add([]byte(""), []byte("[[device]]\nname = \" \"\nmachine = \"m\"\n"), false, "a", "b")
	f.Add([]byte("[[device]]\nname = \"lab-01\"\nmachine = \"a\"\n[[device]]\nname = \"lab-01\"\nmachine = \"b\"\n"), []byte(lab), false, "é", "m\n")

	// Found by this target: keys that differ only by case set one field in
	// map order, so two loads of the same registry disagreed.
	f.Add([]byte("[[device]]\n[[device]]\nnAme=\"lab-01\""), []byte("[[device]]\nnAme=\"lab-01\"\nmAChine=\"0\"\nname=\"0\"\nmAchine=\"1\""), false, "1", "2")
	f.Add([]byte(deck), []byte("[[device]]\nName = \"lab-01\"\nMACHINE = \"10.0.0.11\"\n"), false, "new", "192.0.2.9")

	f.Fuzz(func(t *testing.T, local, shared []byte, replace bool, newName, newMachine string) {
		if len(local) > 4096 || len(shared) > 4096 {
			t.Skip()
		}
		dir := t.TempDir()
		localPath := filepath.Join(dir, "devices.toml")
		sharedPath := filepath.Join(dir, "team", "devices.toml")
		if err := os.Mkdir(filepath.Dir(sharedPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(localPath, local, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(sharedPath, shared, 0o644); err != nil {
			t.Fatal(err)
		}
		mode := RegistryMerge
		if replace {
			mode = RegistryReplace
		}
		t.Setenv(EnvRegistryMode, mode)
		opts := LoadOptions{Registry: sharedPath}

		cfg, err := LoadWithOptions(localPath, opts)
		if err != nil {
			return
		}
		onlyLocal, err := loadLocal(localPath)
		if err != nil {
			t.Fatalf("merged load succeeded but the local file alone fails: %v", err)
		}
		registry, err := loadRegistry(sharedPath)
		if err != nil {
			t.Fatalf("merged load succeeded but the registry alone fails: %v", err)
		}
		info, ok := cfg.SharedRegistry()
		if !ok || info.Mode != mode || info.Shared != len(registry) {
			t.Fatalf("registry info %+v (ok %v), want mode %s with %d shared", info, ok, mode, len(registry))
		}

		localNames := map[string]bool{}
		for _, d := range onlyLocal.Devices {
			localNames[d.Name] = true
		}
		for i, d := range cfg.Devices {
			if d.Origin == "" {
				t.Fatalf("device %d (%q) has no origin", i, d.Name)
			}
		}
		if len(cfg.Devices) < len(registry) {
			t.Fatalf("%d devices from a registry of %d", len(cfg.Devices), len(registry))
		}
		for i, s := range registry {
			got := cfg.Devices[i]
			if got.Name != s.Name {
				t.Fatalf("device %d is %q, want the registry's %q", i, got.Name, s.Name)
			}
			overridden := !replace && localNames[s.Name]
			switch {
			case overridden && got.Origin != OriginOverride:
				t.Fatalf("%q is in both files (merge) but has origin %q", s.Name, got.Origin)
			case !overridden && (got.Origin != OriginShared || got.Machine != s.Machine || got.Login != s.Login):
				t.Fatalf("shared device %q came out as %+v, registry has %+v", s.Name, got, s)
			}
		}
		rest := cfg.Devices[len(registry):]
		if replace {
			if len(rest) != 0 || info.LocalIgnored != len(onlyLocal.Devices) {
				t.Fatalf("replace mode kept %d local devices, reports %d of %d ignored", len(rest), info.LocalIgnored, len(onlyLocal.Devices))
			}
		} else {
			// Local devices not standing in for a shared one, in file order.
			// Only the first local entry of a name overrides; a repeat stays.
			sharedNames := map[string]bool{}
			for _, s := range registry {
				sharedNames[s.Name] = true
			}
			used := map[string]bool{}
			var want []Device
			for _, d := range onlyLocal.Devices {
				if sharedNames[d.Name] && !used[d.Name] {
					used[d.Name] = true
					continue
				}
				d.Origin = OriginLocal
				want = append(want, d)
			}
			if len(rest) != len(want) {
				t.Fatalf("%d local-only devices, want %d: %+v", len(rest), len(want), rest)
			}
			for i := range want {
				if rest[i] != want[i] {
					t.Fatalf("local-only device %d is %+v, want %+v", i, rest[i], want[i])
				}
			}
			if info.Overrides != len(used) {
				t.Fatalf("reports %d overrides, want %d", info.Overrides, len(used))
			}
		}

		taken := false
		for _, d := range cfg.Devices {
			taken = taken || d.Name == newName
		}
		addErr := AddDevice(localPath, cfg, Device{Name: newName, Machine: newMachine})
		afterShared, _ := os.ReadFile(sharedPath)
		if !bytes.Equal(afterShared, shared) {
			t.Fatalf("adding a device changed the shared registry:\n%q\nto\n%q", shared, afterShared)
		}
		afterLocal, _ := os.ReadFile(localPath)
		if addErr != nil {
			if !bytes.Equal(afterLocal, local) {
				t.Fatalf("AddDevice failed (%v) but changed the local file:\n%q\nto\n%q", addErr, local, afterLocal)
			}
			return
		}
		if replace || taken {
			t.Fatalf("AddDevice(%q) succeeded with replace=%v, name taken=%v", newName, replace, taken)
		}
		if !bytes.HasPrefix(afterLocal, local) {
			t.Fatalf("AddDevice rewrote the local file:\n%q\nto\n%q", local, afterLocal)
		}
		reloaded, err := LoadWithOptions(localPath, opts)
		if err != nil {
			t.Fatalf("the files no longer load after adding %q: %v\n%q", newName, err, afterLocal)
		}
		if len(reloaded.Devices) != len(cfg.Devices) {
			t.Fatalf("in memory %d devices, on disk %d", len(cfg.Devices), len(reloaded.Devices))
		}
		for i := range cfg.Devices {
			if reloaded.Devices[i] != cfg.Devices[i] {
				t.Fatalf("device %d is %+v in memory and %+v after a reload", i, cfg.Devices[i], reloaded.Devices[i])
			}
		}
	})
}
