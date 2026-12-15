package mcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kevintcoughlin/lazydeck/internal/mcpapi"
)

// recordedRequest is what the fake /v1 server saw for one call.
type recordedRequest struct {
	method string
	path   string
	body   map[string]any
}

// routeServer answers every request with the canned JSON registered for
// "METHOD /path", and records each request so a test can assert the exact
// route a tool hit. Unregistered routes fail the test.
type routeServer struct {
	mu       sync.Mutex
	routes   map[string]string
	requests []recordedRequest
}

func (rs *routeServer) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var body map[string]any
		if len(data) > 0 {
			if err := json.Unmarshal(data, &body); err != nil {
				t.Errorf("request body for %s %s is not JSON: %v", r.Method, r.URL.Path, err)
			}
		}
		key := r.Method + " " + r.URL.EscapedPath()
		rs.mu.Lock()
		rs.requests = append(rs.requests, recordedRequest{method: r.Method, path: r.URL.EscapedPath(), body: body})
		reply, ok := rs.routes[key]
		rs.mu.Unlock()
		if !ok {
			t.Errorf("unexpected request %s", key)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, reply)
	}
}

func (rs *routeServer) first() recordedRequest {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if len(rs.requests) == 0 {
		return recordedRequest{}
	}
	return rs.requests[0]
}

const succeededJob = `{"job":{"id":"job-1","device_id":"deck 1","operation":"deploy","status":"succeeded"}}`

func callTool(t *testing.T, session *sdkmcp.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := session.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool(%s): %v", name, err)
	}
	if len(res.Content) != 1 {
		t.Fatalf("CallTool(%s) returned %d content items, want 1", name, len(res.Content))
	}
	text, ok := res.Content[0].(*sdkmcp.TextContent)
	if !ok {
		t.Fatalf("CallTool(%s) content = %T, want *TextContent", name, res.Content[0])
	}
	return text.Text, res.IsError
}

// TestEveryToolHitsItsRoute calls each registered tool once against a fake
// /v1 server and checks the HTTP method, the escaped path (device ids with
// spaces or slashes must not change the route), the forwarded body, and that
// the tool's text result carries the server's answer.
func TestEveryToolHitsItsRoute(t *testing.T) {
	cases := []struct {
		tool       string
		args       map[string]any
		route      string
		reply      string
		wantBody   map[string]any
		wantInText string
	}{
		{tool: "health", route: "GET /v1/health", reply: `{"status":"ok","api_version":"v1"}`, wantInText: `"api_version": "v1"`},
		{tool: "get_capabilities", route: "GET /v1/capabilities", reply: `{"launch":false}`, wantInText: `"launch": false`},
		{tool: "discover_devices", route: "POST /v1/devices/discover", reply: `{"devices":[{"name":"oled"}]}`,
			wantBody: map[string]any{"timeout_seconds": 5.0}, wantInText: `"oled"`},
		{tool: "device_status", args: map[string]any{"device_id": "deck 1"}, route: "GET /v1/devices/deck%201/status",
			reply: `{"session":"gamescope"}`, wantInText: "gamescope"},
		{tool: "list_games", args: map[string]any{"device_id": "a/b"}, route: "GET /v1/devices/a%2Fb/games",
			reply: `{"games":["Tidepool"]}`, wantInText: `"games"`},
		{tool: "get_job", args: map[string]any{"job_id": "job-1"}, route: "GET /v1/jobs/job-1",
			reply: succeededJob, wantInText: `"succeeded"`},
		{tool: "pair_device", args: map[string]any{"device_id": "deck 1"}, route: "POST /v1/devices/deck%201/pair",
			reply: `{"paired":true}`, wantInText: `"paired": true`},
		{tool: "cancel_job", args: map[string]any{"job_id": "job-1"}, route: "DELETE /v1/jobs/job-1",
			reply: `{"job":{"id":"job-1","status":"cancelled"}}`, wantInText: `"cancelled"`},
		{tool: "launch_game", args: map[string]any{"device_id": "deck 1", "game_id": "Grid.lock_2"},
			route: "POST /v1/devices/deck%201/games/Grid.lock_2/launch", reply: succeededJob, wantInText: `"succeeded"`},
		{tool: "stop_game", args: map[string]any{"device_id": "deck", "game_id": "g"},
			route: "POST /v1/devices/deck/games/g/stop", reply: `{"ok":true}`, wantInText: `"ok": true`},
		{tool: "sync_logs", args: map[string]any{"device_id": "deck 1", "directory": "/tmp/logs"},
			route: "POST /v1/devices/deck%201/logs/sync", reply: succeededJob,
			wantBody: map[string]any{"game_id": "", "directory": "/tmp/logs"}, wantInText: `"job-1"`},
	}
	for _, tc := range cases {
		t.Run(tc.tool, func(t *testing.T) {
			rs := &routeServer{routes: map[string]string{
				tc.route: tc.reply,
				// deploy/sync_logs/launch_game poll the job once after the POST.
				"GET /v1/jobs/job-1": succeededJob,
			}}
			ts := httptest.NewServer(rs.handler(t))
			t.Cleanup(ts.Close)
			session := connectedClient(t, mcpapi.New(ts.URL, "tok"), true)

			text, isErr := callTool(t, session, tc.tool, tc.args)
			if isErr {
				t.Fatalf("%s returned a tool error: %s", tc.tool, text)
			}
			got := rs.first()
			if got.method+" "+got.path != tc.route {
				t.Errorf("first request = %s %s, want %s", got.method, got.path, tc.route)
			}
			for k, want := range tc.wantBody {
				if got.body[k] != want {
					t.Errorf("body[%q] = %#v, want %#v (body %v)", k, got.body[k], want, got.body)
				}
			}
			if !strings.Contains(text, tc.wantInText) {
				t.Errorf("result %q does not contain %q", text, tc.wantInText)
			}
		})
	}
}

