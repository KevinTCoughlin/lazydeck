package tui

import (
	"strings"
	"unicode/utf8"
)

// clean makes text from outside lazydeck safe to draw on one row.
//
// The TUI shows text it does not control: the names devkits announce over
// mDNS (anything on the LAN can announce one), status and error text from a
// device, the output of a custom command, and the names of deployed games.
// The terminal would obey a control character in any of it, so an escape
// sequence could move the cursor, clear the screen, retitle the window or,
// through OSC 52, write the clipboard.
//
// Line breaks and tabs become a space, so multi-line output stays on its
// row. Other control characters become their visible Unicode control
// pictures (ESC is shown as ␛). The C1 controls and bytes that are not valid
// UTF-8 become U+FFFD.
func clean(s string) string {
	// Almost all text is plain ASCII with nothing to replace. Return it as
	// it is, without copying.
	plain := true
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 || c >= 0x7f {
			plain = false
			break
		}
	}
	if plain {
		return s
	}

	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		switch {
		case r == utf8.RuneError && size == 1:
			b.WriteRune(utf8.RuneError)
		case r == '\n' || r == '\r' || r == '\t':
			b.WriteByte(' ')
		case r < 0x20:
			b.WriteRune(0x2400 + r) // control pictures: ␀ … ␟
		case r == 0x7f:
			b.WriteRune(0x2421) // ␡
		case r >= 0x80 && r <= 0x9f:
			// U+009B is CSI and U+009D is OSC on terminals that honour
			// 8-bit controls.
			b.WriteRune(utf8.RuneError)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Clean is clean for text lazydeck prints outside the TUI, such as `lazydeck
// config check` quoting a config file's contents back to the terminal.
func Clean(s string) string {
	return clean(s)
}
