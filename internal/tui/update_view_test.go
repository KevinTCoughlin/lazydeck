package tui

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/kevintcoughlin/lazydeck/internal/client"
	"github.com/kevintcoughlin/lazydeck/internal/config"
)

func update(t *testing.T, m Model, msg tea.Msg) (Model, tea.Cmd) {
	t.Helper()
	updated, cmd := m.Update(msg)
	return updated.(Model), cmd
}

func lastLog(m Model) string {
	if len(m.log) == 0 {
		return ""
	}
	return m.log[len(m.log)-1]
}

// TestResultMessagesLogOutcome checks the activity-log line each async
// completion produces and that it frees the device.
func TestResultMessagesLogOutcome(t *testing.T) {
	cases := []struct {
		name string
		msg  func(opID uint64) tea.Msg
		want []string
	}{
		{"custom ok, no output", func(id uint64) tea.Msg { return customCmdDoneMsg{opID: id, name: "uptime"} },
			[]string{"dev: uptime OK"}},
		{"custom ok, output", func(id uint64) tea.Msg {
			return customCmdDoneMsg{opID: id, name: "uptime", output: "  up 3 days\n"}
		}, []string{"dev: uptime: up 3 days"}},
		{"custom failed, output", func(id uint64) tea.Msg {
			return customCmdDoneMsg{opID: id, name: "uptime", output: "denied", err: errFake{}}
		}, []string{"dev: uptime FAILED: boom: denied"}},
		{"custom failed, no output", func(id uint64) tea.Msg {
			return customCmdDoneMsg{opID: id, name: "uptime", err: errFake{}}
		}, []string{"dev: uptime FAILED: boom"}},
		{"action failed", func(id uint64) tea.Msg { return actionDoneMsg{opID: id, action: "deploy g", err: errFake{}} },
			[]string{"dev: deploy g FAILED: boom"}},
		{"shell exited with error", func(id uint64) tea.Msg { return shellExitedMsg{opID: id, err: errFake{}} },
			[]string{"dev: shell exited: boom"}},
		{"shell closed", func(id uint64) tea.Msg { return shellExitedMsg{opID: id} },
			[]string{"dev: shell closed"}},
		{"list-games failed", func(id uint64) tea.Msg { return listGamesResultMsg{opID: id, err: errFake{}} },
			[]string{"dev: list-games FAILED: boom"}},
		{"no games", func(id uint64) tea.Msg { return listGamesResultMsg{opID: id, games: []any{}} },
			[]string{"dev: no games deployed"}},
		{"conn info failed", func(id uint64) tea.Msg { return connInfoMsg{opID: id, err: errFake{}} },
			[]string{"dev: could not resolve ssh connection: boom"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newTestModel(t, 1)
			id, ok := m.beginOp(0)
			if !ok {
				t.Fatal("beginOp failed")
			}
			m, _ = update(t, m, tc.msg(id))
			if !slices.Equal(m.log, tc.want) {
				t.Errorf("log = %q, want %q", m.log, tc.want)
			}
			if m.devices[0].busy {
				t.Error("device still busy after its operation finished")
			}
		})
	}
}

func TestCustomCommandOutputTruncatedInLog(t *testing.T) {
	m := newTestModel(t, 1)
	id, _ := m.beginOp(0)
	m, _ = update(t, m, customCmdDoneMsg{opID: id, name: "dump", output: strings.Repeat("x", 500)})
	if want := "dev: dump: " + strings.Repeat("x", 200) + "…"; lastLog(m) != want {
		t.Errorf("log line has %d bytes, want the output cut to 200 plus an ellipsis", len(lastLog(m)))
	}
}

// TestStaleResultMessagesAreIgnored: a completion for a superseded op or an
// out-of-range device must neither log nor change state.
func TestStaleResultMessagesAreIgnored(t *testing.T) {
	msgs := []tea.Msg{
		customCmdDoneMsg{opID: 99, name: "x"},
		shellExitedMsg{opID: 99},
		listGamesResultMsg{opID: 99},
		connInfoMsg{opID: 99, err: errFake{}},
		connInfoMsg{index: 5, opID: 1},
		connInfoMsg{index: -1, opID: 1},
		actionDoneMsg{index: 3, opID: 1},
		statusResultMsg{index: -1, opID: 1},
	}
	for _, msg := range msgs {
		m := newTestModel(t, 1)
		id, _ := m.beginOp(0)
		m, cmd := update(t, m, msg)
		if cmd != nil || len(m.log) != 0 || !m.devices[0].busy || m.devices[0].opID != id {
			t.Errorf("%T%+v changed state: cmd=%v log=%q device=%+v", msg, msg, cmd != nil, m.log, m.devices[0])
		}
	}
}

func TestDiscoverResultOutsideWizard(t *testing.T) {
	cases := []struct {
		name string
		msg  discoverResultMsg
		want []string
	}{
		{"error", discoverResultMsg{err: errFake{}}, []string{"discover FAILED: boom"}},
		{"none", discoverResultMsg{}, []string{"discover: no devkits announced themselves on the LAN"}},
		{"found", discoverResultMsg{found: []client.DiscoveredDevice{
			{Name: "oled", Address: "192.0.2.11", Port: 32000},
			{Name: "lcd", Address: "192.0.2.12", Port: 32000},
		}}, []string{
			`discover: found "oled" at 192.0.2.11:32000 — add it to devices.toml`,
			`discover: found "lcd" at 192.0.2.12:32000 — add it to devices.toml`,
		}},
	}
	for _, tc := range cases {
		m, _ := update(t, newTestModel(t, 0), tc.msg)
		if !slices.Equal(m.log, tc.want) {
			t.Errorf("%s: log = %q, want %q", tc.name, m.log, tc.want)
		}
	}
}