// TestEveryToolSurfacesAPIErrors checks that a /v1 error envelope reaches
// the agent as an IsError tool result naming the error kind, for every
// tool, rather than as a protocol error or a success.
func TestEveryToolSurfacesAPIErrors(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":{"kind":"not-found","message":"no such thing"}}`)
	}))
	t.Cleanup(ts.Close)
	session := connectedClient(t, mcpapi.New(ts.URL, "tok"), true)

	device := map[string]any{"device_id": "d"}
	job := map[string]any{"job_id": "j"}
	game := map[string]any{"device_id": "d", "game_id": "g"}
	toolArgs := map[string]map[string]any{
		"health": nil, "get_capabilities": nil, "list_devices": nil, "discover_devices": nil,
		"device_status": device, "list_games": device, "pair_device": device,
		"get_job": job, "cancel_job": job,
		"launch_game": game, "stop_game": game,
		"deploy":    {"device_id": "d", "game_id": "g", "directory": "/x"},
		"sync_logs": {"device_id": "d", "directory": "/x"},
	}
	for tool, args := range toolArgs {
		t.Run(tool, func(t *testing.T) {
			text, isErr := callTool(t, session, tool, args)
			if !isErr {
				t.Fatalf("%s: want IsError for a 404, got %q", tool, text)
			}
			if text != "not-found: no such thing" {
				t.Errorf("%s: error text = %q, want %q", tool, text, "not-found: no such thing")
			}
		})
	}
}

// TestToolAPIErrorNonAPIError covers the transport-error branch: an error
// that isn't an *mcpapi.APIError is reported verbatim.
func TestToolAPIErrorNonAPIError(t *testing.T) {
	session := connectedClient(t, mcpapi.New("http://127.0.0.1:1", "tok"), false)
	text, isErr := callTool(t, session, "health", nil)
	if !isErr {
		t.Fatalf("want IsError when serve is unreachable, got %q", text)
	}
	if !strings.Contains(text, "calling lazydeck serve") {
		t.Errorf("error text %q does not explain the failed call", text)
	}
}

func TestToolJSONResultEncodingError(t *testing.T) {
	res, structured, err := toolJSONResult(map[string]any{"bad": make(chan int)})
	if err == nil {
		t.Fatalf("want an encoding error for an unencodable value, got result %+v", res)
	}
	if res != nil || structured != nil {
		t.Errorf("want nil result on error, got %+v / %+v", res, structured)
	}
}

// TestDiscoverDevicesTimeoutDefaults checks the timeout_seconds the tool
// forwards: omitted or non-positive values default to 5s, in-range values
// pass through, and larger ones clamp to the server's max.
func TestDiscoverDevicesTimeoutDefaults(t *testing.T) {
	cases := []struct {
		name string
		args map[string]any
		want float64
	}{
		{"omitted", nil, 5},
		{"zero", map[string]any{"timeout_seconds": 0.0}, 5},
		{"negative", map[string]any{"timeout_seconds": -3.0}, 5},
		{"in range", map[string]any{"timeout_seconds": 12.5}, 12.5},
		{"max", map[string]any{"timeout_seconds": 300.0}, 300},
		{"over max", map[string]any{"timeout_seconds": 301.0}, 300},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rs := &routeServer{routes: map[string]string{"POST /v1/devices/discover": `{"devices":[]}`}}
			ts := httptest.NewServer(rs.handler(t))
			t.Cleanup(ts.Close)
			session := connectedClient(t, mcpapi.New(ts.URL, "tok"), false)

			if text, isErr := callTool(t, session, "discover_devices", tc.args); isErr {
				t.Fatalf("discover_devices: %s", text)
			}
			if got := rs.first().body["timeout_seconds"]; got != tc.want {
				t.Errorf("timeout_seconds = %v, want %v", got, tc.want)
			}
		})
	}
}

