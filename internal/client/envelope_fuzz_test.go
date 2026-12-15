package client

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
)

// FuzzParseEnvelope feeds parseEnvelope arbitrary cli.py output. It must
// never panic, must only report success for a JSON envelope whose "ok" is
// true, and a *CLIError it returns always carries a message.
func FuzzParseEnvelope(f *testing.F) {
	for _, seed := range []string{
		`{"ok":true,"data":{"a":1}}`, `{"ok":true}`, `{"ok":false}`, `{"ok":false,"error":"x","error_kind":"unreachable"}`,
		`{"ok":"yes"}`, `{"ok":true,"data":[1,2` + "\n", `null`, `[]`, ``, "\x00", `{"ok":true}{"ok":false}`,
		"Traceback (most recent call last):\n", `{"ok":1}`,
	} {
		f.Add([]byte(seed), []byte("stderr"), false)
		f.Add([]byte(seed), []byte(""), true)
	}
	f.Fuzz(func(t *testing.T, stdout, stderr []byte, failed bool) {
		var runErr error
		if failed {
			runErr = errors.New("exit status 1")
		}
		data, err := parseEnvelope(stdout, stderr, runErr)
		var env envelope
		// parseEnvelope trims Unicode space (\v, U+0085 ...) that JSON itself
		// would reject, so the reference decode trims the same way.
		decoded := json.Unmarshal(bytes.TrimSpace(stdout), &env) == nil
		if err == nil {
			if !decoded || !env.OK {
				t.Fatalf("parseEnvelope(%q) succeeded without an ok envelope", stdout)
			}
			if string(data) != string(env.Data) {
				t.Fatalf("data = %q, want %q", data, env.Data)
			}
			return
		}
		var cliErr *CLIError
		if errors.As(err, &cliErr) && cliErr.Message == "" {
			t.Fatalf("parseEnvelope(%q) returned a CLIError with no message", stdout)
		}
	})
}
