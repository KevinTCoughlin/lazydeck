package tui

import (
	"context"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/kevintcoughlin/lazydeck/internal/client"
	"github.com/kevintcoughlin/lazydeck/internal/config"
)

func newTestModel(t *testing.T, n int) Model {
	t.Helper()
	cfg := &config.Config{}
	for i := 0; i < n; i++ {
		cfg.Devices = append(cfg.Devices, config.Device{Name: "dev", Machine: "1.2.3.4"})
	}
	cli, err := client.New()
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	return New(cli, cfg)
}

func sendKey(m Model, key string) Model {
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
	return updated.(Model)
}

func TestCursorNavigationBounds(t *testing.T) {
	m := newTestModel(t, 3)

	m = sendKey(m, "j")
	m = sendKey(m, "j")
	if m.cursor != 2 {
		t.Fatalf("expected cursor at 2 after two downs, got %d", m.cursor)
	}
	// one more "down" past the end should be a no-op
	m = sendKey(m, "j")
	if m.cursor != 2 {
		t.Fatalf("expected cursor clamped at 2, got %d", m.cursor)
	}

	m = sendKey(m, "k")
	if m.cursor != 1 {
		t.Fatalf("expected cursor at 1 after one up, got %d", m.cursor)
	}
}

func TestDeployPromptSequence(t *testing.T) {
	m := newTestModel(t, 1)

	m = sendKey(m, "d")
	if m.step != promptDeployName {
		t.Fatalf("expected promptDeployName after 'd', got %v", m.step)
	}

	// type a gameid then confirm
	for _, r := range "my-game" {
		m = sendKey(m, string(r))
	}
	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.step != promptDeployDir {
		t.Fatalf("expected promptDeployDir after confirming name, got %v", m.step)
	}
	if m.pendingName != "my-game" {
		t.Fatalf("expected pendingName 'my-game', got %q", m.pendingName)
	}
	if cmd != nil {
		t.Fatalf("expected no command while still collecting fields, got one")
	}

	// type a directory then confirm -> should fire deployCmd and clear the prompt
	for _, r := range "/tmp/build" {
		m = sendKey(m, string(r))
	}
	updated, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.step != promptNone {
		t.Fatalf("expected prompt to close after final confirm, got %v", m.step)
	}
	if cmd == nil {
		t.Fatalf("expected deployCmd to be returned after final confirm")
	}
	if !m.devices[0].busy {
		t.Fatalf("expected device marked busy while deploy runs")
	}
	if len(m.log) == 0 || !strings.Contains(m.log[len(m.log)-1], "deploying my-game") {
		t.Fatalf("expected a deploy log entry, got %v", m.log)
	}
}

func TestEscCancelsPrompt(t *testing.T) {
	m := newTestModel(t, 1)
	m = sendKey(m, "x")
	if m.step != promptDeleteName {
		t.Fatalf("expected promptDeleteName after 'x', got %v", m.step)
	}
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if m.step != promptNone {
		t.Fatalf("expected esc to cancel prompt, got step %v", m.step)
	}
}

