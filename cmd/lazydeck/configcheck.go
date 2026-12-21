package main

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/kevintcoughlin/lazydeck/internal/config"
	"github.com/kevintcoughlin/lazydeck/internal/tui"
)

// errConfigProblems is returned when `lazydeck config check` found
// problems. The report is already printed, so main only sets the exit
// status.
var errConfigProblems = errors.New("config check failed")

// runConfig implements `lazydeck config check`.
func runConfig(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] != "check" {
		return errors.New("usage: lazydeck config check [--strict] [--devices PATH] [--user-config PATH] [--registry PATH]")
	}
	fs := flag.NewFlagSet("config check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	strict := fs.Bool("strict", false, "exit non-zero on warnings too, not only errors")
	devices := fs.String("devices", "", "devices.toml to check (default: the one lazydeck loads)")
	userConfig := fs.String("user-config", "", "config.yml to check (default: the one lazydeck loads)")
	registry := fs.String("registry", "", "shared device registry to check (overrides $LAZYDECK_REGISTRY and devices.toml's registry)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}

	reports, err := config.Check(config.CheckOptions{
		DevicesPath:    *devices,
		UserConfigPath: *userConfig,
		Registry:       *registry,
		ReservedKey:    tui.IsReservedKey,
	})
	if err != nil {
		return err
	}
	errs, warnings := printConfigReports(stdout, reports)
	if errs > 0 || (*strict && warnings > 0) {
		return errConfigProblems
	}
	return nil
}

// printConfigReports writes one block per file and a closing tally, and
// returns the number of errors and warnings. Findings can quote the files'
// contents, so everything is passed through tui.Clean before it reaches
// the terminal.
func printConfigReports(w io.Writer, reports []config.FileReport) (errs, warnings int) {
	for _, r := range reports {
		line := r.Label
		if r.Path != "" {
			line += " " + r.Path
		}
		if r.Summary != "" {
			line += ": " + r.Summary
		}
		_, _ = fmt.Fprintln(w, tui.Clean(line))
		if len(r.Findings) == 0 {
			_, _ = fmt.Fprintln(w, "  ok")
		}
		for _, f := range r.Findings {
			switch f.Severity {
			case config.SeverityError:
				errs++
			case config.SeverityWarning:
				warnings++
			}
			_, _ = fmt.Fprintf(w, "  %s: %s\n", f.Severity, tui.Clean(f.Message))
		}
	}
	if errs == 0 && warnings == 0 {
		_, _ = fmt.Fprintln(w, "no problems found")
	} else {
		_, _ = fmt.Fprintf(w, "%s, %s\n", countNoun(errs, "error"), countNoun(warnings, "warning"))
	}
	return errs, warnings
}

func countNoun(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}
