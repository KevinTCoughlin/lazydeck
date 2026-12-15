package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/kevintcoughlin/lazydeck/internal/apikey"
	"github.com/kevintcoughlin/lazydeck/internal/audit"
	"github.com/kevintcoughlin/lazydeck/internal/client"
	"github.com/kevintcoughlin/lazydeck/internal/config"
)

type jobBody struct {
	Job struct {
		ID        string `json:"id"`
		DeviceID  string `json:"device_id"`
		Operation string `json:"operation"`
		Status    string `json:"status"`
		Error     *struct {
			Kind    string `json:"kind"`
			Message string `json:"message"`
		} `json:"error"`
	} `json:"job"`
}

// waitForTerminalJob polls GET /v1/jobs/{id} until the job leaves
// queued/running.
func waitForTerminalJob(t *testing.T, ts *httptest.Server, id, token string) jobBody {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := decodeBody[jobBody](t, doRequest(t, ts, http.MethodGet, "/v1/jobs/"+id, nil, token))
		switch got.Job.Status {
		case "succeeded", "failed", "cancelled":
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s did not finish in time, last status %q", id, got.Job.Status)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestLaunchRunsAsJobAndReachesTheDevice(t *testing.T) {
	fc := &fakeClient{}
	_, ts := newTestServer(fc, config.Device{Name: "deck-1", Machine: "steamdeck.local", Login: "deck"})
	defer ts.Close()

	resp := doRequest(t, ts, http.MethodPost, "/v1/devices/deck-1/games/Gridlock/launch", nil, testToken)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("launch status = %d, want 202", resp.StatusCode)
	}
	created := decodeBody[jobBody](t, resp)
	if created.Job.ID == "" || created.Job.Operation != "launch" || created.Job.DeviceID != "deck-1" {
		t.Fatalf("accepted job = %+v, want a launch job on deck-1", created.Job)
	}

	final := waitForTerminalJob(t, ts, created.Job.ID, testToken)
	if final.Job.Status != "succeeded" {
		t.Fatalf("job = %+v, want succeeded", final.Job)
	}
	calls := fc.launchCalls()
	if len(calls) != 1 || calls[0] != (launchCall{"steamdeck.local", "deck", "Gridlock"}) {
		t.Fatalf("launch calls = %+v, want one for Gridlock on steamdeck.local as deck", calls)
	}
}

// A refused or timed-out run-game comes back from cli.py as a CLIError;
// the job must carry its kind and message so editors can show why.
func TestLaunchFailureKeepsTheScriptErrorKind(t *testing.T) {
	fc := &fakeClient{launchErr: &client.CLIError{Kind: "script-error", Message: "the Steam client did not answer run-game for 'Gridlock' within 5 s"}}
	_, ts := newTestServer(fc, config.Device{Name: "deck-1", Machine: "steamdeck.local"})
	defer ts.Close()

	created := decodeBody[jobBody](t, doRequest(t, ts, http.MethodPost, "/v1/devices/deck-1/games/Gridlock/launch", nil, testToken))
	final := waitForTerminalJob(t, ts, created.Job.ID, testToken)
	if final.Job.Status != "failed" || final.Job.Error == nil || final.Job.Error.Kind != "script-error" ||
		!strings.Contains(final.Job.Error.Message, "did not answer run-game") {
		t.Fatalf("job = %+v (error %+v), want failed with the script-error", final.Job, final.Job.Error)
	}
}

func TestLaunchRejectsInvalidGameIDsBeforeTheDevice(t *testing.T) {
	fc := &fakeClient{}
	_, ts := newTestServer(fc, config.Device{Name: "deck-1", Machine: "steamdeck.local"})
	defer ts.Close()

	for _, id := range []string{
		"my-game",                // the create-shortcut '-' caveat (docs/DEVICE_LAUNCH.md)
		"-rf",                    // leading dash
		"_hidden",                // must start with a letter or digit
		"two words",              // whitespace
		"a=b",                    // steam-devkit-rpc splits key=value on every '='
		"a&gameid=other",         // query-string smuggling
		"$(reboot)",              // shell metacharacters
		"Café",                   // non-ASCII
		"a/b",                    // an escaped slash still reaches PathValue
		strings.Repeat("x", 129), // too long
	} {
		t.Run(id, func(t *testing.T) {
			resp := doRequest(t, ts, http.MethodPost, "/v1/devices/deck-1/games/"+url.PathEscape(id)+"/launch", nil, testToken)
			body := decodeBody[errorEnvelope](t, resp)
			if resp.StatusCode != http.StatusBadRequest || body.Error.Kind != "invalid-input" {
				t.Fatalf("launch %q = %d %+v, want 400 invalid-input", id, resp.StatusCode, body)
			}
		})
	}
	if calls := fc.launchCalls(); len(calls) != 0 {
		t.Fatalf("invalid ids reached the devkit client: %+v", calls)
	}
}

