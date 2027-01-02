package cli

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/askkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// nodeGate is a node opened on fresh facts, and whether it may start now.
type nodeGate struct {
	f        *openedFactory
	cw       *core.CompiledWorkflow
	surface  string // the surface the caller or the run names, "" for the one of the definition
	env      string
	node     string
	ref      core.TaskRef
	facts    core.Facts
	eligible bool
}

// openGate parses the flags that bind command to a node and a task, and reads the facts of the task. The
// caller closes the factory.
func (a *App) openGate(ctx context.Context, command, dir, surfaceOverride string, args []string) (*nodeGate, error) {
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	run := runtimekit.ReadRunEnv(os.Getenv)
	envName := fs.String("env", run.Env, "environment name")
	taskArg := fs.String("task", run.Task, "task ID (or tracker:id)")
	trackerName := fs.String("tracker", run.Tracker, "tracker name")
	nodeName := fs.String("node", run.Node, "workflow node name")
	if err := fs.Parse(args); err != nil {
		return nil, &ExitError{Code: 2, Err: err}
	}
	if *nodeName == "" {
		return nil, &ExitError{Code: 2, Err: fmt.Errorf("usage: factory %s --node NODE [--task ID] [--env ENV] [--tracker T]", command)}
	}
	def, err := plugins.LoadDefinition(a.Reg, dir)
	if err != nil {
		return nil, err
	}
	g := &nodeGate{surface: firstNonEmpty(surfaceOverride, run.Surface), node: *nodeName}
	if g.cw, err = core.Compile(def, a.Reg); err != nil {
		return nil, err
	}
	if _, ok := def.Workflow.Nodes[g.node]; !ok {
		return nil, fmt.Errorf("unknown node %q", g.node)
	}
	if *taskArg == "" && !g.cw.NodeTaskless(g.node) {
		return nil, &ExitError{Code: 2, Err: fmt.Errorf("node %q starts only on task events: --task is required", g.node)}
	}
	if g.f, err = a.openCompiledFactory(ctx, g.cw, g.surface); err != nil {
		return nil, err
	}
	if err := g.read(ctx, *envName, *trackerName, *taskArg); err != nil {
		g.f.Close(ctx)
		return nil, err
	}
	return g, nil
}

func (g *nodeGate) read(ctx context.Context, envName, tracker, task string) (err error) {
	eng := g.f.Engine
	if task == "" {
		g.env, _, _, err = eng.ResolveEnvironment(ctx, envName, tracker, "")
	} else {
		g.env, g.ref, err = bindTask(ctx, eng, envName, parseTaskRef(task, tracker))
	}
	if err != nil {
		return err
	}
	if g.facts, err = eng.ReadFacts(ctx, g.env, g.ref, nil); err != nil {
		return err
	}
	g.eligible = nodeEligible(g.cw, g.env, g.ref, g.facts, g.node)
	return nil
}

// refusal is the error of a node that may not start now.
func (g *nodeGate) refusal() error {
	return &ExitError{Code: ExitIneligible, Err: fmt.Errorf("node %q is not eligible for %s in stage %q", g.node, g.ref, g.facts.Task.Stage)}
}

// cmdBegin checks fresh facts and confirms whether a node is eligible to start right now.
// Exits with ExitIneligible (10) if the gate rejects the node.
func (a *App) cmdBegin(ctx context.Context, dir, surfaceOverride string, args []string) error {
	g, err := a.openGate(ctx, "begin", dir, surfaceOverride, args)
	if err != nil {
		return err
	}
	defer g.f.Close(ctx)
	out, err := a.beginReport(g)
	if err != nil {
		return err
	}
	if err := writeJSON(a.Stdout, out); err != nil {
		return err
	}
	if !g.eligible {
		return g.refusal()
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
func (a *App) beginReport(g *nodeGate) (map[string]any, error) {
	cw, def, envResolved, nodeName, facts := g.cw, g.cw.Definition, g.env, g.node, g.facts
	desc, err := core.DescribeNode(cw, nodeName)
	if err != nil {
		return nil, err
	}
	cliDesc := formatNodeDescription(cw, desc, facts.Task.Stage, askkit.NodeAsk(def, envResolved, nodeName))
	out := map[string]any{
		"eligible":     g.eligible,
		"node":         nodeName,
		"environment":  envResolved,
		"branch":       vcs.RunBranchForRun(def, envResolved, nodeName, facts.Task, ""),
		"launch_stage": facts.Task.Stage,
		"output":       vcs.NodeOutput(def.Workflow.Nodes[nodeName]),
		"settings":     runtimekit.NodeSettings(def, envResolved, nodeName),
		"outcomes":     cliDesc.Outcomes,
		"instructions": cliDesc.Instructions,
		"task":         facts.Task,
		"env":          facts.Env,
	}
	if len(cliDesc.Actions) > 0 {
		out["actions"] = cliDesc.Actions
	}
	ask := askkit.PromptEntry(def, envResolved, nodeName, g.surface)
	for _, ns := range cw.FactNamespaces {
		switch {
		case ns != "ask":
			out[ns] = facts.Namespaces[ns]
		case ask != nil:
			out[ns] = ask // the node's ask policy, never the ask fact
		}
	}
	return out, nil
}