// TestDeleteRequiresConfirmation exercises the lazygit-style "are you sure?"
// gate: entering a gameid must not fire a delete until 'y' is pressed, and
// any other key cancels without deleting.
func TestDeleteRequiresConfirmation(t *testing.T) {
	m := newTestModel(t, 1)
	m = sendKey(m, "x")
	for _, r := range "my-game" {
		m = sendKey(m, string(r))
	}
	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.step != promptDeleteConfirm {
		t.Fatalf("expected promptDeleteConfirm after gameid entry, got %v", m.step)
	}
	if cmd != nil {
		t.Fatalf("expected no command fired before confirmation")
	}
	if m.devices[0].busy {
		t.Fatalf("device should not be busy before confirmation")
	}

	// A non-'y' key cancels without deleting.
	updated, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")})
	m = updated.(Model)
	if m.step != promptNone {
		t.Fatalf("expected prompt to close after cancel, got %v", m.step)
	}
	if cmd != nil {
		t.Fatalf("expected no command after cancelling")
	}
	if m.devices[0].busy {
		t.Fatalf("device should not be busy after cancelling delete")
	}
	if len(m.log) == 0 || !strings.Contains(m.log[len(m.log)-1], "cancelled") {
		t.Fatalf("expected a cancellation log entry, got %v", m.log)
	}

	// Re-run and confirm with 'y' this time -> should fire deleteCmd.
	m = sendKey(m, "x")
	for _, r := range "my-game" {
		m = sendKey(m, string(r))
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	updated, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
	m = updated.(Model)
	if m.step != promptNone {
		t.Fatalf("expected prompt closed after confirm, got %v", m.step)
	}
	if cmd == nil {
		t.Fatalf("expected deleteCmd to be returned after confirming")
	}
	if !m.devices[0].busy {
		t.Fatalf("expected device marked busy while delete runs")
	}
	if len(m.log) == 0 || !strings.Contains(m.log[len(m.log)-1], "deleting my-game") {
		t.Fatalf("expected a delete log entry, got %v", m.log)
	}
	if !strings.Contains(m.log[len(m.log)-1], "uv run") {
		t.Fatalf("expected the log entry to show the real underlying command, got %v", m.log[len(m.log)-1])
	}
}

func TestStatusResultUpdatesDeviceState(t *testing.T) {
	m := newTestModel(t, 2)
	m.devices[0].busy = true

	updated, _ := m.Update(statusResultMsg{index: 0, msg: "online"})
	m = updated.(Model)
	if m.devices[0].busy {
		t.Fatalf("expected busy cleared after status result")
	}
	if m.devices[0].statusMsg != "online" {
		t.Fatalf("expected statusMsg 'online', got %q", m.devices[0].statusMsg)
	}

	updated, _ = m.Update(statusResultMsg{index: 1, err: errFake{}})
	m = updated.(Model)
	if m.devices[1].statusMsg != "offline / unpaired" {
		t.Fatalf("expected offline status on error, got %q", m.devices[1].statusMsg)
	}
	if m.devices[1].lastErr == nil {
		t.Fatalf("expected lastErr to be set")
	}
}

func TestQuitOnQ(t *testing.T) {
	m := newTestModel(t, 1)
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("q")})
	if cmd == nil {
		t.Fatalf("expected a command from 'q'")
	}
	msg := cmd()
	if _, ok := msg.(tea.QuitMsg); !ok {
		t.Fatalf("expected tea.QuitMsg from 'q', got %T", msg)
	}
}

func TestHelpToggle(t *testing.T) {
	m := newTestModel(t, 1)
	m = sendKey(m, "?")
	if m.mode != modeHelp {
		t.Fatalf("expected modeHelp after '?', got %v", m.mode)
	}
	if !strings.Contains(m.View(), "keybindings") {
		t.Fatalf("expected help view to render keybindings, got: %s", m.View())
	}
	// any key dismisses help
	m = sendKey(m, "x")
	if m.mode != modeNormal {
		t.Fatalf("expected modeNormal after dismissing help, got %v", m.mode)
	}
}

func TestMultiSelectBatchesDeploy(t *testing.T) {
	m := newTestModel(t, 3)
	m = sendKey(m, " ") // select device 0
	m = sendKey(m, "j")
	m = sendKey(m, " ") // select device 1
	if len(m.selected) != 2 {
		t.Fatalf("expected 2 selected devices, got %d", len(m.selected))
	}

	m = sendKey(m, "d")
	if len(m.promptIndices) != 2 {
		t.Fatalf("expected promptIndices to capture both selections, got %v", m.promptIndices)
	}
	if !strings.Contains(m.input.Placeholder, "2 selected") {
		t.Fatalf("expected placeholder to mention batch size, got %q", m.input.Placeholder)
	}

	for _, r := range "batch-game" {
		m = sendKey(m, string(r))
	}
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	for _, r := range "/tmp/build" {
		m = sendKey(m, string(r))
	}
	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if cmd == nil {
		t.Fatalf("expected a batched deploy command")
	}
	if !m.devices[0].busy || !m.devices[1].busy {
		t.Fatalf("expected both selected devices marked busy, got %+v", m.devices)
	}
	if m.devices[2].busy {
		t.Fatalf("expected unselected device 2 to remain idle")
	}
	if len(m.selected) != 0 {
		t.Fatalf("expected selection cleared after firing batch, got %v", m.selected)
	}
}