// jobSequenceServer answers GET /v1/jobs/{id} with each status in turn,
// repeating the last one.
func jobSequenceServer(t *testing.T, statuses ...string) (*mcpapi.Client, *int) {
	t.Helper()
	var mu sync.Mutex
	calls := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		status := statuses[min(calls, len(statuses)-1)]
		calls++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"job": mcpapi.Job{ID: "job-7", Status: status}})
	}))
	t.Cleanup(ts.Close)
	return mcpapi.New(ts.URL, "tok"), &calls
}

func resultJob(t *testing.T, res *sdkmcp.CallToolResult) mcpapi.Job {
	t.Helper()
	if res.IsError {
		t.Fatalf("unexpected tool error: %+v", res.Content)
	}
	var out struct {
		Job mcpapi.Job `json:"job"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].(*sdkmcp.TextContent).Text), &out); err != nil {
		t.Fatalf("decoding tool result: %v", err)
	}
	return out.Job
}

func TestWaitAndResultPollsUntilTerminal(t *testing.T) {
	cli, calls := jobSequenceServer(t, "queued", "running", "succeeded")
	res, _, err := waitAndResultEvery(t.Context(), cli, mcpapi.Job{ID: "job-7", Status: "queued"}, 5*time.Second, time.Millisecond)
	if err != nil {
		t.Fatalf("waitAndResult: %v", err)
	}
	if job := resultJob(t, res); job.Status != "succeeded" {
		t.Errorf("final status = %q, want succeeded", job.Status)
	}
	if *calls != 3 {
		t.Errorf("polled %d times, want 3", *calls)
	}
}

// TestWaitAndResultTimeoutReportsRunningJob: hitting the tool's own timeout
// between polls is "still running", not a tool error. The poll interval is
// far longer than the timeout so the deadline always lands after the first
// GET returns, even on a slow CI runner.
func TestWaitAndResultTimeoutReportsRunningJob(t *testing.T) {
	cli, calls := jobSequenceServer(t, "running")
	res, _, err := waitAndResultEvery(t.Context(), cli, mcpapi.Job{ID: "job-7", Status: "queued"}, 2*time.Second, time.Minute)
	if err != nil {
		t.Fatalf("waitAndResult: %v", err)
	}
	job := resultJob(t, res)
	if job.ID != "job-7" || job.Status != "running" {
		t.Errorf("job = %+v, want job-7 running", job)
	}
	if *calls != 1 {
		t.Errorf("polled %d times, want 1", *calls)
	}
}

// TestWaitAndResultTimeoutDuringPollKeepsJobID: the deploy/sync_logs tools
// promise to return the job id regardless. If the deadline fires while a
// GET /v1/jobs/{id} is in flight, the result must still carry the job id the
// POST returned, so the agent can keep polling with get_job.
func TestWaitAndResultTimeoutDuringPollKeepsJobID(t *testing.T) {
	release := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(func() { close(release); ts.Close() })
	cli := mcpapi.New(ts.URL, "tok")

	res, _, err := waitAndResultEvery(t.Context(), cli, mcpapi.Job{ID: "job-9", Status: "queued"}, 50*time.Millisecond, time.Second)
	if err != nil {
		t.Fatalf("waitAndResult: %v", err)
	}
	if job := resultJob(t, res); job.ID != "job-9" {
		t.Errorf("job id = %q, want job-9 (the id must survive a timeout mid-poll)", job.ID)
	}
}

func TestWaitAndResultCallerCancelIsToolError(t *testing.T) {
	cli, _ := jobSequenceServer(t, "running")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	res, _, err := waitAndResultEvery(ctx, cli, mcpapi.Job{ID: "job-7"}, time.Second, time.Millisecond)
	if err != nil {
		t.Fatalf("waitAndResult: %v", err)
	}
	if !res.IsError {
		t.Errorf("want a tool error when the caller cancels, got %+v", res.Content)
	}
}
