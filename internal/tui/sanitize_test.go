package tui

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/kevintcoughlin/lazydeck/internal/client"
)

func TestCleanMakesControlCharactersVisible(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"plain text is untouched", "deck-01 online", "deck-01 online"},
		{"non-ASCII text is untouched", "naïve — 日本語 🙂", "naïve — 日本語 🙂"},
		{"OSC 52 clipboard write", "a\x1b]52;c;aGk=\x07b", "a␛]52;c;aGk=␇b"},
		{"CSI clear screen", "\x1b[2J\x1b[H", "␛[2J␛[H"},
		{"line breaks and tabs become spaces", "one\ntwo\r\nthree\tfour", "one two  three four"},
		{"NUL and DEL", "a\x00b\x7fc", "a␀b␡c"},
		{"C1 CSI as a code point", "a\u009b2Jb", "a�2Jb"},
		{"raw 8-bit CSI byte", "a\x9b2Jb", "a�2Jb"},
		{"truncated UTF-8", "caf\xc3", "caf�"},
		{"empty", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := clean(tc.in); got != tc.want {
				t.Errorf("clean(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// hasControl reports whether the terminal would act on anything in s that
// the test's own text put there. Styling added by lipgloss is ESC followed
// by "[...m", so the payloads below use sequences that are never styling.
func hasControl(s string) bool {
	return strings.Contains(s, "\x1b]") || strings.Contains(s, "\x1b[2J") || strings.ContainsAny(s, "\x07\x00\r")
}

const hostile = "evil\x1b]52;c;aGk=\x07\x1b[2J\rdeck"

// A devkit's mDNS name comes from anything on the LAN. It must not reach
// the terminal with its escape sequences, in the wizard or after being
// added.
func TestWizardDrawsAndSavesACleanedDiscoveredName(t *testing.T) {
	m := newTestModel(t, 0)
	m = sendKey(m, "a")
	m, _ = update(t, m, discoverResultMsg{forWizard: true, found: []client.DiscoveredDevice{
		{Name: hostile, Address: "192.0.2.1", Port: 32000},
	}})
	if v := m.View(); hasControl(v) {
		t.Errorf("wizard view carries a control sequence:\n%q", v)
	} else if !strings.Contains(v, "evil␛]52;c;aGk=␇␛[2J deck") {
		t.Errorf("wizard view should show the name with visible control pictures:\n%s", v)
	}

	// A sweep's answer fills a wizard still waiting for one.
	waiting := m
	waiting.wizard.loading = true
	failed, _ := update(t, waiting, discoverResultMsg{forWizard: true, err: errors.New("boom\x1b[2J")})
	if v := failed.View(); hasControl(v) || !strings.Contains(v, "discover failed: boom␛[2J") {
		t.Errorf("failed wizard view:\n%q", v)
	}

	m, _ = update(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if len(m.devices) != 1 {
		t.Fatalf("expected the device to be added, got %d", len(m.devices))
	}
	if name := m.devices[0].dev.Name; hasControl(name) || name != "evil␛]52;c;aGk=␇␛[2J deck" {
		t.Errorf("saved device name = %q, want it cleaned", name)
	}
	if v := m.View(); hasControl(v) {
		t.Errorf("main view carries a control sequence after the add:\n%q", v)
	}
}

// Status text, errors, command output and game names come from a device.
func TestPanelsDrawDeviceTextCleaned(t *testing.T) {
	m := newTestModel(t, 1)

	id, _ := m.beginOp(0)
	m, _ = update(t, m, statusResultMsg{index: 0, opID: id, msg: "online " + hostile})
	if v := m.View(); hasControl(v) {
		t.Errorf("status text reached the view uncleaned:\n%q", v)
	}

	id, _ = m.beginOp(0)
	m, _ = update(t, m, statusResultMsg{index: 0, opID: id, err: errors.New("ssh: " + hostile)})
	if v := m.View(); hasControl(v) {
		t.Errorf("error text reached the view uncleaned:\n%q", v)
	}

	id, _ = m.beginOp(0)
	m, _ = update(t, m, customCmdDoneMsg{index: 0, opID: id, name: "dump", output: "line one\nline two\x1b[2J\n" + hostile})
	if got := lastLog(m); hasControl(got) || strings.Contains(got, "\n") {
		t.Errorf("custom command output in the log = %q, want one clean line", got)
	}

	id, _ = m.beginOp(0)
	m, _ = update(t, m, listGamesResultMsg{index: 0, opID: id, games: []any{hostile}})
	if v := m.View(); hasControl(v) {
		t.Errorf("game name reached the view uncleaned:\n%q", v)
	}
}

func FuzzClean(f *testing.F) {
	for _, seed := range []string{"", "plain", hostile, "x\r\ny\tz", "\xff\xfe", "a\u009bb", "日本語"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, in string) {
		out := clean(in)
		if !utf8.ValidString(out) {
			t.Fatalf("clean(%q) = %q, not valid UTF-8", in, out)
		}
		for _, r := range out {
			if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
				t.Fatalf("clean(%q) = %q, still holds control character %U", in, out, r)
			}
		}
		if again := clean(out); again != out {
			t.Fatalf("clean is not stable: %q then %q", out, again)
		}
		if !strings.ContainsFunc(in, func(r rune) bool { return r < 0x20 || (r >= 0x7f && r <= 0x9f) || r == utf8.RuneError }) && out != in {
			t.Fatalf("clean(%q) changed clean text to %q", in, out)
		}
	})
}

// A variation selector widens the character before it: "☁" is one cell,
// "☁\ufe0f" two. Measured a rune at a time, truncate kept twice as many
// cells as asked for and the row wrapped. Found by FuzzTruncate.
func TestTruncateCountsVariationSelectors(t *testing.T) {
	for _, s := range []string{
		strings.Repeat("☁\ufe0f", 8) + "abc",
		"x☁\ufe0f" + strings.Repeat("y", 20),
		"a\ufe0fbcdefgh",
		strings.Repeat("1\ufe0f\u20e3", 6),
	} {
		for n := 0; n < 12; n++ {
			if got := truncate(s, n); lipgloss.Width(got) > n+1 {
				t.Errorf("truncate(%q, %d) = %q, %d cells", s, n, got, lipgloss.Width(got))
			}
		}
	}
}

// FuzzTruncate checks every row truncate draws: at most n cells plus the
// ellipsis, a prefix of the cleaned text, and nothing a terminal would act
// on. Device names, status, errors and game names all reach the panels
// through it.
func FuzzTruncate(f *testing.F) {
	f.Add("deck-01 online", 10)
	f.Add("☁\ufe0f☁\ufe0f☁\ufe0fabc", 3)
	f.Add("宽字符宽字符", 5)
	f.Add(hostile, 6)
	f.Add("\xff\xfe\x9b31m\u200d\U0001F468\u200d\U0001F469\u200d\U0001F467", 4)
	f.Fuzz(func(t *testing.T, s string, n int) {
		n = int(uint(n) % 300)
		got := truncate(s, n)
		cleaned := clean(s)
		if w := lipgloss.Width(got); w > n+1 {
			t.Fatalf("truncate(%q, %d) = %q is %d cells", s, n, got, w)
		}
		if got != cleaned && !strings.HasPrefix(cleaned, strings.TrimSuffix(got, "…")) {
			t.Fatalf("truncate(%q, %d) = %q is not a prefix of %q", s, n, got, cleaned)
		}
		if strings.ContainsAny(got, "\x1b\x07\x00\r\n") || !utf8.ValidString(got) {
			t.Fatalf("truncate(%q, %d) = %q carries a control character", s, n, got)
		}
		for _, r := range got {
			if r >= 0x80 && r <= 0x9f {
				t.Fatalf("truncate(%q, %d) = %q carries C1 %U", s, n, got, r)
			}
		}
	})
}
