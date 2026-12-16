package tui

import (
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
					{Name: "new deck", Address: "192.0.2.9"}, {Name: "-x", Address: "192.0.2.10"}}}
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
			if m.wizard.cursor < 0 || (len(m.wizard.items) > 0 && m.wizard.cursor >= len(m.wizard.items)) {
				t.Fatalf("after %#v: wizard cursor %d with %d items", msg, m.wizard.cursor, len(m.wizard.items))
			}
			_ = m.View()
		}
	})
}
