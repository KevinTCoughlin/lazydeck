package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/kevintcoughlin/lazydeck/internal/client"
	"github.com/kevintcoughlin/lazydeck/internal/config"
)

// Smallest terminal the layout promises to fit: below this the panels
// can't hold their borders and titles.
const minFitWidth, minFitHeight = 40, 16

// checkViewFits fails if the main screen has more lines than the terminal
// or a line wider than it. Bubble Tea drops the top lines of a view taller
// than the terminal (the header goes first) and cuts wide lines, so either
// hides text the user needs, like a delete prompt's "cannot be undone".
// The help and wizard screens are full-screen lists; only their width is
// held to the terminal.
func checkViewFits(t *testing.T, m Model, context string) {
	t.Helper()
	view := m.View()
	lines := strings.Split(view, "\n")
	if m.mode == modeNormal && len(lines) > m.height {
		t.Fatalf("%s: %dx%d terminal, view has %d lines:\n%s", context, m.width, m.height, len(lines), view)
	}
	for i, line := range lines {
		if w := lipgloss.Width(line); w > m.width {
			t.Fatalf("%s: %dx%d terminal, line %d is %d cells wide: %q", context, m.width, m.height, i, w, line)
		}
	}
}

func TestViewFitsTerminal(t *testing.T) {
	long := strings.Repeat("Steam Deck OLED ", 12)
	for _, size := range [][2]int{{40, 16}, {80, 24}, {99, 20}, {100, 16}, {132, 43}, {240, 60}} {
		for _, keys := range [][]string{
			nil,
			{"/", long},
			{"/", long, "enter"},
			{"/", "zzz", "enter"},
			{"d"},
			{"d", "MyGame", "enter", long},
			{"x", long, "enter"},
			{" ", "j", " ", "c"},
			{"?"},
		} {
			m := newLayoutModel(size[0], size[1], long)
			for _, k := range keys {
				m = pressLayoutKey(m, k)
			}
			checkViewFits(t, m, strings.Join(keys, " "))
		}
	}
}

func TestMainPanelsFitVeryNarrowTerminal(t *testing.T) {
	for _, width := range []int{8, 12} {
		m := newLayoutModel(width, 24, "宽字符设备")
		checkViewFits(t, m, "stacked panels")
	}
}

func newLayoutModel(width, height int, longName string) Model {
	cfg := &config.Config{}
	for _, name := range []string{"deck", longName, "宽字符的设备名称宽字符的设备名称宽字符的设备名称", "lab-03"} {
		cfg.Devices = append(cfg.Devices, config.Device{Name: name, Machine: "192.0.2.1", Login: name})
	}
	m := New(&client.Client{PythonDir: "/nonexistent", UVPath: "/nonexistent/uv"}, cfg)
	u, _ := m.Update(tea.WindowSizeMsg{Width: width, Height: height})
	m = u.(Model)
	m.devices[1].busy = true
	m.devices[1].statusMsg = longName
	m.devices[2].lastErr = &client.CLIError{Kind: "unreachable", Message: longName}
	for i := 0; i < 40; i++ {
		m.log = append(m.log, longName)
	}
	return m
}

func pressLayoutKey(m Model, key string) Model {
	var msg tea.KeyMsg
	switch key {
	case "enter":
		msg = tea.KeyMsg{Type: tea.KeyEnter}
	case " ":
		msg = tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}}
	default:
		msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)}
	}
	u, _ := m.Update(msg)
	return u.(Model)
}

// FuzzViewFits renders the main screen at any terminal size from
// minFitWidth x minFitHeight up, with arbitrary device names, statuses and
// prompt input, and checks the view fits the terminal (see checkViewFits).
func FuzzViewFits(f *testing.F) {
	f.Add(uint8(40), uint8(16), "deck", "online", "MyGame", []byte{0, 1, 2})
	f.Add(uint8(60), uint8(0), strings.Repeat("Steam Deck ", 9), "offline / unpaired", "x; rm -rf ~", []byte{4, 2, 5, 3})
	f.Add(uint8(255), uint8(40), "宽字符", "\x1b[31mred", "/home/me/a very long build directory/x86_64", []byte{6, 7, 1})
	f.Fuzz(func(t *testing.T, w, h uint8, name, status, text string, keys []byte) {
		width, height := minFitWidth+int(w), minFitHeight+int(h)%64
		m := newLayoutModel(width, height, name)
		m.devices[0].statusMsg = status
		m.devices[0].busy = len(keys)%2 == 0
		if len(keys) > 32 {
			keys = keys[:32]
		}
		alphabet := []string{"/", "enter", "d", "x", "c", "l", " ", "j", "k", "esc", text, "o"}
		for _, b := range keys {
			m = pressLayoutKey(m, alphabet[int(b)%len(alphabet)])
			checkViewFits(t, m, "fuzz")
		}
	})
}

// FuzzDeviceOutput feeds text a devkit controls (its status, the names
// list-games reports, an operation's error) through the messages that
// carry it into the TUI, and checks every screen still fits the terminal
// and that no control sequence from that text reaches it.
func FuzzDeviceOutput(f *testing.F) {
	f.Add(uint8(0), uint8(0), "gamescope", "SteamOS 3.7", "game1", "exit status 1")
	f.Add(uint8(60), uint8(20), "x\x1b]52;c;cHduZWQ=\x07", "☁\ufe0f☁\ufe0f\xff\xfe", "g\x1b]0;PWNED\x07☁\ufe0f", "uv run failed: signal: killed\nstderr: \x1b]8;;http://x/\x07")
	f.Add(uint8(255), uint8(40), strings.Repeat("宽", 90), "1\ufe0f\u20e3", "\u200d\U0001F468\u200d", "\x9b31m")
	f.Fuzz(func(t *testing.T, w, h uint8, session, osInfo, game, errText string) {
		width, height := minFitWidth+int(w), minFitHeight+int(h)%64
		m := newLayoutModel(width, height, game)
		step := func(msg tea.Msg, context string) {
			u, _ := m.Update(msg)
			m = u.(Model)
			checkViewFits(t, m, context)
			if v := m.View(); hasControl(v) {
				t.Fatalf("%s: view carries a control sequence: %q", context, v)
			}
		}
		id, _ := m.beginOp(0)
		step(statusResultMsg{index: 0, opID: id, msg: "online · session=" + session + " · " + osInfo}, "status")
		id, _ = m.beginOp(0)
		step(listGamesResultMsg{index: 0, opID: id, games: []any{game, map[string]any{"gameid": game}}}, "list-games")
		id, _ = m.beginOp(0)
		step(actionDoneMsg{index: 0, opID: id, action: "deploy " + game, err: &client.CLIError{Kind: "unreachable", Message: errText}}, "deploy")
		id, _ = m.beginOp(3)
		step(statusResultMsg{index: 3, opID: id, err: &client.CLIError{Kind: "script-error", Message: errText}}, "status error")
		m.cursor = 3
		checkViewFits(t, m, "detail")
	})
}
