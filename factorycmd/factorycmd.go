// Package factorycmd runs the factory CLI with the built-in plugins plus plugins supplied by the caller,
// so a third party can build its own binary with extra compiled plugins.
package factorycmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/cli"
)

// Main runs the CLI on os.Args and exits the process with its exit code.
func Main(extra ...core.Plugin) {
	os.Exit(Run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr, extra...))
}

// Run runs one CLI invocation and returns the process exit code. Errors are printed to stderr.
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, extra ...core.Plugin) int {
	app, err := cli.NewApp(stdin, stdout, stderr, extra...)
	if err != nil {
		fmt.Fprintf(stderr, "factory: %v\n", err)
		return 1
	}
	err = app.Run(ctx, args)
	if err == nil {
		return 0
	}
	var exitErr *cli.ExitError
	if errors.As(err, &exitErr) {
		if exitErr.Err != nil {
			fmt.Fprintf(stderr, "factory: %v\n", exitErr.Err)
		}
		return exitErr.Code
	}
	fmt.Fprintf(stderr, "factory: %v\n", err)
	return 1
}
