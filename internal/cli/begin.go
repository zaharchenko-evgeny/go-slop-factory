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
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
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
	keys, err := triggerkit.OfNode(nodeSpec)
	if err != nil {
		return err
	}
	taskless := keys.Taskless() || len(nodeSpec.After) > 0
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
	eligible := nodeEligible(cw, envResolved, ref, facts, *nodeName)
	out, err := a.beginReport(eng, cw, def, surfaceOverride, envResolved, *nodeName, facts, eligible)
	if err != nil {
		return err
	}
	if eligible {
		a.saveRunContext(def, surfaceOverride, envResolved, ref, *nodeName, facts.Task.Stage)
	}
	if err := writeJSON(a.Stdout, out); err != nil {
		return err
	}
	if !eligible {
		return &ExitError{Code: ExitIneligible, Err: fmt.Errorf("node %q is not eligible for %s in stage %q", *nodeName, ref, facts.Task.Stage)}
	}
	return nil
}

// nodeEligible reports whether any trigger of the node, evaluated against fresh facts, starts that node.
func nodeEligible(cw *core.CompiledWorkflow, envResolved string, ref core.TaskRef, facts core.Facts, nodeName string) bool {
	for _, ev := range core.NodeProbeEvents(cw, envResolved, ref, facts.Task.Stage, nodeName) {
		effs, _ := core.Decide(cw, facts, ev)
		for _, ef := range effs {
			if ef.Kind == core.EffectRunStart && fmt.Sprint(ef.Args["node"]) == nodeName {
				return true
			}
		}
	}
	return false
}

// beginReport builds the JSON answer of `factory begin` for the node.
func (a *App) beginReport(eng *core.Engine, cw *core.CompiledWorkflow, def core.Definition, surfaceOverride, envResolved, nodeName string, facts core.Facts, eligible bool) (map[string]any, error) {
	desc, err := core.DescribeNode(cw, nodeName)
	if err != nil {
		return nil, err
	}
	cliDesc := formatNodeDescription(cw, desc)
	data := runtimekit.PromptData(def, cw, envResolved, nodeName, facts, map[string]any{
		"ask": askkit.PromptEntry(def, envResolved, nodeName, surfaceOverride), "branch": vcs.RunBranchForRun(def, envResolved, nodeName, facts.Task, ""),
	})
	out := map[string]any{
		"eligible":     eligible,
		"node":         nodeName,
		"environment":  envResolved,
		"branch":       data["branch"],
		"launch_stage": facts.Task.Stage,
		"output":       vcs.NodeOutput(def.Workflow.Nodes[nodeName]),
		"settings":     data["settings"],
		"outcomes":     cliDesc.Outcomes,
		"task":         facts.Task,
		"env":          facts.Env,
	}
	for _, ns := range cw.FactNamespaces {
		if v, ok := data[ns]; ok {
			out[ns] = v
		}
	}
	return out, nil
}

// saveRunContext records the launch context of an eligible node for the agent that runs it next.
func (a *App) saveRunContext(def core.Definition, surfaceOverride, envResolved string, ref core.TaskRef, nodeName, stage string) {
	if err := runtimekit.WriteRunContext(def.Dir, runtimekit.RunContext{
		Dir:         def.Dir,
		Surface:     surfaceOverride,
		Env:         envResolved,
		Task:        ref.ID,
		Tracker:     ref.Tracker,
		Node:        nodeName,
		LaunchStage: stage,
	}); err != nil {
		fmt.Fprintf(a.Stderr, "warning: save run context: %v\n", err)
	}
}