func TestLaunchUnknownDeviceIs404(t *testing.T) {
	_, ts := newTestServer(&fakeClient{}, config.Device{Name: "deck-1", Machine: "steamdeck.local"})
	defer ts.Close()

	resp := doRequest(t, ts, http.MethodPost, "/v1/devices/ghost/games/Gridlock/launch", nil, testToken)
	body := decodeBody[errorEnvelope](t, resp)
	if resp.StatusCode != http.StatusNotFound || body.Error.Kind != "not-found" {
		t.Fatalf("launch on unknown device = %d %+v, want 404 not-found", resp.StatusCode, body)
	}
}

// A launch shares the per-device job slot, so it can't race a deploy that
// is still rsyncing the same title.
func TestLaunchWhileDeployingIsBusy(t *testing.T) {
	fc := &fakeClient{deployDelay: 500 * time.Millisecond}
	_, ts := newTestServer(fc, config.Device{Name: "deck-1", Machine: "steamdeck.local"})
	defer ts.Close()

	deploy := doRequest(t, ts, http.MethodPost, "/v1/devices/deck-1/deployments",
		map[string]string{"game_id": "Gridlock", "directory": "/tmp/build"}, testToken)
	_ = deploy.Body.Close()
	if deploy.StatusCode != http.StatusAccepted {
		t.Fatalf("deploy = %d, want 202", deploy.StatusCode)
	}
	resp := doRequest(t, ts, http.MethodPost, "/v1/devices/deck-1/games/Gridlock/launch", nil, testToken)
	body := decodeBody[errorEnvelope](t, resp)
	if resp.StatusCode != http.StatusConflict || body.Error.Kind != "device-busy" {
		t.Fatalf("launch during deploy = %d %+v, want 409 device-busy", resp.StatusCode, body)
	}
}

// Launch is covered by the deploy scope (#103): a read-only key is denied
// and audited, a deploy key is accepted and audited through completion.
func TestLaunchNeedsTheDeployScope(t *testing.T) {
	f := newAuthFixture(t, &fakeClient{})

	readToken, _ := f.key(t, "dashboard", apikey.ScopeRead)
	resp := doRequest(t, f.ts, http.MethodPost, "/v1/devices/deck/games/Gridlock/launch", nil, readToken)
	body := decodeBody[errorEnvelope](t, resp)
	if resp.StatusCode != http.StatusForbidden || body.Error.Kind != "forbidden" {
		t.Fatalf("launch with read-only key = %d %+v, want 403 forbidden", resp.StatusCode, body)
	}
	if e, ok := findEntry(f.log.entries(t), "games.launch", audit.ResultDenied); !ok || e.Device != "deck" {
		t.Fatalf("denied launch entry = %+v (found %v); log:\n%s", e, ok, f.log.String())
	}

	for _, other := range []apikey.Scope{apikey.ScopePair, apikey.ScopeLogsSync, apikey.ScopeJobsCancel, apikey.ScopeDiscover} {
		token, _ := f.key(t, "no-deploy-"+string(other), apikey.ScopeRead, other)
		resp := doRequest(t, f.ts, http.MethodPost, "/v1/devices/deck/games/Gridlock/launch", nil, token)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("launch with %s key = %d, want 403", other, resp.StatusCode)
		}
	}

	deployToken, key := f.key(t, "ci-build", apikey.ScopeRead, apikey.ScopeDeploy)
	resp = doRequest(t, f.ts, http.MethodPost, "/v1/devices/deck/games/Gridlock/launch", nil, deployToken)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("launch with deploy key = %d, want 202", resp.StatusCode)
	}
	accepted := waitForEntry(t, f.log, "games.launch", audit.ResultAccepted)
	if accepted.ActorID != key.ID || accepted.GameID != "Gridlock" || accepted.JobID == "" || accepted.Device != "deck" {
		t.Fatalf("accepted entry = %+v", accepted)
	}
	finished := waitForEntry(t, f.log, "job.finished", "succeeded")
	if finished.JobID != accepted.JobID || finished.Operation != "launch" || finished.ActorID != key.ID {
		t.Fatalf("finished entry = %+v", finished)
	}
}

func TestDeviceScopedKeyCannotLaunchOnOtherDevices(t *testing.T) {
	f := newTwoDeviceFixture(t)
	token := f.deviceKey(t, []string{"lab-1"}, apikey.ScopeRead, apikey.ScopeDeploy)

	resp := doRequest(t, f.ts, http.MethodPost, "/v1/devices/lab-2/games/Gridlock/launch", nil, token)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("launch on lab-2 = %d, want 403", resp.StatusCode)
	}
	resp = doRequest(t, f.ts, http.MethodPost, "/v1/devices/lab-1/games/Gridlock/launch", nil, token)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("launch on lab-1 = %d, want 202", resp.StatusCode)
	}
	if calls := f.srv.client.(*fakeClient).launchCalls(); len(calls) > 1 || (len(calls) == 1 && calls[0].machine != "10.0.0.1") {
		t.Fatalf("launch calls = %+v, want at most one, on lab-1", calls)
	}
}
