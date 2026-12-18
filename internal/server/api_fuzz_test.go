package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	pathpkg "path"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/kevintcoughlin/lazydeck/internal/client"
	"github.com/kevintcoughlin/lazydeck/internal/config"
)

// Run it for longer with, for example:
//
//	go test ./internal/server -run '^$' -fuzz '^FuzzAPIRequest$' -fuzztime 30s
//
// Plain `go test` runs only the seeds below.

// apiFuzzRoutes are the API's routes with %s where a device or job id goes.
var apiFuzzRoutes = []struct{ method, path string }{
	{http.MethodGet, "/v1/health"},
	{http.MethodGet, "/v1/capabilities"},
	{http.MethodGet, "/v1/devices"},
	{http.MethodPost, "/v1/devices/discover"},
	{http.MethodPost, "/v1/devices/%s/pair"},
	{http.MethodGet, "/v1/devices/%s/status"},
	{http.MethodGet, "/v1/devices/%s/games"},
	{http.MethodPost, "/v1/devices/%s/deployments"},
	{http.MethodPost, "/v1/devices/%s/logs/sync"},
	{http.MethodPost, "/v1/devices/%s/games/Gridlock/launch"},
	{http.MethodPost, "/v1/devices/%s/games/Gridlock/stop"},
	{http.MethodGet, "/v1/jobs/%s"},
	{http.MethodDelete, "/v1/jobs/%s"},
	{http.MethodPut, "/v1/devices/%s/status"},
	{http.MethodGet, "/v1/%s"},
}

// FuzzAPIRequest sends one request with an arbitrary device name, id and
// body to every kind of route and checks the contract a plugin relies on:
// the answer is always a JSON object, an error always carries the kind its
// status stands for, nothing is served without the token, a device is
// reachable under its own name however that name is spelled, and a deploy
// or log sync is accepted only with a game id and directory that pass the
// documented rules.
func FuzzAPIRequest(f *testing.F) {
	f.Add(uint8(5), "deck", "deck", []byte(nil), true)
	f.Add(uint8(7), "Steam Machine", "Steam Machine", []byte(`{"game_id":"Gridlock","directory":"/builds/gridlock","argv":["./run.sh","--fullscreen"]}`), true)
	f.Add(uint8(8), "lab/deck #3", "lab/deck #3", []byte(`{"directory":"/tmp/logs"}`), true)
	f.Add(uint8(7), "deck", "deck", []byte(`{"game_id":"my-game","directory":"build"}`), true)
	f.Add(uint8(3), "deck", "", []byte(`{"timeout_seconds":1e999}`), true)
	f.Add(uint8(3), "deck", "", []byte(`{"timeout_seconds":2}{"x":1}`), true)
	f.Add(uint8(11), "deck", "job_0000000000000000", []byte(nil), true)
	f.Add(uint8(12), "deck", "../devices", []byte(nil), false)
	f.Add(uint8(4), "é\u200bx", "é\u200bx", []byte("[]"), true)
	f.Add(uint8(14), "deck", "devices/deck/status", []byte(nil), true)
	f.Add(uint8(5), "", "", []byte(nil), true)
	f.Add(uint8(7), "deck", "..", []byte(`{"game_id":"Gridlock","directory":"/builds"}`), true)
	f.Fuzz(func(t *testing.T, routeIdx uint8, deviceName, id string, body []byte, authed bool) {
		if len(deviceName) > 200 || len(id) > 200 || len(body) > 4096 {
			t.Skip()
		}
		route := apiFuzzRoutes[int(routeIdx)%len(apiFuzzRoutes)]
		fc := &fakeClient{
			status:         &client.Status{Raw: map[string]any{"session": "gamescope"}},
			games:          []any{map[string]any{"gameid": "Gridlock"}},
			discoverResult: []client.DiscoveredDevice{{Name: "deck", Address: "192.0.2.7", Port: 32000}},
		}
		s, err := New(fc, &config.Config{Devices: []config.Device{{Name: deviceName, Machine: "192.0.2.7"}}}, testToken)
		if err != nil {
			t.Fatal(err)
		}

		path := strings.Replace(route.path, "%s", url.PathEscape(id), 1)
		req := httptest.NewRequest(route.method, "http://127.0.0.1"+path, strings.NewReader(string(body)))
		if authed {
			req.Header.Set("Authorization", "Bearer "+testToken)
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)

		if !authed && rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s without a token = %d", route.method, path, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
			t.Fatalf("%s %s = %d with Content-Type %q: %s", route.method, path, rec.Code, ct, rec.Body.String())
		}
		var answer map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
			t.Fatalf("%s %s = %d, body is not a JSON object: %v: %s", route.method, path, rec.Code, err, rec.Body.String())
		}
		if rec.Code >= 300 {
			var env errorEnvelope
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env.Error.Kind == "" || env.Error.Message == "" {
				t.Fatalf("%s %s = %d without an error envelope: %s", route.method, path, rec.Code, rec.Body.String())
			}
			want := statusForKind(env.Error.Kind)
			if env.Error.Kind == "unsupported" {
				want = http.StatusNotImplemented
			}
			if rec.Code == http.StatusMethodNotAllowed {
				want = rec.Code // an unknown method on a known path: invalid-input
			}
			if rec.Code != want {
				t.Fatalf("%s %s = %d with kind %q, which stands for %d", route.method, path, rec.Code, env.Error.Kind, want)
			}
			if rec.Code == http.StatusInternalServerError {
				t.Fatalf("%s %s = 500: %s", route.method, path, rec.Body.String())
			}
		}
		if !authed {
			return
		}

		onDevice := strings.HasPrefix(route.path, "/v1/devices/%s/")
		// ServeMux matches the cleaned, unescaped path, so a name that
		// changes when cleaned (empty, ".", "..", or with a leading,
		// trailing or doubled "/") has no route of its own.
		cleanName := id != "" && utf8.ValidString(id) && pathpkg.Clean("/"+id) == "/"+id
		if onDevice && id == deviceName && cleanName &&
			route.method != http.MethodPut && rec.Code == http.StatusNotFound {
			t.Fatalf("device %q is not reachable at %s: %s", deviceName, path, rec.Body.String())
		}
		if onDevice && id != deviceName && rec.Code < 300 {
			t.Fatalf("%s %s = %d, but the only device is %q", route.method, path, rec.Code, deviceName)
		}

		if rec.Code == http.StatusAccepted && route.method == http.MethodPost {
			var sent struct {
				GameID    string `json:"game_id"`
				Directory string `json:"directory"`
			}
			switch {
			case strings.HasSuffix(route.path, "/deployments"):
				if json.Unmarshal(body, &sent) != nil || validateDeployGameID(sent.GameID) != nil || !filepath.IsAbs(sent.Directory) {
					t.Fatalf("deploy accepted with body %q", body)
				}
			case strings.HasSuffix(route.path, "/logs/sync"):
				if json.Unmarshal(body, &sent) != nil || !filepath.IsAbs(sent.Directory) ||
					(sent.GameID != "" && validateGameID(sent.GameID) != nil) {
					t.Fatalf("log sync accepted with body %q", body)
				}
			}
			var accepted jobBody
			if err := json.Unmarshal(rec.Body.Bytes(), &accepted); err != nil || accepted.Job.ID == "" {
				t.Fatalf("202 without a job: %s", rec.Body.String())
			}
			job, err := s.jobs.Get(accepted.Job.ID)
			if err != nil {
				t.Fatal(err)
			}
			for { // let the job finish before the next input
				_, wait := job.EventsSince(0)
				if wait == nil {
					break
				}
				<-wait
			}
		}
	})
}