func TestAddDeviceWizardDiscoverAndPick(t *testing.T) {
	m := newTestModel(t, 0)
	m = sendKey(m, "a")
	if m.mode != modeWizard || !m.wizard.loading {
		t.Fatalf("expected wizard mode + loading after 'a', got mode=%v loading=%v", m.mode, m.wizard.loading)
	}

	updated, _ := m.Update(discoverResultMsg{
		forWizard: true,
		found: []client.DiscoveredDevice{
			{Name: "found-deck", Address: "10.0.0.5", Port: 32000},
		},
	})
	m = updated.(Model)
	if m.wizard.loading {
		t.Fatalf("expected loading cleared after discover result")
	}
	if len(m.wizard.items) != 1 {
		t.Fatalf("expected 1 discovered item, got %d", len(m.wizard.items))
	}

	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.mode != modeNormal {
		t.Fatalf("expected mode back to normal after picking a device")
	}
	if len(m.devices) != 1 || m.devices[0].dev.Name != "found-deck" {
		t.Fatalf("expected the discovered device added to the list, got %+v", m.devices)
	}
	if cmd == nil {
		t.Fatalf("expected a register command fired after adding the device")
	}
}

type errFake struct{}

func (errFake) Error() string { return "boom" }

func newTestModelNamed(t *testing.T, names ...string) Model {
	t.Helper()
	cfg := &config.Config{}
	for _, n := range names {
		cfg.Devices = append(cfg.Devices, config.Device{Name: n, Machine: "1.2.3.4"})
	}
	cli, err := client.New()
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	return New(cli, cfg)
}

func TestFilterNarrowsListAndCursor(t *testing.T) {
	m := newTestModelNamed(t, "steam-deck", "steam-machine", "office-pc")
	m = sendKey(m, "/")
	if !m.filterEditing {
		t.Fatalf("expected filterEditing after '/'")
	}
	for _, r := range "deck" {
		m = sendKey(m, string(r))
	}
	vis := m.visibleIndices()
	if len(vis) != 1 || m.devices[vis[0]].dev.Name != "steam-deck" {
		t.Fatalf("expected only steam-deck visible, got %v", vis)
	}

	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.filterEditing {
		t.Fatalf("expected filter editing to stop after enter")
	}
	if m.filterQuery != "deck" {
		t.Fatalf("expected filter query kept after enter, got %q", m.filterQuery)
	}
	if i := m.selectedDeviceIndex(); m.devices[i].dev.Name != "steam-deck" {
		t.Fatalf("expected cursor to resolve to steam-deck, got index %d", i)
	}

	// esc clears an applied filter directly from normal browsing
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if m.filterQuery != "" || m.filterEditing {
		t.Fatalf("expected filter cleared after esc, got query=%q editing=%v", m.filterQuery, m.filterEditing)
	}

	if len(m.visibleIndices()) != 3 {
		t.Fatalf("expected all 3 devices visible after clearing filter, got %d", len(m.visibleIndices()))
	}
}

func TestFilterWhitespaceEditsKeepSelectedDevice(t *testing.T) {
	m := newTestModelNamed(t, "steam-deck", "steam-machine", "office-pc")
	m = sendKey(m, "/")
	m = sendKey(m, "steam")
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = updated.(Model)

	m = sendKey(m, " ")
	if m.filterInput.Value() != "steam " {
		t.Fatalf("expected the input to keep the typed space, got %q", m.filterInput.Value())
	}
	if got := m.selectedDeviceIndex(); got != 1 {
		t.Fatalf("adding trailing space changed the selected device to %d, want 1", got)
	}

	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	m = updated.(Model)
	if got := m.selectedDeviceIndex(); got != 1 {
		t.Fatalf("removing trailing space changed the selected device to %d, want 1", got)
	}

	m = sendKey(m, "-d")
	if got := m.selectedDeviceIndex(); got != 0 || m.cursor != 0 {
		t.Fatalf("narrowing the filter selected device %d at row %d, want device 0 at row 0", got, m.cursor)
	}
}

func TestFilteredActionDoesNotTargetHiddenSelection(t *testing.T) {
	m := newTestModelNamed(t, "steam-deck", "steam-machine")
	m.selected[0] = true
	m.filterQuery = "machine"
	m.cursor = 0

	targets := m.targetIndices()
	if len(targets) != 1 || targets[0] != 1 {
		t.Fatalf("expected visible steam-machine target, got %v", targets)
	}
}

