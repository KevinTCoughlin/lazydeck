package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/kevintcoughlin/lazydeck/internal/config"
)

// Run it for longer with, for example:
//
//	go test ./internal/server -run '^$' -fuzz '^FuzzLaunchGameID$' -fuzztime 30s
//
// Plain `go test` runs only the seeds below.

// launchSafeGameID is what may reach the device: steam-devkit-rpc builds
// `run-game/?gameid=<id>` for the Steam client, and create-shortcut's
// unencoded query string rejects '-' (docs/DEVICE_LAUNCH.md).
var launchSafeGameID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._]{0,127}$`)

// FuzzLaunchGameID drives arbitrary game ids through the real launch route
// and checks that only safe ids are accepted, that every accepted id reaches
// the devkit client byte for byte, and that validateDeployGameID agrees.
func FuzzLaunchGameID(f *testing.F) {
	for _, seed := range []string{
		"Gridlock", "My.Game_2", "my-game", "-rf", "", ".", "..", "a b", "a=b",
		"a&gameid=b", "a/b", "a%2Fb", "Café", "\x00", "a\nb", "$(id)",
		strings.Repeat("x", 128), strings.Repeat("x", 129),
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, id string) {
		validErr := validateDeployGameID(id)
		if (validErr == nil) != launchSafeGameID.MatchString(id) {
			t.Fatalf("validateDeployGameID(%q) = %v, disagrees with %s", id, validErr, launchSafeGameID)
		}
		if validErr == nil && validateGameID(id) != nil {
			t.Fatalf("%q passes the deploy check but not the general one", id)
		}

		fc := &fakeClient{}
		s, err := New(fc, &config.Config{Devices: []config.Device{{Name: "deck", Machine: "deck.local"}}}, testToken)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/devices/deck/games/"+url.PathEscape(id)+"/launch", nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)

		if rec.Code == http.StatusAccepted {
			if validErr != nil {
				t.Fatalf("launch of unsafe id %q was accepted", id)
			}
			var body jobBody
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			job, err := s.jobs.Get(body.Job.ID)
			if err != nil {
				t.Fatal(err)
			}
			for { // let the job finish so its call is recorded
				_, wait := job.EventsSince(0)
				if wait == nil {
					break
				}
				<-wait
			}
			if calls := fc.launchCalls(); len(calls) != 1 || calls[0].gameID != id {
				t.Fatalf("launch of %q reached the device as %+v", id, fc.launchCalls())
			}
			return
		}
		if validErr == nil {
			t.Fatalf("launch of safe id %q = %d %s, want 202", id, rec.Code, rec.Body.String())
		}
		if calls := fc.launchCalls(); len(calls) != 0 {
			t.Fatalf("rejected id %q still reached the device: %+v", id, calls)
		}
	})
}
