// Package cli implements the factory binary commands for both engine-driven
// orchestration (deploy/start/stop/undeploy/run) and agent-driven transitions
// (begin/outcome --apply/tick/mcp).
package cli

import (
	"context"
	"flag"
	"fmt"
	"os"
)

// Run parses global flags and dispatches one subcommand.
func (a *App) Run(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("factory", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	dir := fs.String("C", ".", "factory definition directory")
	factoryName := fs.String("F", "", "registered factory name (from factory registry list)")
	surfaceOverride := fs.String("surface", "", "override configured surface")
	jsonOut := fs.Bool("json", false, "output JSON where supported")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	rest := fs.Args()
	if len(rest) == 0 {
		a.printUsage()
		return nil
	}
	dirExplicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "C" {
			dirExplicit = true
		}
	})
	resolvedDir, err := resolveFactoryDir(*dir, *factoryName, dirExplicit)
	if err != nil {
		return err
	}
	// An agent runs inside its project checkout, which may carry a copy of the definition, and
	// names the trusted one in FACTORY_DIR. It wins over the working directory unless -C or -F
	// chooses explicitly.
	if !dirExplicit && *factoryName == "" {
		if envDir := os.Getenv("FACTORY_DIR"); envDir != "" {
			resolvedDir = envDir
		}
	}
	name := rest[0]
	cmd, ok := commands()[name]
	if !ok {
		return &ExitError{Code: 2, Err: fmt.Errorf("unknown command %q (run 'factory help')", name)}
	}
	inv := invocation{dir: resolvedDir, surface: *surfaceOverride, factory: *factoryName, args: rest[1:], json: *jsonOut}
	if cmd.place(a, inv.args) == PlaceState {
		exit, forwarded, err := a.forward(ctx, inv, name)
		if err != nil {
			return err
		}
		if forwarded {
			if exit != 0 {
				return &ExitError{Code: exit}
			}
			return nil
		}
	}
	return cmd.run(a, ctx, inv)
}

type stringSliceFlag []string
