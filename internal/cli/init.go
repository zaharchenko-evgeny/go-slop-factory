package cli

import (
	"errors"
	"flag"
	"fmt"

	"github.com/zaharchenko-evgeny/go-slop-factory/internal/embedded"
)

func (a *App) cmdInit(dir string, args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	tracker := fs.String("tracker", "markdown", "tracker adapter (markdown, sqlite, github-issues, youtrack)")
	surface := fs.String("surface", "local", "surface type (local, air)")
	tmpl := fs.String("template", "minimal", "template name (minimal, multi-repo)")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() < 1 {
		return &ExitError{Code: 2, Err: errors.New("usage: factory init <name> [--tracker T] [--surface S] [--template minimal|multi-repo]")}
	}
	name := fs.Arg(0)
	written, err := embedded.InitTemplate(*tmpl, dir, name, *tracker, *surface)
	if err != nil {
		return err
	}
	for _, p := range written {
		fmt.Fprintf(a.Stdout, "created %s\n", p)
	}
	a.maybeRegisterDir(dir)
	return nil
}
