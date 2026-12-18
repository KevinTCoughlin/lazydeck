package tui

import (
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/kevintcoughlin/lazydeck/internal/client"
	"github.com/kevintcoughlin/lazydeck/internal/config"
)

// fuzzKeys is the alphabet FuzzKeySequence draws from: every bound key,
// prompt editing keys, plain text, and a few keys nothing binds.
var fuzzKeys = []tea.KeyMsg{
	{Type: tea.KeyEnter}, {Type: tea.KeyEsc}, {Type: tea.KeyBackspace},
	{Type: tea.KeyUp}, {Type: tea.KeyDown}, {Type: tea.KeyTab},
	{Type: tea.KeySpace, Runes: []rune{' '}}, {Type: tea.KeyCtrlC},
	{Type: tea.KeyRunes, Runes: []rune("j")}, {Type: tea.KeyRunes, Runes: []rune("k")},
	{Type: tea.KeyRunes, Runes: []rune("/")}, {Type: tea.KeyRunes, Runes: []rune("s")},
	{Type: tea.KeyRunes, Runes: []rune("r")}, {Type: tea.KeyRunes, Runes: []rune("d")},
	{Type: tea.KeyRunes, Runes: []rune("o")}, {Type: tea.KeyRunes, Runes: []rune("l")},
	{Type: tea.KeyRunes, Runes: []rune("x")}, {Type: tea.KeyRunes, Runes: []rune("g")},
	{Type: tea.KeyRunes, Runes: []rune("f")}, {Type: tea.KeyRunes, Runes: []rune("a")},
	{Type: tea.KeyRunes, Runes: []rune("?")}, {Type: tea.KeyRunes, Runes: []rune("y")},
	{Type: tea.KeyRunes, Runes: []rune("n")}, {Type: tea.KeyRunes, Runes: []rune("q")},
	{Type: tea.KeyRunes, Runes: []rune("p")}, {Type: tea.KeyRunes, Runes: []rune("é")},
	{Type: tea.KeyRunes, Runes: []rune("c")},
	{Type: tea.KeyRunes, Runes: []rune("-rf")}, {Type: tea.KeyRunes, Runes: []rune("de")},
}