func TestInitAndRefreshTriggers(t *testing.T) {
	cli := newTestModel(t, 0).cli
	empty := New(cli, &config.Config{})
	if empty.Init() == nil {
		t.Error("Init should always start the spinner")
	}
	m := New(cli, &config.Config{RefreshIntervalSeconds: 30, Devices: []config.Device{{Name: "a", Machine: "1.2.3.4"}}})
	if m.refreshInterval != 30*time.Second {
		t.Errorf("refreshInterval = %v, want 30s", m.refreshInterval)
	}
	batch, ok := m.Init()().(tea.BatchMsg)
	if !ok || len(batch) != 3 {
		t.Fatalf("Init with devices + interval = %T (len %d), want a batch of spinner, initial refresh and auto-refresh", batch, len(batch))
	}

	// The initial refresh starts one op per device, but not on an empty
	// fleet or while a device is busy.
	if _, cmd := update(t, empty, initialRefreshMsg{}); cmd != nil {
		t.Error("initial refresh on an empty fleet should do nothing")
	}
	busy := newTestModel(t, 2)
	busy.devices[1].busy = true
	if got, cmd := update(t, busy, initialRefreshMsg{}); cmd != nil || got.devices[0].busy {
		t.Error("initial refresh should wait while any device is busy")
	}
	got, cmd := update(t, newTestModel(t, 2), initialRefreshMsg{})
	if cmd == nil || !got.devices[0].busy || !got.devices[1].busy {
		t.Error("initial refresh should mark every device busy")
	}
	got.gate.cancel()
}

func TestWindowSizeAndSpinnerTick(t *testing.T) {
	m := newTestModel(t, 1)
	m, cmd := update(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})
	if m.width != 80 || m.height != 24 || cmd != nil {
		t.Errorf("size = %dx%d, want 80x24", m.width, m.height)
	}
	if _, cmd := update(t, m, m.spinner.Tick()); cmd == nil {
		t.Error("a spinner tick should schedule the next tick")
	}
	if _, cmd := update(t, m, struct{}{}); cmd != nil {
		t.Error("an unknown message should be ignored")
	}
}

