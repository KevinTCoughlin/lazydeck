package mcp

import (
	"net/http/httptest"
	"strings"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kevintcoughlin/lazydeck/internal/client"
	"github.com/kevintcoughlin/lazydeck/internal/config"
	"github.com/kevintcoughlin/lazydeck/internal/fixture"
	"github.com/kevintcoughlin/lazydeck/internal/mcpapi"
	"github.com/kevintcoughlin/lazydeck/internal/server"
)

// serveSession connects an MCP client to the real `lazydeck serve`
// handler, backed by the fixture devkit client instead of a device.
func serveSession(t *testing.T, fc *fixture.Client) *sdkmcp.ClientSession {
	t.Helper()
	s, err := server.New(fc, &config.Config{Devices: []config.Device{{Name: "deck", Machine: "deck.local"}}}, "tok")
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return connectedClient(t, mcpapi.New(ts.URL, "tok"), true)
}

func TestLaunchGameTool_ThroughServe(t *testing.T) {
	cases := []struct {
		name      string
		fc        *fixture.Client
		gameID    string
		wantError bool
		wantText  []string
	}{
		{name: "steam accepts", fc: &fixture.Client{}, gameID: "Gridlock",
			wantText: []string{`"operation": "launch"`, `"status": "succeeded"`}},
		{name: "steam refuses", gameID: "Gridlock",
			fc:       &fixture.Client{LaunchErr: &client.CLIError{Kind: "script-error", Message: "the Steam client refused to launch 'Gridlock'"}},
			wantText: []string{`"status": "failed"`, `"kind": "script-error"`, "refused to launch"}},
		{name: "dash rejected before a job", fc: &fixture.Client{}, gameID: "my-game", wantError: true,
			wantText: []string{"invalid-input", "must not contain '-'"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			session := serveSession(t, tc.fc)

			text, isErr := callTool(t, session, "launch_game", map[string]any{"device_id": "deck", "game_id": tc.gameID})
			if isErr != tc.wantError {
				t.Fatalf("IsError = %v, want %v: %s", isErr, tc.wantError, text)
			}
			for _, want := range tc.wantText {
				if !strings.Contains(text, want) {
					t.Errorf("result %q does not contain %q", text, want)
				}
			}
		})
	}
}

func TestStopGameTool_ThroughServeIsUnsupported(t *testing.T) {
	session := serveSession(t, &fixture.Client{})

	text, isErr := callTool(t, session, "stop_game", map[string]any{"device_id": "deck", "game_id": "Gridlock"})
	if !isErr || !strings.HasPrefix(text, "unsupported: ") || !strings.Contains(text, "Steam UI") {
		t.Fatalf("stop_game = %q (IsError %v), want an unsupported error pointing at the Steam UI", text, isErr)
	}
}
