package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/askkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// cmdBegin checks fresh facts and confirms whether a node is eligible to start right now.
// Exits with ExitIneligible (10) if the gate rejects the node.
func (a *App) cmdBegin(ctx context.Context, dir, surfaceOverride string, args []string) error {
	fs := flag.NewFlagSet("begin", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	envName := fs.String("env", "", "environment name")
	taskArg := fs.String("task", "", "task ID (or tracker:id)")
	trackerName := fs.String("tracker", "", "tracker name")
	nodeName := fs.String("node", "", "workflow node name")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if *nodeName == "" {
		return &ExitError{Code: 2, Err: errors.New("usage: factory begin --node NODE [--task ID] [--env ENV] [--tracker T]")}
	}
	def, err := plugins.LoadDefinition(dir)
	if err != nil {
		return err
	}
	cw, err := core.Compile(def, a.Reg)
	if err != nil {
		return err
	}
	nodeSpec, ok := def.Workflow.Nodes[*nodeName]
	if !ok {
		return fmt.Errorf("unknown node %q", *nodeName)
	}
	taskless := nodeSpec.Schedule != "" || nodeSpec.Webhook != "" || len(nodeSpec.After) > 0
	if *taskArg == "" && !taskless {
		return &ExitError{Code: 2, Err: fmt.Errorf("node %q starts only on task events: --task is required", *nodeName)}
	}
	f, err := a.openCompiledFactory(ctx, cw, surfaceOverride)
	if err != nil {
		return err
	}
	defer f.Close(ctx)
	eng := f.Engine
	var envResolved string
	var ref core.TaskRef
	if *taskArg == "" {
		envResolved, _, _, err = eng.ResolveEnvironment(ctx, *envName, *trackerName, "")
	} else {
		envResolved, ref, err = bindTask(ctx, eng, *envName, parseTaskRef(*taskArg, *trackerName))
	}
	if err != nil {
		return err
	}
	facts, err := eng.ReadFacts(ctx, envResolved, ref, nil)
	if err != nil {
		return err
	}

	// Evaluate every trigger declared on this node (on, schedule, webhook, after) against fresh facts.
	eligible := false
	for _, ev := range core.NodeProbeEvents(def, envResolved, ref, facts.Task.Stage, *nodeName) {
		effs, _ := core.Decide(cw, facts, ev)
		for _, ef := range effs {
			if ef.Kind == core.EffectRunStart && fmt.Sprint(ef.Args["node"]) == *nodeName {
				eligible = true
				break
			}
		}
		if eligible {
			break
		}
	}

	desc, err := core.DescribeNode(cw, *nodeName)
	if err != nil {
		return err
	}
	cliDesc := formatNodeDescription(desc)
	out := map[string]any{
		"eligible":     eligible,
		"node":         *nodeName,
		"environment":  envResolved,
		"branch":       eng.RunBranch(envResolved, *nodeName, facts.Task),
		"launch_stage": facts.Task.Stage,
		"output":       desc.Output,
		"settings":     core.NodeSettings(def, envResolved, *nodeName),
		"outcomes":     cliDesc.Outcomes,
		"task":         facts.Task,
		"pr":           vcs.PRFromFacts(facts),
		"env":          facts.Env,
	}
	if askPol, err := askkit.ResolveAskPolicy(def, envResolved, *nodeName); err == nil && askPol.Enabled {
		out["ask"] = askkit.AskPromptData(askPol, surfaceOverride)
	}
	if eligible {
		if err := runtimekit.WriteRunContext(def.Dir, runtimekit.RunContext{
			Dir:         def.Dir,
			Surface:     surfaceOverride,
			Env:         envResolved,
			Task:        ref.ID,
			Tracker:     ref.Tracker,
			Node:        *nodeName,
			LaunchStage: facts.Task.Stage,
		}); err != nil {
			fmt.Fprintf(a.Stderr, "warning: save run context: %v\n", err)
		}
	}
	if err := writeJSON(a.Stdout, out); err != nil {
		return err
	}
	if !eligible {
		return &ExitError{Code: ExitIneligible, Err: fmt.Errorf("node %q is not eligible for %s in stage %q", *nodeName, ref, facts.Task.Stage)}
	}
	return nil
}
