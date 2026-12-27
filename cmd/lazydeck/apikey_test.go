package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAPIKeyCreateListRevoke(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api-keys.json")
	now := time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC)

	var out, errOut bytes.Buffer
	if err := runAPIKey([]string{"create", "--name", "ci-build", "--scopes", "read,deploy", "--expires-in", "720h"}, path, &out, &errOut, now); err != nil {
		t.Fatalf("create: %v (stderr: %s)", err, errOut.String())
	}
	token := strings.TrimSpace(out.String())
	if !strings.HasPrefix(token, "ldk_") || strings.Contains(token, "\n") {
		t.Fatalf("stdout should be exactly the key, got %q", out.String())
	}
	if strings.Contains(errOut.String(), token) {
		t.Fatal("stderr repeats the key")
	}
	id := strings.Split(token, "_")[1]

	out.Reset()
	if err := runAPIKey([]string{"list"}, path, &out, &errOut, now); err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, want := range []string{id, "ci-build", "read,deploy", "active", "2026-12-08"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("list output missing %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), token[len("ldk_"+id+"_"):]) {
		t.Fatal("list output contains the key secret")
	}

	out.Reset()
	if err := runAPIKey([]string{"revoke", id}, path, &out, &errOut, now); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	out.Reset()
	_ = runAPIKey([]string{"list"}, path, &out, &errOut, now)
	if !strings.Contains(out.String(), "revoked") {
		t.Fatalf("revoked key not shown as revoked:\n%s", out.String())
	}
}

func TestAPIKeyCreateRejectsUnknownScope(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api-keys.json")
	var out, errOut bytes.Buffer
	err := runAPIKey([]string{"create", "--name", "x", "--scopes", "admin"}, path, &out, &errOut, time.Now())
	if err == nil || out.Len() != 0 {
		t.Fatalf("err = %v, stdout = %q; want an error and no key", err, out.String())
	}
}

func TestAPIKeyCreateWithDevices(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api-keys.json")
	now := time.Now()
	var out, errOut bytes.Buffer
	if err := runAPIKey([]string{"create", "--name", "qa", "--scopes", "read,deploy", "--devices", "lab-deck-1, lab-deck-2,lab-deck-1"}, path, &out, &errOut, now); err != nil {
		t.Fatalf("create: %v", err)
	}
	if !strings.Contains(errOut.String(), "limited to devices lab-deck-1,lab-deck-2") {
		t.Fatalf("stderr = %q", errOut.String())
	}
	out.Reset()
	if err := runAPIKey([]string{"create", "--name", "ci", "--scopes", "read"}, path, &out, &errOut, now); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runAPIKey([]string{"list"}, path, &out, &errOut, now); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"DEVICES", "lab-deck-1,lab-deck-2", "all"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("list output missing %q:\n%s", want, out.String())
		}
	}
}

func TestAPIKeyCreateRejectsEmptyDevicesFlag(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api-keys.json")
	for _, value := range []string{"", "   ", ",", " , "} {
		var out, errOut bytes.Buffer
		err := runAPIKey([]string{"create", "--name", "ci", "--scopes", "read", "--devices", value}, path, &out, &errOut, time.Now())
		if err == nil || out.Len() != 0 {
			t.Errorf("--devices %q: err = %v, stdout = %q; want error and no key", value, err, out.String())
		}
	}
}
