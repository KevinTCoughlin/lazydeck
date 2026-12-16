package tui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/kevintcoughlin/lazydeck/internal/client"
	"github.com/kevintcoughlin/lazydeck/internal/config"
)

// scriptedUV is a stand-in for uv: it answers each cli.py subcommand with the
// reply registered for it (default {"ok":true,"data":null}) and appends the
// subcommand's argv, one invocation per line, to a log the test can read.
// No Python, SSH or device is involved.
type scriptedUV struct {
	cli     *client.Client
	dir     string
	argsLog string
}

func newScriptedUV(t *testing.T, replies map[string]string) *scriptedUV {
	t.Helper()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	dir := t.TempDir()
	py := filepath.Join(dir, "python")
	if err := os.Mkdir(py, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"cli.py", "pyproject.toml", "uv.lock"} {
		if err := os.WriteFile(filepath.Join(py, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for cmd, reply := range replies {
		if err := os.WriteFile(filepath.Join(dir, "reply-"+cmd), []byte(reply), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s := &scriptedUV{dir: dir, argsLog: filepath.Join(dir, "args.log")}
	script := `#!/bin/sh
while [ $# -gt 0 ] && [ "$1" != cli.py ]; do shift; done
shift
echo "$*" >> '` + s.argsLog + `'
reply='` + dir + `/reply-'"$1"
if [ -f "$reply" ]; then cat "$reply"; else echo '{"ok":true,"data":null}'; fi
`
	uv := filepath.Join(dir, "uv")
	if err := os.WriteFile(uv, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	s.cli = &client.Client{PythonDir: py, UVPath: uv, Timeout: 10 * time.Second}
	return s
}

func (s *scriptedUV) calls(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(s.argsLog)
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func modelWith(cli *client.Client, devices ...config.Device) Model {
	return New(cli, &config.Config{Devices: devices})
}

// TestCommandConstructorsRunTheBridge runs each device command's tea.Cmd
// against the scripted uv and checks both the exact cli.py argv and the
// message handed back to Update.
func TestCommandConstructorsRunTheBridge(t *testing.T) {
	dev := config.Device{Name: "deck", Machine: "192.0.2.10", Login: "deck"}
	ctx := context.Background()
	cases := []struct {
		name     string
		replies  map[string]string
		cmd      func(cli *client.Client) tea.Cmd
		wantArgv string
		check    func(t *testing.T, msg tea.Msg)
	}{
		{
			name:     "status online",
			replies:  map[string]string{"status": `{"ok":true,"data":{"session":"gamescope","os":"SteamOS 3.8"}}`},
			cmd:      func(c *client.Client) tea.Cmd { return refreshOneCmd(ctx, c, 0, 7, dev) },
			wantArgv: "status --machine=192.0.2.10 --login=deck",
			check: func(t *testing.T, msg tea.Msg) {
				got := msg.(statusResultMsg)
				if got.err != nil || got.opID != 7 || got.msg != "online · session=gamescope · SteamOS 3.8" {
					t.Errorf("statusResultMsg = %+v", got)
				}
			},
		},
		{
			name:     "status without details",
			replies:  map[string]string{"status": `{"ok":true,"data":{"session":""}}`},
			cmd:      func(c *client.Client) tea.Cmd { return refreshOneCmd(ctx, c, 1, 2, dev) },
			wantArgv: "status --machine=192.0.2.10 --login=deck",
			check: func(t *testing.T, msg tea.Msg) {
				if got := msg.(statusResultMsg); got.msg != "online" || got.index != 1 {
					t.Errorf("statusResultMsg = %+v, want plain online", got)
				}
			},
		},
		{
			name:     "status error",
			replies:  map[string]string{"status": `{"ok":false,"error":"ssh refused","error_kind":"unreachable"}`},
			cmd:      func(c *client.Client) tea.Cmd { return refreshOneCmd(ctx, c, 0, 1, dev) },
			wantArgv: "status --machine=192.0.2.10 --login=deck",
			check: func(t *testing.T, msg tea.Msg) {
				var cliErr *client.CLIError
				if got := msg.(statusResultMsg); !errors.As(got.err, &cliErr) || cliErr.Kind != "unreachable" {
					t.Errorf("statusResultMsg.err = %v, want an unreachable CLIError", got.err)
				}
			},
		},
		{
			name:     "register",
			cmd:      func(c *client.Client) tea.Cmd { return registerCmd(ctx, c, 0, 3, dev) },
			wantArgv: "register --machine=192.0.2.10",
			check: func(t *testing.T, msg tea.Msg) {
				if got := msg.(actionDoneMsg); got.action != "register" || got.err != nil || got.opID != 3 {
					t.Errorf("actionDoneMsg = %+v", got)
				}
			},
		},
		{
			name:     "deploy",
			cmd:      func(c *client.Client) tea.Cmd { return deployCmd(ctx, c, 0, 4, dev, "Game_1", "/tmp/build dir") },
			wantArgv: "deploy --machine=192.0.2.10 --name=Game_1 --directory=/tmp/build dir --login=deck",
			check: func(t *testing.T, msg tea.Msg) {
				if got := msg.(actionDoneMsg); got.action != "deploy Game_1" || got.err != nil {
					t.Errorf("actionDoneMsg = %+v", got)
				}
			},
		},
		{
			name:     "launch",
			cmd:      func(c *client.Client) tea.Cmd { return launchCmd(ctx, c, 0, 10, dev, "Game_1") },
			wantArgv: "launch --machine=192.0.2.10 --name=Game_1 --login=deck",
			check: func(t *testing.T, msg tea.Msg) {
				if got := msg.(actionDoneMsg); got.action != "launch Game_1" || got.err != nil || got.opID != 10 {
					t.Errorf("actionDoneMsg = %+v", got)
				}
			},
		},
		{
			name:     "launch refused",
			replies:  map[string]string{"launch": `{"ok":false,"error":"the Steam client refused to launch 'Game_1': no such game","error_kind":"script-error"}`},
			cmd:      func(c *client.Client) tea.Cmd { return launchCmd(ctx, c, 0, 11, dev, "Game_1") },
			wantArgv: "launch --machine=192.0.2.10 --name=Game_1 --login=deck",
			check: func(t *testing.T, msg tea.Msg) {
				var cliErr *client.CLIError
				if got := msg.(actionDoneMsg); !errors.As(got.err, &cliErr) || cliErr.Kind != "script-error" {
					t.Errorf("actionDoneMsg.err = %v, want a script-error CLIError", got.err)
				}
			},
		},
		{
			name:     "screenshot",
			replies:  map[string]string{"screenshot": `{"ok":true,"data":{"path":"/tmp/shots/deck_20261215-100000.png","bytes":2048}}`},
			cmd:      func(c *client.Client) tea.Cmd { return screenshotCmd(ctx, c, 0, 12, dev, "/tmp/shots") },
			wantArgv: "screenshot --machine=192.0.2.10 --directory=/tmp/shots --prefix=deck --login=deck",
			check: func(t *testing.T, msg tea.Msg) {
				got := msg.(screenshotResultMsg)
				if got.err != nil || got.opID != 12 || got.shot == nil || got.shot.Path != "/tmp/shots/deck_20261215-100000.png" || got.shot.Bytes != 2048 {
					t.Errorf("screenshotResultMsg = %+v", got)
				}
			},
		},
		{
			name:     "screenshot outside Game Mode",
			replies:  map[string]string{"screenshot": `{"ok":false,"error":"gamescope is not running on the device","error_kind":"script-error"}`},
			cmd:      func(c *client.Client) tea.Cmd { return screenshotCmd(ctx, c, 0, 13, dev, "/tmp/shots") },
			wantArgv: "screenshot --machine=192.0.2.10 --directory=/tmp/shots --prefix=deck --login=deck",
			check: func(t *testing.T, msg tea.Msg) {
				var cliErr *client.CLIError
				if got := msg.(screenshotResultMsg); got.shot != nil || !errors.As(got.err, &cliErr) || cliErr.Kind != "script-error" {
					t.Errorf("screenshotResultMsg = %+v, want a script-error CLIError", got)
				}
			},
		},
		{
			name:     "sync-logs failure",
			replies:  map[string]string{"sync-logs": `{"ok":false,"error":"rsync died"}`},
			cmd:      func(c *client.Client) tea.Cmd { return syncLogsCmd(ctx, c, 0, 5, dev, "Game_1", "/tmp/logs") },
			wantArgv: "sync-logs --machine=192.0.2.10 --name=Game_1 --directory=/tmp/logs --login=deck",
			check: func(t *testing.T, msg tea.Msg) {
				got := msg.(actionDoneMsg)
				if got.action != "sync-logs Game_1" || got.err == nil || !strings.Contains(got.err.Error(), "rsync died") {
					t.Errorf("actionDoneMsg = %+v", got)
				}
			},
		},
		{
			name:     "delete",
			cmd:      func(c *client.Client) tea.Cmd { return deleteCmd(ctx, c, 0, 6, dev, "Game_1") },
			wantArgv: "delete --machine=192.0.2.10 --name=Game_1 --login=deck",
			check: func(t *testing.T, msg tea.Msg) {
				if got := msg.(actionDoneMsg); got.action != "delete Game_1" || got.err != nil {
					t.Errorf("actionDoneMsg = %+v", got)
				}
			},
		},
		{
			name:     "list-games",
			replies:  map[string]string{"list-games": `{"ok":true,"data":["A","B"]}`},
			cmd:      func(c *client.Client) tea.Cmd { return listGamesCmd(ctx, c, 0, 8, dev) },
			wantArgv: "list-games --machine=192.0.2.10 --login=deck",
			check: func(t *testing.T, msg tea.Msg) {
				if got := msg.(listGamesResultMsg); len(got.games) != 2 || got.err != nil {
					t.Errorf("listGamesResultMsg = %+v", got)
				}
			},
		},
		{
			name:     "discover",
			replies:  map[string]string{"discover": `{"ok":true,"data":[{"name":"oled","address":"192.0.2.11","port":32000}]}`},
			cmd:      func(c *client.Client) tea.Cmd { return discoverCmd(ctx, c, true) },
			wantArgv: "discover --timeout 4.0",
			check: func(t *testing.T, msg tea.Msg) {
				got := msg.(discoverResultMsg)
				if !got.forWizard || len(got.found) != 1 || got.found[0].Name != "oled" {
					t.Errorf("discoverResultMsg = %+v", got)
				}
			},
		},
		{
			name: "connection-info",
			replies: map[string]string{"connection-info": `{"ok":true,"data":{"address":"192.0.2.10","login":"deck",` +
				`"key_path":"/k","known_hosts_path":"/kh","strict_host_keys":true}}`},
			cmd:      func(c *client.Client) tea.Cmd { return connectionInfoCmd(ctx, c, 0, 9, dev) },
			wantArgv: "connection-info --machine=192.0.2.10 --login=deck",
			check: func(t *testing.T, msg tea.Msg) {
				got := msg.(connInfoMsg)
				if got.err != nil || got.info == nil || got.info.KeyPath != "/k" || !got.info.StrictHostKeys {
					t.Errorf("connInfoMsg = %+v", got)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			uv := newScriptedUV(t, tc.replies)
			msg := tc.cmd(uv.cli)()
			if calls := uv.calls(t); !slices.Equal(calls, []string{tc.wantArgv}) {
				t.Errorf("cli.py calls = %q, want [%q]", calls, tc.wantArgv)
			}
			tc.check(t, msg)
		})
	}
}

// TestRegisterFlowRefreshesStatus drives the model end to end: 'r' starts a
// register, its success logs OK and kicks off a fresh status refresh, and
// that refresh's result lands in the device's status line.
func TestRegisterFlowRefreshesStatus(t *testing.T) {
	uv := newScriptedUV(t, map[string]string{"status": `{"ok":true,"data":{"os":"SteamOS 3.8"}}`})
	m := modelWith(uv.cli, config.Device{Name: "deck", Machine: "192.0.2.10"})

	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	m = updated.(Model)
	if cmd == nil || !m.devices[0].busy {
		t.Fatal("'r' should start a register and mark the device busy")
	}
	updated, cmd = m.Update(cmd())
	m = updated.(Model)
	if last := m.log[len(m.log)-1]; last != "deck: register OK" {
		t.Errorf("log = %q, want register OK", last)
	}
	if cmd == nil || !m.devices[0].busy {
		t.Fatal("a successful register should start a status refresh")
	}
	updated, _ = m.Update(cmd())
	m = updated.(Model)
	if m.devices[0].busy || m.devices[0].statusMsg != "online · SteamOS 3.8" {
		t.Errorf("device = %+v, want idle and online", m.devices[0])
	}
	if got := uv.calls(t); !slices.Equal(got, []string{"register --machine=192.0.2.10", "status --machine=192.0.2.10"}) {
		t.Errorf("cli.py calls = %q", got)
	}
	m.Shutdown()
}

// TestSyncLogsPromptFlow covers 'l': gameid, then directory, then the
// sync-logs command for the cursor's device.
func TestSyncLogsPromptFlow(t *testing.T) {
	uv := newScriptedUV(t, nil)
	m := modelWith(uv.cli, config.Device{Name: "deck", Machine: "192.0.2.10"})
	m = sendKey(m, "l")
	if m.step != promptLogsName {
		t.Fatalf("step = %v after 'l', want promptLogsName", m.step)
	}
	// Enter on an empty value does nothing.
	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.step != promptLogsName || cmd != nil {
		t.Fatalf("empty enter moved the prompt on: step %v", m.step)
	}
	m = typeAndEnter(t, m, "Game_1")
	if m.step != promptLogsDir || m.pendingName != "Game_1" {
		t.Fatalf("step = %v pending %q, want promptLogsDir / Game_1", m.step, m.pendingName)
	}
	if !strings.Contains(m.View(), "local directory to save logs into") {
		t.Error("footer should show the directory prompt")
	}
	m, cmd = typeAndEnterCmd(t, m, "/tmp/logs")
	if m.step != promptNone || cmd == nil {
		t.Fatalf("final enter should close the prompt and run sync-logs")
	}
	updated, refresh := m.Update(cmd())
	m = updated.(Model)
	if refresh == nil {
		t.Fatal("a successful sync-logs should start a status refresh")
	}
	refresh() // the tracked refresh must run, or Shutdown waits for it
	if got := uv.calls(t); len(got) != 2 || got[0] != "sync-logs --machine=192.0.2.10 --name=Game_1 --directory=/tmp/logs" {
		t.Errorf("cli.py calls = %q", got)
	}
	if !slices.Contains(m.log, "deck: sync-logs Game_1 OK") {
		t.Errorf("log = %q, want sync-logs OK", m.log)
	}
	m.Shutdown()
}

// TestLaunchPromptFlow covers 'o': one gameid prompt, then the launch
// command for the cursor's device.
func TestLaunchPromptFlow(t *testing.T) {
	uv := newScriptedUV(t, nil)
	m := modelWith(uv.cli, config.Device{Name: "deck", Machine: "192.0.2.10"})
	m = sendKey(m, "o")
	if m.step != promptLaunchName {
		t.Fatalf("step = %v after 'o', want promptLaunchName", m.step)
	}
	if !strings.Contains(m.View(), "gameid to launch") {
		t.Error("footer should show the launch prompt")
	}
	m, cmd := typeAndEnterCmd(t, m, "Game_1")
	if m.step != promptNone || cmd == nil || !m.devices[0].busy {
		t.Fatalf("enter should close the prompt and start a launch")
	}
	if !slices.Contains(m.log, "launching Game_1 on deck ...") {
		t.Errorf("log = %q, want a launching line", m.log)
	}
	updated, refresh := m.Update(cmd())
	m = updated.(Model)
	if refresh != nil {
		refresh()
	}
	if got := uv.calls(t); len(got) == 0 || got[0] != "launch --machine=192.0.2.10 --name=Game_1" {
		t.Errorf("cli.py calls = %q", got)
	}
	if !slices.Contains(m.log, "deck: launch Game_1 OK") {
		t.Errorf("log = %q, want launch OK", m.log)
	}
	m.Shutdown()
}

// TestScreenshotPromptFlow covers 'c': a directory prompt, the screenshot
// for the cursor's device, the saved path in the log, and the directory
// pre-filled the next time.
func TestScreenshotPromptFlow(t *testing.T) {
	uv := newScriptedUV(t, map[string]string{
		"screenshot": `{"ok":true,"data":{"path":"/tmp/shots/deck_20261215-100000.png","bytes":1536}}`,
	})
	m := modelWith(uv.cli, config.Device{Name: "deck", Machine: "192.0.2.10"})
	m = sendKey(m, "c")
	if m.step != promptScreenshotDir {
		t.Fatalf("step = %v after 'c', want promptScreenshotDir", m.step)
	}
	if m.input.Value() != "" {
		t.Errorf("first prompt value = %q, want empty", m.input.Value())
	}
	if !strings.Contains(m.View(), "local directory to save screenshots into") {
		t.Error("footer should show the screenshot prompt")
	}
	m, cmd := typeAndEnterCmd(t, m, "/tmp/shots")
	if m.step != promptNone || cmd == nil || !m.devices[0].busy {
		t.Fatalf("enter should close the prompt and start a screenshot")
	}
	if !slices.Contains(m.log, "capturing a screenshot of deck ...") {
		t.Errorf("log = %q, want a capturing line", m.log)
	}
	updated, next := m.Update(cmd())
	m = updated.(Model)
	if next != nil {
		t.Error("a screenshot should not trigger a status refresh")
	}
	if m.devices[0].busy {
		t.Error("the device should be idle once the screenshot is saved")
	}
	if got := uv.calls(t); !slices.Equal(got, []string{"screenshot --machine=192.0.2.10 --directory=/tmp/shots --prefix=deck"}) {
		t.Errorf("cli.py calls = %q", got)
	}
	if want := "deck: screenshot saved to /tmp/shots/deck_20261215-100000.png (1.5 KB)"; !slices.Contains(m.log, want) {
		t.Errorf("log = %q, want %q", m.log, want)
	}

	// The next capture offers the same directory, so it is just c, enter.
	m = sendKey(m, "c")
	if got := m.input.Value(); got != "/tmp/shots" {
		t.Fatalf("second prompt value = %q, want the last directory", got)
	}
	m, cmd = typeAndEnterCmd(t, m, "")
	if cmd == nil || !m.devices[0].busy {
		t.Fatal("enter on the pre-filled directory should start a screenshot")
	}
	m.Update(cmd())
	m.Shutdown()
}

func TestScreenshotFailureIsLogged(t *testing.T) {
	m := newTestModel(t, 1)
	id, _ := m.beginOp(0)
	updated, cmd := m.Update(screenshotResultMsg{index: 0, opID: id, err: &client.CLIError{Kind: "script-error", Message: "gamescope is not running"}})
	m = updated.(Model)
	if cmd != nil || m.devices[0].busy {
		t.Errorf("failure: cmd=%v busy=%v, want no follow-up and an idle device", cmd != nil, m.devices[0].busy)
	}
	if last := m.log[len(m.log)-1]; !strings.HasSuffix(last, ": screenshot FAILED: gamescope is not running") {
		t.Errorf("log = %q", m.log)
	}
	// A stale result (another op now owns the device) changes nothing.
	id, _ = m.beginOp(0)
	updated, _ = m.Update(screenshotResultMsg{index: 0, opID: id - 1, shot: &client.Screenshot{Path: "/x.png"}})
	if got := updated.(Model); !got.devices[0].busy || len(got.log) != len(m.log) {
		t.Error("a stale screenshot result must not finish the newer operation or log")
	}
}

func TestScreenshotEscKeepsLastDirectory(t *testing.T) {
	m := newTestModel(t, 1)
	m.screenshotDir = "~/shots"
	m = sendKey(m, "c")
	m = sendKey(m, "esc")
	if m.step != promptNone || m.devices[0].busy {
		t.Fatal("esc should cancel the screenshot prompt without starting anything")
	}
	if m.screenshotDir != "~/shots" {
		t.Errorf("screenshotDir = %q after esc, want it unchanged", m.screenshotDir)
	}
}

func TestFormatBytes(t *testing.T) {
	for n, want := range map[int64]string{
		-1: "0 B", 0: "0 B", 1023: "1023 B", 1024: "1.0 KB", 1536: "1.5 KB",
		5 << 20: "5.0 MB", 3 << 30: "3.0 GB", 1 << 50: "1024.0 TB",
	} {
		if got := formatBytes(n); got != want {
			t.Errorf("formatBytes(%d) = %q, want %q", n, got, want)
		}
	}
}

// TestScreenshotKeyIsReserved: a custom command bound to 'c' must not
// shadow the built-in screenshot.
func TestScreenshotKeyIsReserved(t *testing.T) {
	if !reservedKeys["c"] {
		t.Fatal("'c' (screenshot) should be a reserved key")
	}
}

// TestLaunchKeyIsReserved: a custom command bound to 'o' must not shadow
// the built-in launch.
func TestLaunchKeyIsReserved(t *testing.T) {
	if !reservedKeys["o"] {
		t.Fatal("'o' (launch) should be a reserved key")
	}
}

func typeAndEnterCmd(t *testing.T, m Model, value string) (Model, tea.Cmd) {
	t.Helper()
	for _, r := range value {
		m = sendKey(m, string(r))
	}
	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	return updated.(Model), cmd
}

func typeAndEnter(t *testing.T, m Model, value string) Model {
	t.Helper()
	m, _ = typeAndEnterCmd(t, m, value)
	return m
}

// TestBatchPromptsSkipBusyDevices: logs and delete batches skip a device
// that is already running something, and say so.
func TestBatchPromptsSkipBusyDevices(t *testing.T) {
	for _, tc := range []struct {
		key, wantLog string
		finish       func(t *testing.T, m Model) Model
	}{
		{"l", "b is busy; skipping sync-logs", func(t *testing.T, m Model) Model {
			return typeAndEnter(t, typeAndEnter(t, m, "g"), "/tmp/logs")
		}},
		{"o", "b is busy; skipping launch", func(t *testing.T, m Model) Model {
			return typeAndEnter(t, m, "g")
		}},
		{"c", "b is busy; skipping screenshot", func(t *testing.T, m Model) Model {
			return typeAndEnter(t, m, "/tmp/shots")
		}},
		{"x", "b is busy; skipping delete", func(t *testing.T, m Model) Model {
			m = typeAndEnter(t, m, "g")
			return sendKey(m, "Y")
		}},
	} {
		t.Run(tc.key, func(t *testing.T) {
			m := newTestModelNamed(t, "a", "b")
			m = sendKey(m, " ")
			m = sendKey(m, "j")
			m = sendKey(m, " ")
			m.devices[1].busy = true
			m = sendKey(m, tc.key)
			m = tc.finish(t, m)
			if !slices.Contains(m.log, tc.wantLog) {
				t.Errorf("log = %q, want %q", m.log, tc.wantLog)
			}
			if !m.devices[0].busy {
				t.Error("the idle selected device should have started")
			}
			if len(m.selected) != 0 {
				t.Error("selection should clear after a batch fires")
			}
		})
	}
}

// TestKeysWithNoDevicesAreNoOps: every device action is a no-op on an empty
// fleet, rather than indexing past the end.
func TestKeysWithNoDevicesAreNoOps(t *testing.T) {
	m := newTestModel(t, 0)
	for _, key := range []string{"s", "r", " ", "d", "o", "l", "x", "c", "g"} {
		updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
		got := updated.(Model)
		if cmd != nil || got.step != promptNone || len(got.log) != 0 {
			t.Errorf("key %q on an empty fleet: cmd=%v step=%v log=%q", key, cmd != nil, got.step, got.log)
		}
	}
	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil || len(updated.(Model).log) != 0 {
		t.Error("enter on an empty fleet should do nothing")
	}
	if !strings.Contains(m.View(), "No devices configured.") || !strings.Contains(m.View(), "No device selected.") {
		t.Errorf("empty-fleet view missing placeholders:\n%s", m.View())
	}
}

func TestBusyDeviceKeysLogAndIgnore(t *testing.T) {
	for _, tc := range []struct {
		key  tea.KeyMsg
		want string
	}{
		{tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")}, "dev is busy; ignoring register"},
		{tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("g")}, "dev is busy; ignoring list-games"},
		{tea.KeyMsg{Type: tea.KeyEnter}, "dev is busy; ignoring shell"},
	} {
		m := newTestModel(t, 1)
		m.devices[0].busy = true
		updated, cmd := m.Update(tc.key)
		got := updated.(Model)
		if cmd != nil || got.log[len(got.log)-1] != tc.want {
			t.Errorf("%s on a busy device: cmd=%v log=%q, want %q", tc.key, cmd != nil, got.log, tc.want)
		}
	}
}

func TestDiscoverKeyLogsAndRuns(t *testing.T) {
	uv := newScriptedUV(t, map[string]string{"discover": `{"ok":true,"data":[]}`})
	m := modelWith(uv.cli)
	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("f")})
	m = updated.(Model)
	if cmd == nil || !strings.Contains(m.log[len(m.log)-1], "discovering devkits") {
		t.Fatalf("'f' should log and start discover; log %q", m.log)
	}
	updated, _ = m.Update(cmd())
	m = updated.(Model)
	if m.log[len(m.log)-1] != "discover: no devkits announced themselves on the LAN" {
		t.Errorf("log = %q", m.log)
	}
	m.Shutdown()
}

func TestListGamesKeyEndToEnd(t *testing.T) {
	uv := newScriptedUV(t, map[string]string{"list-games": `{"ok":true,"data":["Hollow_Grove","Tidepool"]}`})
	m := modelWith(uv.cli, config.Device{Name: "deck", Machine: "192.0.2.10"})
	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("g")})
	m = updated.(Model)
	updated, _ = m.Update(cmd())
	m = updated.(Model)
	want := []string{"listing games on deck ...", "deck: 2 game(s):", "  - Hollow_Grove", "  - Tidepool"}
	if !slices.Equal(m.log, want) {
		t.Errorf("log = %q, want %q", m.log, want)
	}
	if m.devices[0].busy {
		t.Error("device should be idle after list-games finishes")
	}
	m.Shutdown()
}

// TestShellKeyResolvesConnectionThenExecs: enter resolves connection info
// and, on success, hands Bubble Tea an exec command while the device stays
// busy until the shell exits.
func TestShellKeyResolvesConnectionThenExecs(t *testing.T) {
	uv := newScriptedUV(t, map[string]string{"connection-info": `{"ok":true,"data":{"address":"192.0.2.10","login":"deck",` +
		`"key_path":"/dev/null","known_hosts_path":"/dev/null","strict_host_keys":false}}`})
	m := modelWith(uv.cli, config.Device{Name: "deck", Machine: "192.0.2.10"})
	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.log[len(m.log)-1] != "opening remote shell to deck ..." {
		t.Errorf("log = %q", m.log)
	}
	updated, execCmd := m.Update(cmd())
	m = updated.(Model)
	if execCmd == nil {
		t.Fatal("resolved connection info should return an exec command")
	}
	if !m.devices[0].busy {
		t.Error("device should stay busy while the shell runs")
	}
	m.Shutdown()
}
