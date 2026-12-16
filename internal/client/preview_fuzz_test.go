package client

import (
	"slices"
	"testing"
)

// shellWords splits a command line the way a POSIX shell does for the
// quoting shellQuote produces: unquoted text, '...' and backslash escapes
// outside quotes. ok is false for anything it cannot read, such as an
// unterminated quote or an unquoted character a shell would act on.
func shellWords(line string) (words []string, ok bool) {
	var word []byte
	inWord := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case c == ' ':
			if inWord {
				words = append(words, string(word))
				word, inWord = nil, false
			}
		case c == '\'':
			end := i + 1
			for end < len(line) && line[end] != '\'' {
				end++
			}
			if end == len(line) {
				return nil, false
			}
			word = append(word, line[i+1:end]...)
			inWord = true
			i = end
		case c == '\\':
			if i+1 == len(line) {
				return nil, false
			}
			i++
			word = append(word, line[i])
			inWord = true
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			c == '_', c == '@', c == '%', c == '+', c == '=', c == ':', c == ',', c == '.', c == '/', c == '-':
			word = append(word, c)
			inWord = true
		default:
			return nil, false // a shell would act on this character
		}
	}
	if inWord {
		words = append(words, string(word))
	}
	return words, true
}

func TestPreviewQuotesShellWords(t *testing.T) {
	c := &Client{PythonDir: "/opt/lazy deck/python"}
	got := c.Preview(DeleteArgs("192.0.2.1", "", "x; rm -rf ~")...)
	want := "uv run --no-dev --project '/opt/lazy deck/python' python cli.py delete --machine=192.0.2.1 '--name=x; rm -rf ~'"
	if got != want {
		t.Errorf("Preview:\n got %s\nwant %s", got, want)
	}
	if got := shellQuote("it's"); got != `'it'\''s'` {
		t.Errorf("shellQuote(it's) = %s", got)
	}
	if got := shellQuote(""); got != "''" {
		t.Errorf("shellQuote(\"\") = %s", got)
	}
}

// FuzzPreview checks that the delete preview a TUI user sees reads back,
// word for word, as the argv the client runs, whatever the machine, login
// or game name, so nothing in them can pass for a separate shell command.
func FuzzPreview(f *testing.F) {
	f.Add("192.0.2.1", "deck", "MyGame", "/opt/lazydeck/python")
	f.Add("deck.local", "", "x; rm -rf ~", "/Users/me/Library/Application Support/lazydeck/python")
	f.Add("$(id)", "`id`", "it's \"quoted\" \\ $HOME", "")
	f.Add("-oProxyCommand=x", "-l", "--", "/tmp/a'b")
	f.Fuzz(func(t *testing.T, machine, login, name, pythonDir string) {
		c := &Client{PythonDir: pythonDir}
		args := DeleteArgs(machine, login, name)
		preview := c.Preview(args...)
		words, ok := shellWords(preview)
		want := append([]string{"uv"}, c.uvArgs(args...)...)
		if !ok || !slices.Equal(words, want) {
			t.Fatalf("Preview(%q) = %s\nreads as %q (ok=%v), want %q", args, preview, words, ok, want)
		}
	})
}
