// Package cli implements the factory binary commands for both engine-driven
// orchestration (deploy/start/stop/undeploy/run) and agent-driven transitions
// (begin/outcome --apply/tick/mcp).
package cli

import (
	"context"
	"flag"
	"fmt"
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
	return a.dispatch(ctx, resolvedDir, *surfaceOverride, rest[0], rest[1:], *jsonOut, *factoryName)
}

// dispatch routes one subcommand; factoryName is set only by -F, which filters `overview`.
func (a *App) dispatch(ctx context.Context, dir, surfaceOverride, cmd string, subArgs []string, jsonOut bool, factoryName string) error {
	switch cmd {
	case "help", "-h", "--help":
		a.printUsage()
		return nil
	case "plugins":
		return a.cmdPlugins(subArgs, jsonOut)
	case "init":
		return a.cmdInit(dir, subArgs)
	case "skills":
		return a.cmdSkills(dir, subArgs)
	case "doctor":
		return a.cmdDoctor(dir, surfaceOverride, jsonOut)
	case "validate":
		return a.cmdValidate(dir, surfaceOverride, subArgs, jsonOut)
	case "deploy":
		return a.cmdDeploy(ctx, dir, surfaceOverride, subArgs, jsonOut)
	case "undeploy":
		return a.cmdUndeploy(ctx, dir, surfaceOverride, subArgs, jsonOut)
	case "start":
		return a.cmdStart(ctx, dir, surfaceOverride, subArgs, jsonOut)
	case "stop":
		return a.cmdStop(ctx, dir, surfaceOverride, subArgs, jsonOut)
	case "halt":
		return a.cmdHalt(ctx, dir, surfaceOverride, subArgs, jsonOut)
	case "resume":
		return a.cmdResume(ctx, dir, surfaceOverride, jsonOut)
	case "status":
		return a.cmdStatus(ctx, dir, surfaceOverride, jsonOut)
	case "overview":
		return a.cmdOverview(ctx, dir, surfaceOverride, factoryName, subArgs, jsonOut)
	case "registry":
		return a.cmdRegistry(subArgs, jsonOut)
	case "task":
		return a.cmdTask(ctx, dir, surfaceOverride, subArgs, jsonOut)
	case "run":
		return a.cmdRun(ctx, dir, surfaceOverride, subArgs, jsonOut)
	case "trigger":
		return a.cmdTrigger(ctx, dir, surfaceOverride, subArgs, jsonOut)
	case "begin":
		return a.cmdBegin(ctx, dir, surfaceOverride, subArgs)
	case "describe":
		return a.cmdDescribe(dir, surfaceOverride, subArgs, jsonOut)
	case "outcome":
		return a.cmdOutcome(ctx, dir, surfaceOverride, subArgs, jsonOut)
	case "ask":
		return a.cmdAsk(ctx, dir, surfaceOverride, subArgs)
	case "tick":
		return a.cmdTick(ctx, dir, surfaceOverride, subArgs, jsonOut)
	case "reconcile": // alias for `tick --all`
		return a.cmdTick(ctx, dir, surfaceOverride, append([]string{"--all"}, subArgs...), jsonOut)
	case "replay":
		return a.cmdReplay(ctx, dir, subArgs, jsonOut)
	case "mcp":
		return a.cmdMCP(ctx, dir, subArgs)
	case "ui":
		return a.cmdUI(ctx, dir, subArgs)
	case "tui":
		return a.cmdTUI(ctx, dir, surfaceOverride, subArgs)
	case "analyze":
		return a.cmdAnalyze(ctx, dir, subArgs, jsonOut)
	case "eval":
		return a.cmdEval(ctx, dir, subArgs, jsonOut)
	default:
		return &ExitError{Code: 2, Err: fmt.Errorf("unknown command %q (run 'factory help')", cmd)}
	}
}

type stringSliceFlag []string
