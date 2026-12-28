package tui

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/kevintcoughlin/lazydeck/internal/config"
)

// Quitting must cancel the command context and tear down the process group,
// not only the direct shell. A background sleep is the grandchild uv/python
// would leave behind (ssh, rsync) if only the parent were killed.
func TestQuitTerminatesCustomCommandProcessGroup(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "grandchild.pid")
	// {{"$!"}} is a template string so Expand does not treat $! as a variable.
	script := `sleep 120 & echo {{"$!"}} > '` + pidFile + `'; wait`

	cfg := &config.Config{Devices: []config.Device{{
		Name: "dev", Machine: "deck.local", Login: "deck",
	}}}
	userCfg := &config.UserConfig{CustomCommands: []config.CustomCommand{{
		Key: "p", Name: "sleep", Command: script,
	}}}
	m := NewWithUserConfig(nil, cfg, "", userCfg)

	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("p")})
	m = updated.(Model)
	if cmd == nil || !m.devices[0].busy {
		t.Fatal("expected the custom command to start")
	}
	finished := make(chan tea.Msg, 1)
	go func() { finished <- cmd() }()

	pid := waitForPID(t, pidFile)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })

	updated, quit := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("q")})
	m = updated.(Model)
	if m.commandContext().Err() == nil {
		t.Fatal("quit left the command context running")
	}
	if quit == nil {
		t.Fatal("expected a quit command")
	}
	if _, ok := quit().(tea.QuitMsg); !ok {
		t.Fatal("expected QuitMsg")
	}

	// Same call main makes after the Bubble Tea program returns.
	m.Shutdown()

	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("command did not return after shutdown")
	}
	if !waitForProcessGone(pid, time.Second) {
		t.Fatalf("grandchild pid %d still running after quit", pid)
	}
}

// Bubble Tea drops commands it has not started when the program quits: "s"
// and ctrl+c arriving together can quit before the refresh batch is run.
// Shutdown used to wait its whole budget for such a command, so quitting
// froze for 15 seconds.
func TestShutdownDoesNotWaitForCommandsNeverStarted(t *testing.T) {
	cfg := &config.Config{Devices: []config.Device{{Name: "dev", Machine: "deck.local"}}}
	m := NewWithUserConfig(nil, cfg, "", nil)
	ran := false
	dropped := m.track(func() tea.Msg { ran = true; return nil })

	done := make(chan struct{})
	go func() { m.Shutdown(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown is waiting for a command that was never started")
	}

	// One Bubble Tea gets to only after Shutdown must not start a process
	// that nothing would wait for.
	dropped()
	if ran {
		t.Error("a command ran after Shutdown")
	}
}

func waitForPID(t *testing.T, pidFile string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(pidFile)
		if err == nil {
			if s := strings.TrimSpace(string(data)); s != "" {
				pid, err := strconv.Atoi(s)
				if err == nil && pid > 0 {
					return pid
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for grandchild pid file")
	return 0
}

func waitForProcessGone(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// The terminal is in raw mode, so ctrl+c arrives as a key, never as SIGINT.
// It has to quit from every mode, not only the device list: in a prompt or
// the filter the text input swallowed it, and the wizard ignored it.
func TestCtrlCQuitsFromEveryMode(t *testing.T) {
	cfg := &config.Config{Devices: []config.Device{{Name: "dev", Machine: "deck.local"}}}
	press := func(key string) func(Model) Model {
		return func(m Model) Model {
			u, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
			return u.(Model)
		}
	}
	cases := map[string]func(Model) Model{
		"device list":   func(m Model) Model { return m },
		"deploy prompt": press("d"),
		"filter":        press("/"),
		"help":          press("?"),
		"add-device wizard": func(m Model) Model {
			m.mode = modeWizard
			m.wizard = wizardState{loading: true}
			return m
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			m := setup(NewWithUserConfig(nil, cfg, "", nil))
			_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
			if cmd == nil {
				t.Fatal("ctrl+c returned no command: the TUI keeps running")
			}
			if _, ok := cmd().(tea.QuitMsg); !ok {
				t.Fatal("ctrl+c did not quit")
			}
		})
	}
}
