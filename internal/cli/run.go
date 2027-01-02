package cli

import (
	"context"
	"errors"
	"flag"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
)

func (a *App) cmdRun(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	step := fs.Bool("step", false, "run at most one node")
	dryRun := fs.Bool("dry-run", false, "print facts, matched rules, and effects without writing")
	envName := fs.String("env", "", "environment name")
	trackerName := fs.String("tracker", "", "tracker name")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() < 1 {
		return &ExitError{Code: 2, Err: errors.New("usage: factory run <task> [--step] [--dry-run] [--env E] [--tracker T]")}
	}
	ref := parseTaskRef(fs.Arg(0), *trackerName)
	def, err := plugins.LoadDefinition(a.Reg, dir)
	if err != nil {
		return err
	}
	if err := a.checkEngineVersion(def); err != nil {
		return err
	}
	surf, _, err := a.resolveSurface(def, surfaceOverride)
	if err != nil {
		return err
	}
	if !*dryRun && hostsLoop(surf) { // the run and the commands of its agent use one version
		if def, err = plugins.PinDefinition(ctx, a.Reg, def); err != nil {
			return err
		}
	}
	// The environment stays as given: the surface binds it by scope when --env is omitted.
	res, err := surf.RunTask(ctx, def, ref, core.RunOpts{Step: *step, DryRun: *dryRun, Environment: *envName})
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSON(a.Stdout, res)
	}
	if res != nil {
		printTickResult(a.Stdout, res)
	}
	return nil
}
