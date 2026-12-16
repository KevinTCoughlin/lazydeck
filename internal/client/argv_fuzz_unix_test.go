//go:build unix

package client

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// parsedArgv is what argparse makes of a cli.py argv when every option is
// a "--flag=value" token: the subcommand, each option's value, the bare
// boolean flags, and --argv's REMAINDER.
type parsedArgv struct {
	command string
	values  map[string]string
	flags   []string
	argv    []string
}

// parseCLIArgv models the argparse rules that matter here: a token that
// starts with '-' is always an option, "--flag=value" binds everything
// after the first '=' to the flag, and --argv swallows the rest verbatim.
// A value-bearing flag given as a separate token is reported as an error,
// because argparse would read a following '-'-prefixed value as another
// option and exit 2.
func parseCLIArgv(t *testing.T, tokens []string) parsedArgv {
	t.Helper()
	if len(tokens) == 0 || strings.HasPrefix(tokens[0], "-") {
		t.Fatalf("argv %q does not start with a subcommand", tokens)
	}
	p := parsedArgv{command: tokens[0], values: map[string]string{}}
	for i := 1; i < len(tokens); i++ {
		tok := tokens[i]
		switch {
		case tok == "--argv":
			p.argv = append([]string{}, tokens[i+1:]...)
			return p
		case tok == "--delete-extraneous":
			p.flags = append(p.flags, tok)
		case strings.HasPrefix(tok, "--") && strings.Contains(tok, "="):
			key, value, _ := strings.Cut(tok[2:], "=")
			if _, dup := p.values[key]; dup {
				t.Fatalf("argv %q repeats --%s", tokens, key)
			}
			p.values[key] = value
		default:
			t.Fatalf("argv %q: token %q is not a --flag=value option, so argparse could misread it", tokens, tok)
		}
	}
	return p
}

func hasKey(m map[string]string, key string) bool {
	_, ok := m[key]
	return ok
}

// FuzzCLIArgv checks that whatever device, login, game name, directory,
// screenshot prefix (the name argument) or remote command a caller passes,
// each one reaches cli.py as exactly that option's value, never as an
// option of its own.
func FuzzCLIArgv(f *testing.F) {
	for _, seed := range [][5]string{
		{"deck.local", "deck", "Game_1", "/build", "echo hi"},
		{"-m", "-l", "-x", "-d", "-ls"},
		{"--argv", "--login=x", "--name", "--directory=/x", "--cmd"},
		{"a=b", "=", "x=y=z", "./rel dir", "a b 'c' \"d\""},
		{"", "", "", "", ""},
		{"deck; rm -rf ~", "$(id)", "a\nb", "~/build", "-oProxyCommand=x"},
	} {
		f.Add(seed[0], seed[1], seed[2], seed[3], seed[4])
	}
	fake := newFakeUV(f, `{"ok":true,"data":{}}`, 0)
	ctx := context.Background()
	f.Fuzz(func(t *testing.T, machine, login, name, dir, remote string) {
		for _, s := range []string{machine, login, name, dir, remote} {
			if strings.ContainsRune(s, 0) {
				t.Skip("an argv entry cannot hold a NUL byte")
			}
		}
		c := fake.client
		withLogin := func(p parsedArgv) {
			t.Helper()
			got, ok := p.values["login"]
			if login == "" && ok || login != "" && got != login {
				t.Fatalf("%s: login = %q (present %v), want %q", p.command, got, ok, login)
			}
		}
		check := func(command string, call func() error, want map[string]string, wantArgv []string) {
			t.Helper()
			_ = call() // the shape of the reply doesn't matter, only the argv uv saw
			p := parseCLIArgv(t, fake.cliArgs(t))
			if p.command != command {
				t.Fatalf("command = %q, want %q", p.command, command)
			}
			for key, value := range want {
				if p.values[key] != value {
					t.Fatalf("%s: --%s = %q, want %q", command, key, p.values[key], value)
				}
			}
			if command != "register" {
				withLogin(p)
			}
			if !slices.Equal(p.argv, wantArgv) {
				t.Fatalf("%s: argv = %q, want %q", command, p.argv, wantArgv)
			}
		}

		check("status", func() error { _, err := c.Status(ctx, machine, login); return err },
			map[string]string{"machine": machine}, nil)
		check("connection-info", func() error { _, err := c.ConnectionInfo(ctx, machine, login); return err },
			map[string]string{"machine": machine}, nil)
		check("register", func() error { return c.Register(ctx, machine) },
			map[string]string{"machine": machine}, nil)
		check("launch", func() error { return c.Launch(ctx, machine, login, name) },
			map[string]string{"machine": machine, "name": name}, nil)
		check("delete", func() error { return c.Delete(ctx, machine, login, name) },
			map[string]string{"machine": machine, "name": name}, nil)
		check("sync-logs", func() error { return c.SyncLogs(ctx, machine, login, name, dir) },
			map[string]string{"machine": machine, "name": name, "directory": localDir(dir)}, nil)
		check("screenshot", func() error { _, err := c.Screenshot(ctx, machine, login, dir, name); return err },
			map[string]string{"machine": machine, "directory": localDir(dir)}, nil)
		if p := parseCLIArgv(t, fake.cliArgs(t)); name == "" && hasKey(p.values, "prefix") || name != "" && p.values["prefix"] != name {
			t.Fatalf("screenshot: --prefix = %q, want %q", p.values["prefix"], name)
		}
		check("run", func() error { _, err := c.RunCommand(ctx, machine, login, remote); return err },
			map[string]string{"machine": machine, "cmd": remote}, nil)
		gameArgv := []string{remote, "-x", "--argv"}
		check("deploy", func() error { return c.Deploy(ctx, machine, login, name, dir, true, gameArgv) },
			map[string]string{"machine": machine, "name": name, "directory": localDir(dir)}, gameArgv)
	})
}
