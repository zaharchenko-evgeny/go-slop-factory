package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"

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
	envName := fs.String("env", os.Getenv("FACTORY_ENV"), "environment name")
	taskArg := fs.String("task", os.Getenv("FACTORY_TASK"), "task ID (or tracker:id)")
	trackerName := fs.String("tracker", os.Getenv("FACTORY_TRACKER"), "tracker name")
	nodeName := fs.String("node", os.Getenv("FACTORY_NODE"), "workflow node name")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	surfaceOverride = firstNonEmpty(surfaceOverride, os.Getenv("FACTORY_SURFACE"))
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
	if _, ok := def.Workflow.Nodes[*nodeName]; !ok {
		return fmt.Errorf("unknown node %q", *nodeName)
	}
	if *taskArg == "" && !cw.NodeTaskless(*nodeName) {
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
	cliDesc := formatNodeDescription(cw, desc, facts.Task.Stage, askkit.NodeAsk(def, envResolved, nodeName))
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
		"instructions": cliDesc.Instructions,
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