func TestFuzzyMatch(t *testing.T) {
	cases := []struct {
		query, target string
		want          bool
	}{
		{"", "anything", true},
		{"dck", "steam-deck", true},
		{"DECK", "steam-deck", true},
		{"zzz", "steam-deck", false},
		{"deckx", "steam-deck", false},
	}
	for _, c := range cases {
		if got := fuzzyMatch(c.query, c.target); got != c.want {
			t.Errorf("fuzzyMatch(%q, %q) = %v, want %v", c.query, c.target, got, c.want)
		}
	}
}

func TestMouseWheelMovesCursor(t *testing.T) {
	m := newTestModel(t, 3)
	updated, _ := m.Update(tea.MouseMsg{Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
	m = updated.(Model)
	if m.cursor != 1 {
		t.Fatalf("expected cursor at 1 after wheel down, got %d", m.cursor)
	}
	updated, _ = m.Update(tea.MouseMsg{Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress})
	m = updated.(Model)
	if m.cursor != 0 {
		t.Fatalf("expected cursor at 0 after wheel up, got %d", m.cursor)
	}
}

func TestMouseClickSelectsDevice(t *testing.T) {
	m := newTestModel(t, 3)
	top := m.deviceListTop()
	updated, _ := m.Update(tea.MouseMsg{Button: tea.MouseButtonLeft, Action: tea.MouseActionPress, X: 1, Y: top + 2})
	m = updated.(Model)
	if m.cursor != 2 {
		t.Fatalf("expected clicking the third row to select cursor 2, got %d", m.cursor)
	}

}

func TestMouseClickOutsideDeviceRowsDoesNotSelectDevice(t *testing.T) {
	m := New(nil, &config.Config{Devices: []config.Device{{Name: "first"}, {Name: "second"}}})
	t.Cleanup(m.Shutdown)
	m.width = 120
	m.height = 30
	layout := m.panelLayout(m.headerView(), m.footerView())
	y := m.deviceListTop() + 1 // aligned with the second device
	for _, tc := range []struct {
		name string
		x    int
	}{
		{"left border", 0},
		{"right border", layout.deviceWidth - 1},
		{"gutter", layout.deviceWidth},
		{"detail", layout.deviceWidth + 2},
		{"activity", layout.deviceWidth + layout.detailWidth + 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			updated, _ := m.Update(tea.MouseMsg{
				Button: tea.MouseButtonLeft, Action: tea.MouseActionPress, X: tc.x, Y: y,
			})
			if got := updated.(Model).cursor; got != 0 {
				t.Fatalf("click outside device rows moved cursor to %d; want 0", got)
			}
		})
	}
}

func TestMouseClickAccountsForDevicePagination(t *testing.T) {
	m := newTestModel(t, 12)
	m.width = 120
	m.height = 12
	m.cursor = 11
	start, _ := m.deviceWindow(len(m.visibleIndices()))
	if start == 0 {
		t.Fatal("expected the device list to be paginated")
	}
	updated, _ := m.Update(tea.MouseMsg{
		Button: tea.MouseButtonLeft,
		Action: tea.MouseActionPress,
		X:      1,
		Y:      m.deviceListTop(),
	})
	m = updated.(Model)
	if m.cursor != start {
		t.Fatalf("expected first visible row to select cursor %d, got %d", start, m.cursor)
	}
}

func TestWideMultiPanelLayout(t *testing.T) {
	m := newTestModelNamed(t, "steam-deck", "steam-machine")
	m.width = 120
	m.height = 30
	m.devices[0].dev.Machine = "steamdeck.local"
	m.devices[0].statusMsg = "online"
	m.log = []string{"deployed Gridlock"}

	view := m.View()
	for _, text := range []string{"DEVICES", "DETAIL", "ACTIVITY", "steamdeck.local", "deployed Gridlock"} {
		if !strings.Contains(view, text) {
			t.Fatalf("wide layout missing %q", text)
		}
	}
	if lipgloss.Width(view) > m.width {
		t.Fatalf("layout width %d exceeds terminal width %d", lipgloss.Width(view), m.width)
	}
	if lipgloss.Height(view) > m.height {
		t.Fatalf("layout height %d exceeds terminal height %d", lipgloss.Height(view), m.height)
	}
}

func TestNarrowLayoutStacksPanels(t *testing.T) {
	m := newTestModel(t, 1)
	m.width = 72
	m.height = 30
	layout := m.panelLayout(m.headerView(), m.footerView())
	if layout.wide {
		t.Fatal("expected narrow stacked layout")
	}
	view := m.View()
	if lipgloss.Width(view) > m.width {
		t.Fatalf("stacked layout width %d exceeds terminal width %d", lipgloss.Width(view), m.width)
	}
	if lipgloss.Height(view) > m.height {
		t.Fatalf("stacked layout height %d exceeds terminal height %d", lipgloss.Height(view), m.height)
	}
}

func TestShortStackedLayoutShowsSelectedDevice(t *testing.T) {
	m := newTestModelNamed(t, "first-deck", "second-deck")
	m, _ = update(t, m, tea.WindowSizeMsg{Width: 72, Height: 13})
	for _, name := range []string{"first-deck", "second-deck"} {
		view := m.View()
		row := strings.Split(view, "\n")[m.deviceListTop()]
		if !strings.Contains(row, name) {
			t.Fatalf("device row = %q, want selected device %q", row, name)
		}
		checkViewFits(t, m, "short stacked layout")
		m = sendKey(m, "j")
	}
}

func TestMouseIgnoredDuringPrompt(t *testing.T) {
	m := newTestModel(t, 3)
	m = sendKey(m, "d")
	updated, _ := m.Update(tea.MouseMsg{Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
	m = updated.(Model)
	if m.cursor != 0 {
		t.Fatalf("expected mouse events ignored while a prompt is active, cursor moved to %d", m.cursor)
	}
}

func TestAutoRefreshTickReschedulesAndRefreshes(t *testing.T) {
	m := newTestModel(t, 1)
	m.devices[0].busy = false
	m.refreshInterval = 30 * time.Second
	updated, cmd := m.Update(autoRefreshTickMsg{})
	m = updated.(Model)
	if cmd == nil {
		t.Fatalf("expected a batched command from an auto-refresh tick")
	}

	if !m.devices[0].busy {
		t.Fatal("expected auto-refresh to mark the device busy")
	}

	updated, cmd = m.Update(autoRefreshTickMsg{})
	m = updated.(Model)
	if cmd == nil {
		t.Fatal("expected an in-flight tick to keep the timer scheduled")
	}
	if !m.devices[0].busy {
		t.Fatal("expected overlapping auto-refresh to remain suppressed")
	}
}

func TestCustomCommandDispatchUsesDeviceAsArgument(t *testing.T) {
	cfg := &config.Config{Devices: []config.Device{{
		Name: "dev", Machine: "$(printf INJECTED)", Login: "deck",
	}}}
	cli, err := client.New()
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	userCfg := &config.UserConfig{CustomCommands: []config.CustomCommand{{
		Key: "p", Name: "print machine", Command: `printf "%s" "{{.Machine}}"`,
	}}}
	m := NewWithUserConfig(cli, cfg, "", userCfg)

	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("p")})
	m = updated.(Model)
	if cmd == nil || !m.devices[0].busy {
		t.Fatal("expected custom command to run and mark device busy")
	}
	done, ok := cmd().(customCmdDoneMsg)
	if !ok {
		t.Fatalf("expected customCmdDoneMsg")
	}
	if done.err != nil {
		t.Fatalf("custom command failed: %v", done.err)
	}
	if done.output != "$(printf INJECTED)" {
		t.Fatalf("device field was interpreted as shell code: %q", done.output)
	}
}

func TestCustomCommandOutputIsBounded(t *testing.T) {
	command := config.CustomCommand{
		Key: "p", Name: "verbose", Command: "yes x | head -c 10000",
	}
	done := customCommandCmd(context.Background(), 0, 1, config.Device{}, command)().(customCmdDoneMsg)
	if done.err != nil {
		t.Fatalf("custom command failed: %v", done.err)
	}
	if len(done.output) > 4096 {
		t.Fatalf("expected bounded output, got %d bytes", len(done.output))
	}
}

func TestCustomCommandCannotShadowReservedKey(t *testing.T) {
	cfg := &config.Config{Devices: []config.Device{{Name: "dev", Machine: "deck.local"}}}
	cli, err := client.New()
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	userCfg := &config.UserConfig{CustomCommands: []config.CustomCommand{{
		Key: "/", Name: "shadow filter", Command: "echo nope",
	}}}
	m := NewWithUserConfig(cli, cfg, "", userCfg)
	if len(m.customCmds) != 0 {
		t.Fatalf("reserved key was accepted: %+v", m.customCmds)
	}
}

// TestBusyDeviceRejectsSecondOperation verifies manual device operations are
// serialized: once a device is running an operation, a second manual op on it
// is refused rather than started concurrently (see finding #4).
func TestBusyDeviceRejectsSecondOperation(t *testing.T) {
	m := newTestModel(t, 1)

	// Start a list-games op; the device is now busy under a live opID.
	m = sendKey(m, "g")
	if !m.devices[0].busy {
		t.Fatal("expected device busy after 'g'")
	}
	firstOp := m.devices[0].opID
	if firstOp == 0 {
		t.Fatal("expected a non-zero operation id")
	}

	// A register while busy must be rejected: no new command, opID unchanged,
	// and a "busy" note in the log.
	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	m = updated.(Model)
	if cmd != nil {
		t.Fatal("expected no command when acting on a busy device")
	}
	if m.devices[0].opID != firstOp {
		t.Fatalf("expected opID unchanged while busy, got %d want %d", m.devices[0].opID, firstOp)
	}
	if len(m.log) == 0 || !strings.Contains(m.log[len(m.log)-1], "busy") {
		t.Fatalf("expected a busy notice in the log, got %v", m.log)
	}
}

// TestStaleCompletionDoesNotClearNewerOperation verifies operation ids guard
// against a stale/superseded async result clearing a newer operation's busy
// state or overwriting its status (see finding #4).
func TestStaleCompletionDoesNotClearNewerOperation(t *testing.T) {
	m := newTestModel(t, 1)
	m = sendKey(m, "g") // busy under a live opID
	liveOp := m.devices[0].opID

	// A completion carrying a different (stale) opID must be ignored.
	updated, _ := m.Update(listGamesResultMsg{index: 0, opID: liveOp + 999, games: []any{"ghost"}})
	m = updated.(Model)
	if !m.devices[0].busy {
		t.Fatal("stale completion must not clear a newer operation's busy state")
	}
	logLen := len(m.log)
	updated, _ = m.Update(actionDoneMsg{index: 0, opID: liveOp + 999, action: "stale"})
	m = updated.(Model)
	if len(m.log) != logLen || !m.devices[0].busy {
		t.Fatal("stale action completion must be ignored")
	}

	// The matching completion clears busy.
	updated, _ = m.Update(listGamesResultMsg{index: 0, opID: liveOp, games: []any{}})
	m = updated.(Model)
	if m.devices[0].busy {
		t.Fatal("expected busy cleared by the matching completion")
	}
}

func TestInteractiveShellStaysBusyUntilExit(t *testing.T) {
	m := newTestModel(t, 1)
	m = sendKey(m, "enter")
	opID := m.devices[0].opID

	info := &client.ConnectionInfo{
		Address:        "deck.local",
		Login:          "deck",
		KeyPath:        "/tmp/key",
		KnownHostsPath: "/tmp/known_hosts",
	}
	updated, cmd := m.Update(connInfoMsg{index: 0, opID: opID, info: info})
	m = updated.(Model)
	if cmd == nil {
		t.Fatal("expected interactive SSH command")
	}
	if !m.devices[0].busy {
		t.Fatal("device must remain busy while interactive shell runs")
	}

	updated, _ = m.Update(shellExitedMsg{index: 0, opID: opID})
	m = updated.(Model)
	if m.devices[0].busy {
		t.Fatal("device should become idle after shell exits")
	}
}

// TestSSHArgsEndOptions checks that the interactive shell's destination
// always follows "--", so a login a device reported (connection-info) can't
// be read by ssh as an option such as -oProxyCommand.
func TestSSHArgsEndOptions(t *testing.T) {
	for _, info := range []client.ConnectionInfo{
		{Address: "deck.local", Login: "deck", KeyPath: "/k", KnownHostsPath: "/kh", StrictHostKeys: true},
		{Address: "10.0.0.2", Login: "-oProxyCommand=touch /tmp/x", KeyPath: "/k", KnownHostsPath: "/kh"},
		{Address: "-oLocalCommand=x", Login: "", KeyPath: "-k", KnownHostsPath: "/kh"},
	} {
		args := sshArgs(&info)
		n := len(args)
		if n < 2 || args[n-2] != "--" || args[n-1] != info.Login+"@"+info.Address {
			t.Fatalf("sshArgs(%+v) = %q, want ... -- login@address", info, args)
		}
		if slices.Index(args, "--") != n-2 {
			t.Fatalf("sshArgs(%+v) = %q: options after --", info, args)
		}
		strict := "StrictHostKeyChecking=no"
		if info.StrictHostKeys {
			strict = "StrictHostKeyChecking=accept-new"
		}
		if !slices.Contains(args, strict) {
			t.Fatalf("sshArgs(%+v) = %q, want %s", info, args, strict)
		}
	}
}

// TestStaleStatusResultDoesNotOverwrite verifies a stale status refresh can't
// overwrite the status of a device that has since moved on to a newer op.
func TestStaleStatusResultDoesNotOverwrite(t *testing.T) {
	m := newTestModel(t, 1)
	m.devices[0].statusMsg = "online · current"
	m.devices[0].busy = true
	m.devices[0].opID = 5 // pretend op 5 is in flight

	updated, _ := m.Update(statusResultMsg{index: 0, opID: 2, msg: "stale data"})
	m = updated.(Model)
	if m.devices[0].statusMsg != "online · current" {
		t.Fatalf("stale status overwrote current: %q", m.devices[0].statusMsg)
	}
	if !m.devices[0].busy {
		t.Fatal("stale status cleared busy for a newer op")
	}

	updated, _ = m.Update(statusResultMsg{index: 0, opID: 5, msg: "fresh data"})
	m = updated.(Model)
	if m.devices[0].statusMsg != "fresh data" || m.devices[0].busy {
		t.Fatalf("matching status not applied: msg=%q busy=%v", m.devices[0].statusMsg, m.devices[0].busy)
	}
}

// TestRefreshSkipsBusyDevices verifies a fleet refresh never disturbs a
// device that is already running an operation.
func TestRefreshSkipsBusyDevices(t *testing.T) {
	m := newTestModel(t, 2)
	m = sendKey(m, "g") // device 0 busy under a live opID
	busyOp := m.devices[0].opID

	m = sendKey(m, "s") // refresh the fleet
	if m.devices[0].opID != busyOp {
		t.Fatalf("refresh clobbered a busy device's opID: got %d want %d", m.devices[0].opID, busyOp)
	}
	if !m.devices[1].busy {
		t.Fatal("expected the idle device to be refreshed")
	}
	if m.devices[1].opID == 0 || m.devices[1].opID == busyOp {
		t.Fatalf("expected the idle device to get its own fresh opID, got %d", m.devices[1].opID)
	}
}

// TestBatchDeploySkipsBusyDevice verifies batch operations skip a device that
// is already busy rather than starting a second concurrent op on it.
func TestBatchDeploySkipsBusyDevice(t *testing.T) {
	m := newTestModel(t, 2)
	m.selected[0] = true
	m.selected[1] = true
	// Make device 0 busy out-of-band.
	m.devices[0].busy = true
	m.devices[0].opID = 42

	m = sendKey(m, "d")
	for _, r := range "batch-game" {
		m = sendKey(m, string(r))
	}
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	for _, r := range "/tmp/build" {
		m = sendKey(m, string(r))
	}
	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if cmd == nil {
		t.Fatal("expected a batched deploy for the idle device")
	}
	if m.devices[0].opID != 42 {
		t.Fatalf("busy device's op was disturbed: opID=%d", m.devices[0].opID)
	}
	if !m.devices[1].busy || m.devices[1].opID == 0 {
		t.Fatal("expected the idle device to start a deploy op")
	}
	if len(m.log) == 0 {
		t.Fatal("expected log entries")
	}
}

// sshArgvSplit is OpenSSH's argv_split (misc.c) as it parses the value of
// an -o option: whitespace separates words, single or double quotes group
// them, and a backslash escapes a quote, a backslash or (unquoted) a space.
func sshArgvSplit(s string) []string {
	var words []string
	for i := 0; i < len(s); {
		if s[i] == ' ' || s[i] == '\t' {
			i++
			continue
		}
		var word []byte
		var quote byte
		for ; i < len(s); i++ {
			c := s[i]
			if c == '\\' && i+1 < len(s) && (s[i+1] == '\'' || s[i+1] == '"' || s[i+1] == '\\' || (quote == 0 && s[i+1] == ' ')) {
				i++
				word = append(word, s[i])
			} else if quote == 0 && (c == ' ' || c == '\t') {
				break
			} else if quote == 0 && (c == '"' || c == '\'') {
				quote = c
			} else if quote != 0 && c == quote {
				quote = 0
			} else {
				word = append(word, c)
			}
		}
		words = append(words, string(word))
	}
	return words
}

// knownHostsValue is the UserKnownHostsFile value sshArgs passes, as ssh
// reads it: split into words, each with %% unescaped.
func knownHostsValue(t testing.TB, args []string) []string {
	t.Helper()
	for i, arg := range args {
		if value, ok := strings.CutPrefix(arg, "UserKnownHostsFile="); ok && i > 0 && args[i-1] == "-o" {
			words := sshArgvSplit(value)
			for j, w := range words {
				words[j] = strings.ReplaceAll(w, "%%", "%")
			}
			return words
		}
	}
	t.Fatalf("no -o UserKnownHostsFile= in %q", args)
	return nil
}

var knownHostsPaths = []string{
	"/home/user/.config/steamos-devkit/known_hosts",
	"/Users/user/Library/Application Support/steamos-devkit/known_hosts",
	"/tmp/two  spaces\ttab/known_hosts",
	`/tmp/it's "quoted"\back\slash/known_hosts`,
	"/tmp/50%/%d/known_hosts",
	"/tmp/#hash/known_hosts",
}

// TestSSHArgsKnownHostsPathIsOneFile checks that the known_hosts path
// reaches ssh as one file however it is spelled. ssh splits an -o value at
// whitespace, so macOS's ~/Library/Application Support path used to become
// two files and the pinned host keys were never checked.
func TestSSHArgsKnownHostsPathIsOneFile(t *testing.T) {
	for _, path := range knownHostsPaths {
		info := client.ConnectionInfo{Address: "192.0.2.1", Login: "deck", KeyPath: "/k", KnownHostsPath: path}
		if got := knownHostsValue(t, sshArgs(&info)); len(got) != 1 || got[0] != path {
			t.Errorf("known_hosts %q reaches ssh as %q", path, got)
		}
	}
}

// TestSSHArgsKnownHostsPathWithRealSSH asks the local ssh client how it
// reads the options (ssh -G prints the resolved configuration and exits
// without connecting). ssh -G joins several files with one space, so a
// path with two spaces in a row shows whether it stayed one file.
func TestSSHArgsKnownHostsPathWithRealSSH(t *testing.T) {
	sshPath, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("no ssh client")
	}
	for _, path := range []string{
		"/Users/user/Library/Application  Support/steamos-devkit/known_hosts",
		"/tmp/50%/known_hosts",
	} {
		info := client.ConnectionInfo{Address: "192.0.2.1", Login: "deck", KeyPath: "/nonexistent", KnownHostsPath: path}
		args := append([]string{"-G", "-F", "/dev/null"}, sshArgs(&info)...)
		out, err := exec.Command(sshPath, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("ssh -G with %q: %v: %s", path, err, out)
		}
		var got string
		for _, line := range strings.Split(string(out), "\n") {
			if value, ok := strings.CutPrefix(line, "userknownhostsfile "); ok {
				got = value
			}
		}
		if got != path {
			t.Errorf("ssh reads known_hosts %q as %q", path, got)
		}
	}
}

// FuzzSSHArgs checks, for any connection-info values, that the
// destination stays the one word after "--" and the known_hosts path
// reaches ssh as exactly one file.
func FuzzSSHArgs(f *testing.F) {
	for _, path := range knownHostsPaths {
		f.Add("deck", "192.0.2.1", path, false)
	}
	f.Add("-oProxyCommand=x", "-oLocalCommand=y", "/kh", true)
	f.Fuzz(func(t *testing.T, login, address, knownHosts string, strict bool) {
		if strings.ContainsRune(knownHosts, 0) {
			return // not a path
		}
		info := client.ConnectionInfo{Address: address, Login: login, KeyPath: "/k", KnownHostsPath: knownHosts, StrictHostKeys: strict}
		args := sshArgs(&info)
		n := len(args)
		if args[n-2] != "--" || slices.Index(args, "--") != n-2 || args[n-1] != login+"@"+address {
			t.Fatalf("sshArgs = %q: destination is not the one word after --", args)
		}
		if got := knownHostsValue(t, args); len(got) != 1 || got[0] != knownHosts {
			t.Fatalf("known_hosts %q reaches ssh as %q", knownHosts, got)
		}
	})
}