// TestFilterInputKeys covers the '/' editor: typing narrows live, arrows
// move inside the narrowed list, enter keeps the filter, esc (while editing
// or after) clears it.
func TestFilterInputKeys(t *testing.T) {
	m := newTestModelNamed(t, "alpha", "beta", "alfalfa")
	m = sendKey(m, "/")
	if !m.filterEditing || !strings.Contains(m.headerView(), "/") {
		t.Fatal("'/' should open the filter editor")
	}
	m = sendKey(m, "a")
	m = sendKey(m, "l")
	if got := m.visibleIndices(); !slices.Equal(got, []int{0, 2}) {
		t.Fatalf("visible after 'al' = %v, want [0 2]", got)
	}
	m, _ = update(t, m, tea.KeyMsg{Type: tea.KeyDown})
	m, _ = update(t, m, tea.KeyMsg{Type: tea.KeyDown})
	if m.cursor != 1 {
		t.Errorf("cursor = %d, want clamped at 1", m.cursor)
	}
	m, _ = update(t, m, tea.KeyMsg{Type: tea.KeyUp})
	m, _ = update(t, m, tea.KeyMsg{Type: tea.KeyUp})
	if m.cursor != 0 {
		t.Errorf("cursor = %d, want clamped at 0", m.cursor)
	}
	m, _ = update(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.filterEditing || m.filterQuery != "al" {
		t.Fatalf("enter should keep the filter: editing=%v query=%q", m.filterEditing, m.filterQuery)
	}
	if !strings.Contains(m.headerView(), "/al") || !strings.Contains(m.headerView(), "esc to clear") {
		t.Errorf("header should show the applied filter, got %q", m.headerView())
	}
	m, _ = update(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.filterQuery != "" || len(m.visibleIndices()) != 3 {
		t.Errorf("esc in normal mode should clear the filter, query %q", m.filterQuery)
	}

	m = sendKey(m, "/")
	m = sendKey(m, "z")
	if !strings.Contains(m.View(), `No matches for "z"`) {
		t.Errorf("view should say nothing matches:\n%s", m.View())
	}
	m, _ = update(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.filterEditing || m.filterQuery != "" || m.cursor != 0 {
		t.Errorf("esc while editing should clear: editing=%v query=%q", m.filterEditing, m.filterQuery)
	}
}

func TestFilterIgnoresSurroundingWhitespace(t *testing.T) {
	m := newTestModelNamed(t, "alpha deck", "alphadeck", "beta")
	m = sendKey(m, "/")
	m, _ = update(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(" alpha deck "), Paste: true})
	if got := m.visibleIndices(); !slices.Equal(got, []int{0}) {
		t.Errorf("visible while editing %q = %v, want [0]", m.filterQuery, got)
	}
	m, _ = update(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if got := m.visibleIndices(); !slices.Equal(got, []int{0}) {
		t.Errorf("visible after applying %q = %v, want [0]", m.filterQuery, got)
	}
}

func TestAppliedFilterFitsNarrowTerminal(t *testing.T) {
	m := New(nil, &config.Config{Devices: []config.Device{{Name: "alpha"}}})
	m = typeAndEnter(t, sendKey(m, "/"), "al")
	m, _ = update(t, m, tea.WindowSizeMsg{Width: 16, Height: 24})
	header := m.headerView()
	if !strings.Contains(header, "/al") || lipgloss.Width(header) > m.width {
		t.Errorf("applied filter should fit in %d columns: %q", m.width, header)
	}
}

func TestFilterCaretMovementKeepsSelectedDevice(t *testing.T) {
	m := newTestModelNamed(t, "alpha", "beta", "alfalfa")
	m = sendKey(m, "/")
	m = sendKey(m, "a")
	m = sendKey(m, "l")
	m, _ = update(t, m, tea.KeyMsg{Type: tea.KeyDown})

	m, _ = update(t, m, tea.KeyMsg{Type: tea.KeyLeft})
	if got := m.selectedDeviceIndex(); got != 2 {
		t.Fatalf("moving the filter caret selected device %d, want 2", got)
	}
	if m.filterQuery != "al" {
		t.Fatalf("moving the filter caret changed the query to %q", m.filterQuery)
	}

	m = sendKey(m, "l")
	if m.filterQuery != "all" || m.cursor != 0 {
		t.Errorf("editing the query should reset the list cursor: query=%q cursor=%d", m.filterQuery, m.cursor)
	}
}

func TestWizardNavigationAndViews(t *testing.T) {
	m := newTestModel(t, 0)
	m = sendKey(m, "a")
	if !strings.Contains(m.View(), "discovering devkits on the LAN") {
		t.Errorf("loading wizard view:\n%s", m.View())
	}
	m, cmd := update(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil || m.mode != modeWizard {
		t.Error("enter while discovering should do nothing")
	}

	failed, _ := update(t, m, discoverResultMsg{forWizard: true, err: errFake{}})
	if !strings.Contains(failed.View(), "discover failed: boom") {
		t.Errorf("failed wizard view:\n%s", failed.View())
	}
	none, _ := update(t, m, discoverResultMsg{forWizard: true})
	if !strings.Contains(none.View(), "No devkits announced themselves") {
		t.Errorf("empty wizard view:\n%s", none.View())
	}
	if _, cmd := update(t, none, tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil {
		t.Error("enter with nothing discovered should do nothing")
	}

	m, _ = update(t, m, discoverResultMsg{forWizard: true, found: []client.DiscoveredDevice{
		{Name: "one", Address: "192.0.2.1", Port: 32000},
		{Name: "two", Address: "192.0.2.2", Port: 32000},
	}})
	if v := m.View(); !strings.Contains(v, "> one") || !strings.Contains(v, "192.0.2.2:32000") {
		t.Errorf("wizard list view:\n%s", v)
	}
	for _, step := range []struct {
		key  string
		want int
	}{{"j", 1}, {"down", 1}, {"k", 0}, {"up", 0}} {
		var msg tea.KeyMsg
		switch step.key {
		case "down":
			msg = tea.KeyMsg{Type: tea.KeyDown}
		case "up":
			msg = tea.KeyMsg{Type: tea.KeyUp}
		default:
			msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(step.key)}
		}
		m, _ = update(t, m, msg)
		if m.wizard.cursor != step.want {
			t.Errorf("after %q wizard cursor = %d, want %d", step.key, m.wizard.cursor, step.want)
		}
	}
	if !strings.Contains(m.View(), "> one") {
		t.Error("cursor marker should follow the wizard cursor")
	}
	for _, key := range []string{"esc", "q"} {
		msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)}
		if key == "esc" {
			msg = tea.KeyMsg{Type: tea.KeyEsc}
		}
		if got, _ := update(t, m, msg); got.mode != modeNormal {
			t.Errorf("%q should close the wizard", key)
		}
	}
	if got, _ := update(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("z")}); got.mode != modeWizard {
		t.Error("other keys should leave the wizard open")
	}
}

func TestWizardKeepsSelectionVisibleOnShortTerminal(t *testing.T) {
	m := newLayoutModel(80, 16, "deck")
	m = pressLayoutKey(m, "a")
	var found []client.DiscoveredDevice
	for i := 1; i <= 20; i++ {
		found = append(found, client.DiscoveredDevice{Name: fmt.Sprintf("devkit-%02d", i), Address: "192.0.2.1"})
	}
	m, _ = update(t, m, discoverResultMsg{forWizard: true, found: found})
	assertView := func(want string) {
		t.Helper()
		view := m.View()
		if lines := strings.Count(view, "\n") + 1; lines > m.height {
			t.Errorf("wizard view has %d lines for a %d-row terminal", lines, m.height)
		}
		for _, text := range []string{"lazydeck — add device", "> " + want, "esc cancel"} {
			if !strings.Contains(view, text) {
				t.Errorf("wizard view missing %q:\n%s", text, view)
			}
		}
	}
	assertView("devkit-01")
	for i := 1; i < len(found); i++ {
		m = pressLayoutKey(m, "j")
	}
	assertView("devkit-20")
	for i := 1; i < len(found); i++ {
		m = pressLayoutKey(m, "k")
	}
	assertView("devkit-01")
}

// TestWizardDevkitWithoutAddress: a devkit that announced only an IPv6
// address comes back from discovery with no address. It is listed as such
// and can't be added, since that would save a device with no machine.
func TestWizardDevkitWithoutAddress(t *testing.T) {
	m := newTestModel(t, 0)
	m = sendKey(m, "a")
	m, _ = update(t, m, discoverResultMsg{forWizard: true, found: []client.DiscoveredDevice{
		{Name: "v6deck", Port: 32000},
		{Name: "one", Address: "192.0.2.1", Port: 32000},
	}})
	if v := m.View(); !strings.Contains(v, "no IPv4 address") || strings.Contains(v, " :32000") {
		t.Errorf("wizard list view:\n%s", v)
	}
	got, cmd := update(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil || got.mode != modeWizard || len(got.devices) != 0 {
		t.Errorf("enter on a devkit with no address: mode %v, %d devices, cmd %v", got.mode, len(got.devices), cmd != nil)
	}
	m = sendKey(m, "j")
	if got, _ := update(t, m, tea.KeyMsg{Type: tea.KeyEnter}); len(got.devices) != 1 || got.devices[0].dev.Machine != "192.0.2.1" {
		t.Errorf("the devkit with an address should still be addable: %+v", got.devices)
	}

	plain := newTestModel(t, 0)
	plain, _ = update(t, plain, discoverResultMsg{found: []client.DiscoveredDevice{{Name: "v6deck", Port: 32000}}})
	if last := plain.log[len(plain.log)-1]; !strings.Contains(last, "no IPv4 address") {
		t.Errorf("f should say the devkit has no usable address, logged %q", last)
	}
}

func TestWizardShowsMissingIPv4AddressOnNarrowTerminal(t *testing.T) {
	for _, width := range []int{32, 42} {
		for _, name := range []string{
			strings.Repeat("界", 24),
			"steam-deck-living-room-oled-01",
			"steam-deck-001",
		} {
			m := newLayoutModel(width, 24, "deck")
			m = pressLayoutKey(m, "a")
			m, _ = update(t, m, discoverResultMsg{forWizard: true, found: []client.DiscoveredDevice{
				{Name: name, Port: 32000},
			}})
			view := m.View()
			wantPrefix := "> " + string([]rune(name)[:1])
			if !strings.Contains(view, wantPrefix) || !strings.Contains(view, "no IPv4 address") {
				t.Errorf("width %d, name %q: want the selected name and missing-address status:\n%s", width, name, view)
			}
			if got := lipgloss.Width(view); got > width {
				t.Errorf("width %d, name %q: wizard view is %d cells wide for a %d-cell terminal", width, name, got, width)
			}
		}
	}
}

// TestWizardPersistsToDevicesToml: with a config path, the picked devkit is
// written to devices.toml before it is registered.
func TestWizardPersistsToDevicesToml(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.toml")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	m := NewWithPath(newTestModel(t, 0).cli, cfg, path)
	m = sendKey(m, "a")
	m, _ = update(t, m, discoverResultMsg{forWizard: true, found: []client.DiscoveredDevice{{Name: "oled", Address: "192.0.2.11"}}})
	m, cmd := update(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("picking a devkit should register it")
	}
	m.gate.cancel()
	reloaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("reloading devices.toml: %v", err)
	}
	if len(reloaded.Devices) != 1 || reloaded.Devices[0].Name != "oled" || reloaded.Devices[0].Machine != "192.0.2.11" {
		t.Errorf("devices.toml devices = %+v, want oled at 192.0.2.11", reloaded.Devices)
	}
	if !strings.Contains(lastLog(m), `added "oled" (192.0.2.11)`) {
		t.Errorf("log = %q", m.log)
	}
}

func TestWizardSaveFailureIsLogged(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "devices.toml")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	// A directory where the file should be makes the save fail.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	m := NewWithPath(newTestModel(t, 0).cli, cfg, path)
	m = sendKey(m, "a")
	m, _ = update(t, m, discoverResultMsg{forWizard: true, found: []client.DiscoveredDevice{{Name: "oled", Address: "192.0.2.11"}}})
	m, cmd := update(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil || len(m.devices) != 0 || m.mode != modeNormal {
		t.Errorf("a failed save must not add or register the device (cmd=%v devices=%d)", cmd != nil, len(m.devices))
	}
	if !strings.Contains(lastLog(m), `add device "oled" FAILED`) {
		t.Errorf("log = %q", m.log)
	}
}

// TestWizardAddSelectsNewDeviceUnderFilter: after adding a devkit, the
// cursor must land on it. m.cursor is a position in the filtered list, so
// with a filter active that hides the new device the detail panel (and the
// next key press) would act on some other device.
func TestWizardAddSelectsNewDeviceUnderFilter(t *testing.T) {
	m := newTestModelNamed(t, "alpha", "beta")
	m = sendKey(m, "/")
	m = sendKey(m, "a")
	m = sendKey(m, "l")
	m, _ = update(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	m = sendKey(m, "a")
	m, _ = update(t, m, discoverResultMsg{forWizard: true, found: []client.DiscoveredDevice{{Name: "zeta", Address: "192.0.2.9"}}})
	m, _ = update(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	m.gate.cancel()

	if got := m.selectedDeviceIndex(); got < 0 || m.devices[got].dev.Name != "zeta" {
		name := "<none>"
		if got >= 0 {
			name = m.devices[got].dev.Name
		}
		t.Errorf("selected device after adding zeta = %s, want zeta", name)
	}
}

func TestFooterVariants(t *testing.T) {
	m := newTestModel(t, 1)
	if f := m.footerView(); !strings.Contains(f, "space multi-select") {
		t.Errorf("wide footer = %q", f)
	}
	m.width = 80
	if f := m.footerView(); strings.Contains(f, "multi-select") || !strings.Contains(f, "q quit") {
		t.Errorf("narrow footer = %q, want the short form", f)
	}
	m = sendKey(m, "d")
	if f := m.footerView(); !strings.Contains(f, "gameid to deploy as:") || !strings.Contains(f, "enter confirm · esc cancel") {
		t.Errorf("prompt footer = %q", f)
	}
	m = typeAndEnter(t, sendKey(newTestModel(t, 1), "x"), "Game_1")
	if f := m.footerView(); !strings.Contains(f, "Delete Game_1 from 1 device(s)? This cannot be undone.") {
		t.Errorf("delete confirm footer = %q", f)
	}
}

func TestPromptFooterKeepsKeyboardHelpInNarrowTerminal(t *testing.T) {
	m := sendKey(newTestModel(t, 1), "d")
	m, _ = update(t, m, tea.WindowSizeMsg{Width: 24, Height: 24})
	footer := m.footerView()
	if width := lipgloss.Width(footer); width > m.width {
		t.Errorf("prompt footer is %d columns on a %d-column terminal: %q", width, m.width, footer)
	}
	if !strings.Contains(strings.Join(strings.Fields(footer), " "), "enter confirm · esc cancel") {
		t.Errorf("prompt footer is missing keyboard help: %q", footer)
	}
}

func TestDetailPanelShowsErrorAndBatch(t *testing.T) {
	m := newTestModelNamed(t, "a", "b")
	m.devices[0].dev.Login = "deck"
	m.devices[0].statusMsg = "offline / unpaired"
	m.devices[0].lastErr = &client.CLIError{Kind: "auth-failed", Message: "key rejected"}
	m.selected[0] = true
	m.selected[1] = true
	p := m.detailPanel(60, 20)
	for _, want := range []string{"deck", "offline / unpaired", "key rejected", "2 device(s) selected for batch actions"} {
		if !strings.Contains(p, want) {
			t.Errorf("detail panel missing %q:\n%s", want, p)
		}
	}
	if p := m.devicePanel(60, 20); !strings.Contains(p, "*") || !strings.Contains(p, "[!]") {
		t.Errorf("device panel should mark selection and error:\n%s", p)
	}
	m.devices[1].busy = true
	m.cursor = 1
	if p := m.detailPanel(60, 20); !strings.Contains(p, "auto") {
		t.Errorf("a device without a login should show auto:\n%s", p)
	}
	if p := m.devicePanel(60, 20); !strings.Contains(p, "[~]") {
		t.Errorf("busy device should show [~]:\n%s", p)
	}
}

func TestDetailPanelHidesBatchCountWhenSelectedDevicesAreFilteredOut(t *testing.T) {
	m := newTestModelNamed(t, "alpha", "beta")
	m.selected[0] = true // alpha is selected, beta is not
	m.filterQuery = "beta"
	m.cursor = 0

	if p := m.detailPanel(60, 20); strings.Contains(p, "selected for batch actions") {
		t.Errorf("detail panel claimed batch selection when all selected devices are hidden by filter:\n%s", p)
	}

	m.selected[1] = true // now beta is also selected and visible
	if p := m.detailPanel(60, 20); !strings.Contains(p, "1 device(s) selected for batch actions") {
		t.Errorf("detail panel should count only visible selected devices:\n%s", p)
	}
}

func TestRenderStateStyles(t *testing.T) {
	m := newTestModel(t, 0)
	cases := []struct {
		name  string
		state deviceState
		want  string
	}{
		{"unknown", deviceState{statusMsg: "unknown (press s to refresh)"}, "dim"},
		{"online", deviceState{statusMsg: "online"}, "ok"},
		{"auth", deviceState{statusMsg: "x", lastErr: &client.CLIError{Kind: "auth-failed"}}, "warn"},
		{"invalid", deviceState{statusMsg: "x", lastErr: &client.CLIError{Kind: "invalid-input"}}, "warn"},
		{"unreachable", deviceState{statusMsg: "x", lastErr: &client.CLIError{Kind: "unreachable"}}, "err"},
		{"plain error", deviceState{statusMsg: "x", lastErr: errors.New("boom")}, "err"},
	}
	styles := map[string]string{
		"dim": dimStyle.Render("s"), "ok": okStyle.Render("s"), "warn": warnStyle.Render("s"), "err": errStyle.Render("s"),
	}
	for _, tc := range cases {
		text, style := m.renderState(tc.state)
		if text != tc.state.statusMsg {
			t.Errorf("%s: text = %q, want %q", tc.name, text, tc.state.statusMsg)
		}
		if style.Render("s") != styles[tc.want] {
			t.Errorf("%s: wrong style, want %s", tc.name, tc.want)
		}
	}
}

func TestErrorKind(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{nil, ""},
		{errors.New("plain"), ""},
		{&client.CLIError{Kind: "unreachable"}, "unreachable"},
		{errors.Join(errors.New("ctx"), &client.CLIError{Kind: "auth-failed"}), "auth-failed"},
	}
	for _, tc := range cases {
		if got := (deviceState{lastErr: tc.err}).errorKind(); got != tc.want {
			t.Errorf("errorKind(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

func TestRenderPanelTruncatesContent(t *testing.T) {
	content := strings.Join([]string{"l1", "l2", "l3", "l4", "l5"}, "\n")
	p := renderPanel("T", content, 20, 6) // room for 3 content lines
	if !strings.Contains(p, "l2") || strings.Contains(p, "l3") || strings.Contains(p, "l5") || !strings.Contains(p, "…") {
		t.Errorf("panel should keep 2 lines plus an ellipsis:\n%s", p)
	}
	if p := renderPanel("T", "", 20, 4); !strings.Contains(p, "T") {
		t.Errorf("empty panel should still show its title:\n%s", p)
	}
}

func TestLogPanelShowsNewestEntries(t *testing.T) {
	m := newTestModel(t, 0)
	if !strings.Contains(m.logPanel(60, 10), "No activity yet.") {
		t.Error("empty log panel placeholder missing")
	}
	for i := range 20 {
		m.log = append(m.log, "entry-"+string(rune('a'+i)))
	}
	p := m.logPanel(60, 8)
	if !strings.Contains(p, "entry-t") || strings.Contains(p, "entry-a") {
		t.Errorf("log panel should show the newest entries:\n%s", p)
	}
}

func TestHelpListsCustomCommands(t *testing.T) {
	cli := newTestModel(t, 0).cli
	m := NewWithUserConfig(cli, &config.Config{}, "", &config.UserConfig{CustomCommands: []config.CustomCommand{
		{Key: "u", Name: "uptime", Command: "uptime"},
		{Key: "u", Name: "duplicate", Command: "true"},
		{Key: "", Name: "no key", Command: "true"},
	}})
	m = sendKey(m, "?")
	v := m.View()
	if !strings.Contains(v, "custom: uptime") {
		t.Errorf("help should list custom commands:\n%s", v)
	}
	if strings.Contains(v, "duplicate") || strings.Contains(v, "no key") {
		t.Errorf("duplicate and keyless commands should be dropped:\n%s", v)
	}
}

func TestHelpFitsNarrowTerminal(t *testing.T) {
	cli := newTestModel(t, 0).cli
	m := NewWithUserConfig(cli, &config.Config{}, "", &config.UserConfig{CustomCommands: []config.CustomCommand{
		{Key: "u", Name: "uptime", Command: "uptime"},
	}})
	m, _ = update(t, m, tea.WindowSizeMsg{Width: 14, Height: 30})
	m = sendKey(m, "?")
	view := m.View()
	if width := lipgloss.Width(view); width > m.width {
		t.Errorf("help width = %d, want at most %d:\n%s", width, m.width, view)
	}
	for _, want := range []string{"lazydeck", "↑/k, ↓/j", "u custom:", "any key: back"} {
		if !strings.Contains(view, want) {
			t.Errorf("help is missing %q:\n%s", want, view)
		}
	}
}

func TestTruncate(t *testing.T) {
	cases := []struct {
		s    string
		n    int
		want string
	}{
		{"short", 10, "short"},
		{"exact", 5, "exact"},
		{"toolong", 4, "tool…"},
		{"", 0, ""},
	}
	for _, tc := range cases {
		if got := truncate(tc.s, tc.n); got != tc.want {
			t.Errorf("truncate(%q, %d) = %q, want %q", tc.s, tc.n, got, tc.want)
		}
	}
}

// TestTruncateKeepsUTF8Valid: device names and error messages can be
// non-ASCII; cutting one mid-rune renders a replacement character.
func TestTruncateKeepsUTF8Valid(t *testing.T) {
	got := truncate("Kévin's Deck", 2)
	if !utf8.ValidString(got) {
		t.Fatalf("truncate split a rune: %q", got)
	}
	if got != "Ké…" {
		t.Errorf("truncate(%q, 2) = %q, want %q", "Kévin's Deck", got, "Ké…")
	}
}

// TestFuzzyMatchNonASCII: the '/' filter must match non-ASCII queries
// against non-ASCII names.
func TestFuzzyMatchNonASCII(t *testing.T) {
	cases := []struct {
		query, target string
		want          bool
	}{
		{"é", "Kévin's Deck", true},
		{"kév", "Kévin's Deck", true},
		{"デ", "デッキ", true},
		{"Σ2", "Deck-ος-02", true},
		{"ς2", "Deck-Σ-02", true},
		{"2Σ", "Deck-ος-02", false},
		{"ü", "Deck", false},
	}
	for _, tc := range cases {
		if got := fuzzyMatch(tc.query, tc.target); got != tc.want {
			t.Errorf("fuzzyMatch(%q, %q) = %v, want %v", tc.query, tc.target, got, tc.want)
		}
	}
}

// A device name in double-width characters (mDNS lets any devkit on the LAN
// announce one) must still fit its row. Cut by runes it took twice the
// cells and wrapped, so the rows below shifted and a click selected the
// wrong device.
func TestWideDeviceNameKeepsRowsAligned(t *testing.T) {
	cfg := &config.Config{Devices: []config.Device{
		{Name: strings.Repeat("デ", 60), Machine: "a.local"},
		{Name: "second", Machine: "b.local"},
	}}
	m := NewWithUserConfig(nil, cfg, "", nil)
	u, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m = u.(Model)

	lines := strings.Split(m.View(), "\n")
	row := m.deviceListTop() + 1 // the row updateMouse maps to the second device
	if !strings.Contains(lines[row], "second") {
		t.Errorf("row %d should show the second device, got %q", row, lines[row])
	}
	u, _ = m.Update(tea.MouseMsg{X: 5, Y: row, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	m = u.(Model)
	if got := m.devices[m.selectedDeviceIndex()].dev.Name; got != "second" {
		t.Errorf("clicked row %d, selected %q", row, got)
	}
}

func TestMainHeaderFitsNarrowTerminal(t *testing.T) {
	m := newTestModel(t, 2)
	m, _ = update(t, m, tea.WindowSizeMsg{Width: 32, Height: 24})
	header := m.headerView()
	if !strings.Contains(header, "lazydeck") || lipgloss.Width(header) > m.width {
		t.Fatalf("header does not fit in %d columns: %q", m.width, header)
	}
	if width := lipgloss.Width(m.View()); width > m.width {
		t.Errorf("main view is %d columns wide on a %d-column terminal", width, m.width)
	}

	m, _ = update(t, m, tea.WindowSizeMsg{Width: 40, Height: 24})
	if header := m.headerView(); !strings.Contains(header, "Steam devkit fleet manager") || lipgloss.Width(header) > m.width {
		t.Errorf("header should keep the subtitle when it fits: %q", header)
	}
}

func TestTruncateCountsCells(t *testing.T) {
	if got := truncate("デバイス名", 4); got != "デバ…" {
		t.Errorf("truncate to 4 cells = %q, want %q", got, "デバ…")
	}
	if got := truncate("deck", 4); got != "deck" {
		t.Errorf("a name that fits was changed: %q", got)
	}
}

// A huge refresh_interval_seconds used to overflow time.Duration into a
// negative interval, which ticks at once: devices were refreshed back to
// back instead of (practically) never.
func TestHugeRefreshIntervalStaysPositive(t *testing.T) {
	cli := newTestModel(t, 0).cli
	for _, seconds := range []int{maxRefreshIntervalSeconds + 1, 9_300_000_000, math.MaxInt} {
		m := New(cli, &config.Config{RefreshIntervalSeconds: seconds})
		if m.refreshInterval != maxRefreshIntervalSeconds*time.Second {
			t.Errorf("refresh_interval_seconds = %d: interval %v, want %v", seconds, m.refreshInterval, maxRefreshIntervalSeconds*time.Second)
		}
	}
}

// Each sweep is a uv + Python process browsing mDNS for seconds. A held
// f, or the wizard opened and closed in a row, started one per press; the
// soak saw them pile up. One runs at a time, and the wizard takes the
// answer of a sweep already running.
func TestDiscoverRunsOneSweepAtATime(t *testing.T) {
	m := newTestModel(t, 1)
	m, first := update(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("f")})
	if first == nil {
		t.Fatal("f should start a sweep")
	}
	m, again := update(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("f")})
	if again != nil || lastLog(m) != "discovery is already running" {
		t.Fatalf("second f: cmd=%v log=%q", again != nil, lastLog(m))
	}
	for range 3 {
		var cmd tea.Cmd
		m, cmd = update(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
		if cmd != nil {
			t.Fatal("a started a second sweep while one runs")
		}
		m, _ = update(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	}
	m, _ = update(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	m, _ = update(t, m, discoverResultMsg{found: []client.DiscoveredDevice{{Name: "oled", Address: "192.0.2.11", Port: 32000}}})
	if m.wizard.loading || len(m.wizard.items) != 1 {
		t.Fatalf("the running sweep's answer should fill the wizard: %+v", m.wizard)
	}
	if got := lastLog(m); !strings.Contains(got, "192.0.2.11:32000") {
		t.Fatalf("shared sweep should also log the result requested by f, got %q", got)
	}
	if _, cmd := update(t, sendKey(m, "q"), tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("f")}); cmd == nil {
		t.Fatal("f should start a new sweep once the last one ended")
	}
}

// A wizard closed before its sweep ends gets nothing from it, and the
// result doesn't land in a wizard opened later.
func TestClosedWizardSweepIsDropped(t *testing.T) {
	m := newTestModel(t, 1)
	m = sendKey(m, "a")
	m, _ = update(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	before := len(m.log)
	m, _ = update(t, m, discoverResultMsg{forWizard: true, found: []client.DiscoveredDevice{{Name: "oled"}}})
	if len(m.log) != before || m.mode != modeNormal {
		t.Fatalf("log=%q mode=%v", m.log[before:], m.mode)
	}
	m = sendKey(m, "a")
	if !m.wizard.loading || len(m.wizard.items) != 0 {
		t.Fatalf("a new wizard should wait for its own sweep: %+v", m.wizard)
	}
}

// The activity log kept every entry for the life of the session. A device
// with thousands of games added thousands of lines per g.
func TestActivityLogIsBounded(t *testing.T) {
	m := newTestModel(t, 1)
	games := make([]any, 3000)
	for i := range games {
		games[i] = fmt.Sprintf("game%d", i)
	}
	for range 3 {
		id, _ := m.beginOp(0)
		m, _ = update(t, m, listGamesResultMsg{index: 0, opID: id, games: games})
	}
	if len(m.log) > maxLogEntries {
		t.Fatalf("activity log holds %d entries, want at most %d", len(m.log), maxLogEntries)
	}
	if got := lastLog(m); got != "  - game2999" {
		t.Fatalf("newest entry = %q", got)
	}
}

func TestActivityLogReleasesDroppedEntries(t *testing.T) {
	m := newTestModel(t, 1)
	games := make([]any, 3000)
	for i := range games {
		games[i] = fmt.Sprintf("game%d", i)
	}
	id, _ := m.beginOp(0)
	m, _ = update(t, m, listGamesResultMsg{index: 0, opID: id, games: games})
	if len(m.log) != maxLogEntries {
		t.Fatalf("len(m.log) = %d, want %d", len(m.log), maxLogEntries)
	}
	if cap(m.log) != maxLogEntries {
		t.Fatalf("cap(m.log) = %d, want %d (dropped entries remain pinned in backing array)", cap(m.log), maxLogEntries)
	}
	if m.log[0] != "  - game2000" || lastLog(m) != "  - game2999" {
		t.Fatalf("retained range = [%q .. %q], want [%q .. %q]", m.log[0], lastLog(m), "  - game2000", "  - game2999")
	}
}

func TestFindLogsInFlightWizardDiscovery(t *testing.T) {
	// Closing the wizard without pressing f still drops the sweep result.
	dropped := newTestModel(t, 1)
	dropped, _ = update(t, dropped, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	dropped, _ = update(t, dropped, tea.KeyMsg{Type: tea.KeyEsc})
	before := len(dropped.log)
	dropped, _ = update(t, dropped, discoverResultMsg{
		forWizard: true,
		found:     []client.DiscoveredDevice{{Name: "oled", Address: "192.0.2.11", Port: 22}},
	})
	if len(dropped.log) != before {
		t.Fatalf("closed wizard sweep without f logged %q, want no new log entries", dropped.log[before:])
	}

	// Pressing f while the wizard's sweep is still running asks for its result
	// to be logged once it finishes.
	m := newTestModel(t, 1)
	m, _ = update(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	m, _ = update(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	m, _ = update(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'f'}})
	m, _ = update(t, m, discoverResultMsg{
		forWizard: true,
		found:     []client.DiscoveredDevice{{Name: "oled", Address: "192.0.2.11", Port: 22}},
	})
	if got := lastLog(m); !strings.Contains(got, "oled") || !strings.Contains(got, "192.0.2.11:22") {
		t.Fatalf("lastLog = %q, want discovered device oled at 192.0.2.11:22", got)
	}
}

func TestWizardDiscoveryStatusFitsNarrowTerminal(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result *discoverResultMsg
		want   string
		hint   string
	}{
		{name: "loading", want: "discovering devkits", hint: "esc cancel"},
		{name: "empty", result: &discoverResultMsg{forWizard: true}, want: "pairing is enabled.", hint: "esc back"},
		{name: "error", result: &discoverResultMsg{forWizard: true, err: errors.New("discovery could not complete before the timeout")}, want: "timeout", hint: "esc back"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := pressLayoutKey(newLayoutModel(40, 16, "deck"), "a")
			if tc.result != nil {
				m, _ = update(t, m, *tc.result)
			}
			view := m.View()
			if width := lipgloss.Width(view); width > m.width {
				t.Errorf("wizard width %d exceeds terminal width %d", width, m.width)
			}
			for _, want := range []string{tc.want, tc.hint} {
				if !strings.Contains(view, want) {
					t.Errorf("wizard missing %q in %q", want, view)
				}
			}
		})
	}
}

func TestWizardFitsNarrowTerminal(t *testing.T) {
	m := pressLayoutKey(newLayoutModel(40, 16, "deck"), "a")
	m, _ = update(t, m, discoverResultMsg{forWizard: true, found: []client.DiscoveredDevice{{Name: "kit", Address: "192.0.2.1"}}})
	view := m.View()
	if width := lipgloss.Width(view); width > m.width {
		t.Fatalf("wizard width %d exceeds terminal width %d", width, m.width)
	}
	if !strings.Contains(view, "esc cancel") {
		t.Fatal("missing cancel hint")
	}
}

func TestWizardKeepsEndpointsVisibleWithoutPaddingOnNarrowTerminal(t *testing.T) {
	m := pressLayoutKey(newLayoutModel(26, 12, "deck"), "a")
	m, _ = update(t, m, discoverResultMsg{forWizard: true, found: []client.DiscoveredDevice{
		{Name: "kit", Address: "192.0.2.1", Port: 32000},
		{Name: "kit", Address: "192.0.2.2", Port: 32000},
	}})
	view := m.View()
	if width := lipgloss.Width(view); width > m.width {
		t.Errorf("wizard width %d exceeds terminal width %d", width, m.width)
	}
	for _, want := range []string{"> kit 192.0.2.1:32000", "  kit 192.0.2.2:32000"} {
		if !strings.Contains(view, want) {
			t.Errorf("wizard missing %q:\n%s", want, view)
		}
	}
}

func TestWizardKeepsAddAndCancelVisibleAt18Columns(t *testing.T) {
	m := pressLayoutKey(newLayoutModel(18, 8, "deck"), "a")
	m, _ = update(t, m, discoverResultMsg{forWizard: true, found: []client.DiscoveredDevice{{Name: "kit", Address: "192.0.2.1"}}})
	view := m.View()
	if width := lipgloss.Width(view); width > m.width {
		t.Errorf("wizard width %d exceeds terminal width %d:\n%s", width, m.width, view)
	}
	for _, want := range []string{"Add device", "> kit", "↵ add", "esc cancel"} {
		if !strings.Contains(view, want) {
			t.Errorf("wizard missing %q:\n%s", want, view)
		}
	}
}

func TestDeleteFooterFitsNarrowTerminal(t *testing.T) {
	m := typeAndEnter(t, sendKey(newTestModel(t, 1), "x"), "Game_1")
	m, _ = update(t, m, tea.WindowSizeMsg{Width: 32, Height: 24})
	footer := m.footerView()
	if lipgloss.Width(footer) > m.width || !strings.Contains(strings.Join(strings.Fields(footer), " "), "Delete Game_1 from 1 device(s)? This cannot be undone.") {
		t.Errorf("delete footer at %d columns = %q", m.width, footer)
	}
}

func TestNarrowDevicePanelKeepsStatusBadge(t *testing.T) {
	for _, width := range []int{9, 10, 12, 16} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			m := newTestModelNamed(t, strings.Repeat("宽", 10))
			m, _ = update(t, m, tea.WindowSizeMsg{Width: width, Height: 24})
			panel := m.devicePanel(width, 8)
			if !strings.Contains(panel, "[?]") || lipgloss.Width(panel) != width {
				t.Fatalf("expected a visible status badge in a %d-column panel:\n%s", width, panel)
			}
		})
	}
}

func TestDevicePanelAlignsStatusColumnForTruncatedNames(t *testing.T) {
	m := newTestModelNamed(t,
		"deck",
		strings.Repeat("a", 40),
		strings.Repeat("宽", 20),
	)
	m, _ = update(t, m, tea.WindowSizeMsg{Width: 120, Height: 24})
	panel := m.devicePanel(30, 10)

	var badgeCols []int
	for _, line := range strings.Split(panel, "\n") {
		idx := strings.Index(line, "[?]")
		if idx < 0 {
			continue
		}
		badgeCols = append(badgeCols, lipgloss.Width(line[:idx]))
	}
	if len(badgeCols) != 3 {
		t.Fatalf("expected 3 device rows with status badges, got %d:\n%s", len(badgeCols), panel)
	}
	for i := 1; i < len(badgeCols); i++ {
		if badgeCols[i] != badgeCols[0] {
			t.Errorf("row %d status badge starts at cell %d, want %d (matching short name row):\n%s",
				i, badgeCols[i], badgeCols[0], panel)
		}
	}
}

func TestHeaderTitleFitsNarrowTerminal(t *testing.T) {
	m := New(nil, &config.Config{})
	m, _ = update(t, m, tea.WindowSizeMsg{Width: 6, Height: 24})
	if header := m.headerView(); lipgloss.Width(header) > m.width {
		t.Errorf("header exceeds %d columns: %q", m.width, header)
	}
}

func TestEditingFilterFitsNarrowTerminal(t *testing.T) {
	m := newTestModel(t, 1)
	m, _ = update(t, m, tea.WindowSizeMsg{Width: 6, Height: 24})
	m = sendKey(m, "/")
	for _, key := range []string{"", "a", "b", "c", "d", "e", "f"} {
		if key != "" {
			m = sendKey(m, key)
		}
		if header := m.headerView(); lipgloss.Width(header) > m.width {
			t.Errorf("filter header exceeds %d columns: %q", m.width, header)
		}
	}
}

func TestActivePromptFitsNarrowTerminal(t *testing.T) {
	for _, width := range []int{6, 12, 16, 20} {
		m := newTestModel(t, 1)
		m, _ = update(t, m, tea.WindowSizeMsg{Width: width, Height: 24})
		m = sendKey(m, "d")
		for _, key := range []string{"", "M", "y", "G", "a", "m", "e", "1", "2", "3"} {
			if key != "" {
				m = sendKey(m, key)
			}
			if footer := m.footerView(); lipgloss.Width(footer) > m.width {
				t.Errorf("width %d (after %q): prompt footer is %d columns wide: %q", width, key, lipgloss.Width(footer), footer)
			}
		}
	}
	// Resizing narrower while a prompt is already open must also fit.
	m := sendKey(newTestModel(t, 1), "d")
	m = sendKey(m, "a")
	m, _ = update(t, m, tea.WindowSizeMsg{Width: 16, Height: 24})
	if footer := m.footerView(); lipgloss.Width(footer) > m.width {
		t.Errorf("resized prompt footer is %d columns wide on a %d-column terminal: %q", lipgloss.Width(footer), m.width, footer)
	}
}
