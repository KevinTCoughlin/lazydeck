package apikey

import (
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode"
)

// Run one target for longer with, for example:
//
//	go test ./internal/apikey -run '^$' -fuzz '^FuzzParseID$' -fuzztime 30s
//
// Plain `go test` runs only the seeds below.

// ParseID reads untrusted Authorization headers, and its result goes into
// the audit log even when authentication fails.
func FuzzParseID(f *testing.F) {
	for _, seed := range []string{
		"",
		"ldk_",
		"ldk_0123456789ab_" + strings.Repeat("f", 64),
		"ldk_0123456789ab",
		"ldk_0123456789AB_x",
		"ldk_0123456789zz_x",
		"ldk_0123456789a_x",
		"Bearer ldk_0123456789ab_x",
		"ldk_\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00_",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, token string) {
		id := ParseID(token)
		if id == "" {
			return
		}
		if !LooksLikeKey(token) {
			t.Fatalf("ParseID(%q) = %q for a token without the key prefix", token, id)
		}
		if len(id) != 2*idBytes {
			t.Fatalf("ParseID(%q) = %q, want %d characters", token, id, 2*idBytes)
		}
		if _, err := hex.DecodeString(id); err != nil {
			t.Fatalf("ParseID(%q) = %q, not hex: %v", token, id, err)
		}
		if !strings.HasPrefix(token, tokenPrefix+id+"_") {
			t.Fatalf("ParseID(%q) = %q, not the segment after the prefix", token, id)
		}
	})
}

func FuzzParseScopes(f *testing.F) {
	for _, seed := range []string{
		"",
		",",
		"read",
		"read,deploy",
		" read , read ,deploy,",
		"read,admin",
		joinScopes(AllScopes),
		"READ",
		"read\x00",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, csv string) {
		scopes, err := ParseScopes(csv)
		if err != nil {
			if scopes != nil {
				t.Fatalf("ParseScopes(%q) returned %v with error %v", csv, scopes, err)
			}
			return
		}
		if len(scopes) == 0 {
			t.Fatalf("ParseScopes(%q) accepted an empty list", csv)
		}
		for i, s := range scopes {
			if !slices.Contains(AllScopes, s) {
				t.Fatalf("ParseScopes(%q) accepted unknown scope %q", csv, s)
			}
			if slices.Contains(scopes[:i], s) {
				t.Fatalf("ParseScopes(%q) kept duplicate %q", csv, s)
			}
		}
		// What the key file stores must parse back to the same list.
		again, err := ParseScopes(joinScopes(scopes))
		if err != nil || !slices.Equal(again, scopes) {
			t.Fatalf("round trip of %v gave %v, %v", scopes, again, err)
		}
	})
}

func FuzzParseDevices(f *testing.F) {
	for _, seed := range []string{
		"",
		"deck",
		"deck,deck-oled",
		" deck , deck ,",
		"living room,office",
		"deck\n",
		"deck\u200b",
		"\xff",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, csv string) {
		devices, err := ParseDevices(csv)
		if err != nil {
			return
		}
		for i, d := range devices {
			if d == "" || d != strings.TrimSpace(d) || strings.Contains(d, ",") {
				t.Fatalf("ParseDevices(%q) produced %q", csv, d)
			}
			for _, r := range d {
				if !unicode.IsPrint(r) {
					t.Fatalf("ParseDevices(%q) kept non-printable %q in %q", csv, r, d)
				}
			}
			if slices.Contains(devices[:i], d) {
				t.Fatalf("ParseDevices(%q) kept duplicate %q", csv, d)
			}
		}
		// DeviceList is what `api-key list` shows; it must parse back.
		if len(devices) > 0 {
			again, err := ParseDevices(Key{Devices: devices}.DeviceList())
			if err != nil || !slices.Equal(again, devices) {
				t.Fatalf("round trip of %q gave %q, %v", devices, again, err)
			}
		}
	})
}

// A presented token authenticates only when it is exactly the issued key.
func FuzzAuthenticate(f *testing.F) {
	path := f.TempDir() + "/api-keys.json"
	token, key, err := Create(path, "fuzz", []Scope{ScopeRead}, 0, t0)
	if err != nil {
		f.Fatalf("Create: %v", err)
	}
	store := NewStore(path)
	for _, seed := range []string{
		"",
		token,
		token + "0",
		token[:len(token)-1],
		strings.ToUpper(token),
		tokenPrefix + key.ID + "_",
		tokenPrefix + "000000000000_0",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, presented string) {
		got, err := store.Authenticate(presented, t0)
		if presented == token {
			if err != nil || got.ID != key.ID {
				t.Fatalf("issued token rejected: %v", err)
			}
			return
		}
		if !errors.Is(err, ErrUnknown) {
			t.Fatalf("Authenticate(%q) = %v, %v; want ErrUnknown", presented, got.ID, err)
		}
	})
}