// FuzzKeySequence drives the model with arbitrary key sequences, window
// sizes and out-of-order async results. Update's commands are never run
// (they would spawn uv), only the model's own state is checked: no panic,
// the cursor and selection stay within the device list, and View renders.
func FuzzKeySequence(f *testing.F) {
	f.Add([]byte{8, 8, 9, 0, 1, 2}, uint8(3))
	f.Add([]byte{10, 255, 254, 9, 0, 21, 0}, uint8(1))
	f.Add([]byte{19, 253, 200, 7, 7, 7}, uint8(0))
	f.Add([]byte{6, 26, 27, 0, 11, 0}, uint8(4))
	f.Add([]byte{28, 27, 0, 250, 1, 1, 28, 0, 250, 3, 2}, uint8(2))
	f.Add([]byte{11, 249, 1, 1, 15, 247, 1, 2, 246, 1, 2, 24, 248, 1, 3, 245, 244, 243}, uint8(3))
	f.Add([]byte{19, 254, 0, 8, 8, 0, 18, 254, 1}, uint8(1)) // wizard: pick the devkit with no address
	cli := &client.Client{PythonDir: "/nonexistent", UVPath: "/nonexistent/uv"}
	f.Fuzz(func(t *testing.T, seq []byte, n uint8) {
		if len(seq) > 400 {
			seq = seq[:400]
		}
		cfg := &config.Config{}
		names := []string{"deck", "deck-2", "Steam Machine", "é\u200bx", ""}
		for i := 0; i < int(n%6); i++ {
			cfg.Devices = append(cfg.Devices, config.Device{Name: names[i%len(names)], Machine: "192.0.2.1"})
		}
		m := New(cli, cfg)
		m.customCmdIndex = map[string]config.CustomCommand{"p": {Key: "p", Name: "ping", Command: "true"}}
		for i := 0; i < len(seq); i++ {
			var msg tea.Msg
			switch b := seq[i]; {
			case b == 255 && i+2 < len(seq):
				msg = tea.WindowSizeMsg{Width: int(seq[i+1]), Height: int(seq[i+2])}
				i += 2
			case b == 254 && i+1 < len(seq):
				msg = discoverResultMsg{forWizard: seq[i+1]%2 == 0, found: []client.DiscoveredDevice{
					{Name: "new deck", Address: "192.0.2.9"}, {Name: "-x", Address: "192.0.2.10"},
					{Name: "v6 only", Port: 32000}}}
				i++
			case b == 253 && i+2 < len(seq):
				msg = actionDoneMsg{index: int(seq[i+1]%8) - 1, opID: uint64(seq[i+2] % 8), action: "deploy g"}
				i += 2
			case b == 252 && i+2 < len(seq):
				msg = statusResultMsg{index: int(seq[i+1]%8) - 1, opID: uint64(seq[i+2] % 8), msg: "online"}
				i += 2
			case b == 250 && i+2 < len(seq):
				shot := &client.Screenshot{Path: "/tmp/shots/deck.png", Bytes: int64(seq[i+2]) << 10}
				var err error
				if seq[i+1]%3 == 0 {
					shot, err = nil, &client.CLIError{Kind: "script-error", Message: "gamescope is not running"}
				}
				msg = screenshotResultMsg{index: int(seq[i+1]%8) - 1, opID: uint64(seq[i+2] % 8), shot: shot, err: err}
				i += 2
			case b == 249 && i+2 < len(seq):
				games := []any{map[string]any{"gameid": "Gridlock"}, "x\x1b[2J", nil, 3.5}[:int(seq[i+2])%5]
				var err error
				if seq[i+1]%4 == 0 {
					games, err = nil, &client.CLIError{Kind: "unreachable", Message: "no route to host"}
				}
				msg = listGamesResultMsg{index: int(seq[i+1]%8) - 1, opID: uint64(seq[i+2] % 8), games: games, err: err}
				i += 2
			case b == 248 && i+2 < len(seq):
				var err error
				if seq[i+1]%3 == 0 {
					err = errors.New("exit status 1")
				}
				output := []string{"", "pong\n", strings.Repeat("ü", 300)}[int(seq[i+2])%3]
				msg = customCmdDoneMsg{index: int(seq[i+1]%8) - 1, opID: uint64(seq[i+2] % 8), name: "ping", output: output, err: err}
				i += 2
			case b == 247 && i+2 < len(seq):
				info := &client.ConnectionInfo{Address: "192.0.2.1", Login: "deck", KeyPath: "/k", KnownHostsPath: "/h h"}
				var err error
				if seq[i+1]%3 == 0 {
					info, err = nil, &client.CLIError{Kind: "unreachable", Message: "could not get the login name"}
				}
				msg = connInfoMsg{index: int(seq[i+1]%8) - 1, opID: uint64(seq[i+2] % 8), info: info, err: err}
				i += 2
			case b == 246 && i+2 < len(seq):
				var err error
				if seq[i+1]%2 == 0 {
					err = errors.New("exit status 255")
				}
				msg = shellExitedMsg{index: int(seq[i+1]%8) - 1, opID: uint64(seq[i+2] % 8), err: err}
				i += 2
			case b == 245:
				msg = autoRefreshTickMsg{}
			case b == 244:
				msg = initialRefreshMsg{}
			case b == 243:
				msg = m.spinner.Tick()
			case b == 251 && i+2 < len(seq):
				msg = tea.MouseMsg{X: int(seq[i+1]), Y: int(seq[i+2]), Action: tea.MouseActionPress, Button: tea.MouseButton(seq[i+1] % 6)}
				i += 2
			default:
				msg = fuzzKeys[int(b)%len(fuzzKeys)]
			}
			updated, _ := m.Update(msg)
			m = updated.(Model)

			vis := m.visibleIndices()
			if m.cursor < 0 || (len(vis) > 0 && m.cursor >= len(vis)) || (len(vis) == 0 && m.cursor != 0) {
				t.Fatalf("after %#v: cursor %d with %d visible devices", msg, m.cursor, len(vis))
			}
			for idx := range m.selected {
				if idx < 0 || idx >= len(m.devices) {
					t.Fatalf("after %#v: selected index %d outside %d devices", msg, idx, len(m.devices))
				}
			}
			for _, idx := range m.promptIndices {
				if idx < 0 || idx >= len(m.devices) {
					t.Fatalf("after %#v: prompt targets index %d outside %d devices", msg, idx, len(m.devices))
				}
			}
			for _, d := range m.devices {
				if d.dev.Machine == "" {
					t.Fatalf("after %#v: device %q was added with no machine", msg, d.dev.Name)
				}
			}
			if m.wizard.cursor < 0 || (len(m.wizard.items) > 0 && m.wizard.cursor >= len(m.wizard.items)) {
				t.Fatalf("after %#v: wizard cursor %d with %d items", msg, m.wizard.cursor, len(m.wizard.items))
			}
			_ = m.View()
		}

		// No device may be left busy once its operation's result is in:
		// answer whatever each one is waiting for and it must be free.
		for i := range m.devices {
			if !m.devices[i].busy {
				continue
			}
			updated, _ := m.Update(statusResultMsg{index: i, opID: m.devices[i].opID, msg: "online"})
			m = updated.(Model)
			if m.devices[i].busy {
				t.Fatalf("device %d is still busy after its operation %d finished", i, m.devices[i].opID)
			}
		}
		if len(m.log) > maxLogEntries {
			t.Fatalf("activity log holds %d lines", len(m.log))
		}
	})
}
