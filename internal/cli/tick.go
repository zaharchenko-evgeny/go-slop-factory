package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"sort"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
)

// cmdTick decides ticks from fresh facts and submits each one that has effects to the surface.
func (a *App) cmdTick(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("tick", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	all := fs.Bool("all", false, "reconcile all active tasks across all environments")
	envName := fs.String("env", "", "environment name")
	taskArg := fs.String("task", "", "task ID")
	trackerName := fs.String("tracker", "", "tracker name")
	nodeName := fs.String("node", "", "workflow node: probe its triggers for the task, or for every active task of --env")
	eventKind := fs.String("event", core.EventScheduleTick, "event kind")
	dryRun := fs.Bool("dry-run", false, "decide without applying effects")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if !*all && *nodeName == "" && *taskArg == "" {
		return &ExitError{Code: 2, Err: errors.New("usage: factory tick --all [--dry-run] OR factory tick --task ID [--env E] [--dry-run] OR factory tick --env E --node N")}
	}
	def, err := plugins.LoadDefinition(dir)
	if err != nil {
		return err
	}
	cw, err := core.Compile(def, a.Reg)
	if err != nil {
		return err
	}
	var surf core.Surface
	if !*dryRun || *all {
		if surf, _, err = a.resolveSurface(def, surfaceOverride); err != nil {
			return err
		}
	}
	single := !*all && *nodeName == ""
	ref := parseTaskRef(*taskArg, *trackerName)
	if single && !*dryRun {
		return a.submitTaskTick(ctx, def, surf, *envName, *eventKind, ref, jsonOut)
	}
	f, err := a.openCompiledFactory(ctx, cw, surfaceOverride)
	if err != nil {
		return err
	}
	defer f.Close(ctx)
	eng := f.Engine
	if single {
		return a.previewTaskTick(ctx, eng, *envName, *eventKind, ref, jsonOut)
	}
	var probes [][]core.Event
	if *all {
		probes, err = reconcileProbes(ctx, eng, core.TriggerPlacements(cw, surf))
	} else {
		probes, err = nodeProbes(ctx, def, eng, *nodeName, *envName, *taskArg, *trackerName)
	}
	if err != nil {
		return err
	}
	results, err := a.tickResults(ctx, def, eng, surf, probes, *dryRun)
	if err != nil {
		return err
	}
	return a.printTickResults(results, jsonOut)
}

// submitTaskTick sends one tick for a task to the surface and prints how the surface took it.
func (a *App) submitTaskTick(ctx context.Context, def core.Definition, surf core.Surface, envName, eventKind string, ref core.TaskRef, jsonOut bool) error {
	ev := core.Event{Key: uniqueKey("tick", envName, ref.Tracker, ref.ID, eventKind), Kind: eventKind, Environment: envName, Task: ref}
	res, err := surf.Submit(ctx, def, core.Delivery{Event: ev})
	if err != nil {
		return err
	}
	return a.printSubmit(ev.Key, res, jsonOut)
}

// previewTaskTick decides one tick for a task in a dry run and prints it.
func (a *App) previewTaskTick(ctx context.Context, eng *core.Engine, envName, eventKind string, ref core.TaskRef, jsonOut bool) error {
	envResolved, ref, err := bindTask(ctx, eng, envName, ref)
	if err != nil {
		return err
	}
	pr, err := eng.ProcessEvent(ctx, core.Event{
		Key:         core.EffectKey("tick", envResolved, ref.Tracker, ref.ID, eventKind),
		Kind:        eventKind,
		Environment: envResolved,
		Task:        ref,
	}, nil, core.ProcessOpts{DryRun: true})
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSON(a.Stdout, pr.Tick)
	}
	printTickResult(a.Stdout, pr.Tick)
	return nil
}

// tickResults decides each probe's events in a dry run. Unless dryRun, it submits the first event of a probe that has effects.
func (a *App) tickResults(ctx context.Context, def core.Definition, eng *core.Engine, surf core.Surface, probes [][]core.Event, dryRun bool) ([]*core.TickResult, error) {
	var results []*core.TickResult
	for _, events := range probes {
		for _, ev := range events {
			res, err := eng.Tick(ctx, ev, nil, core.ProcessOpts{DryRun: true})
			if err != nil {
				return nil, err
			}
			if len(res.Effects) == 0 {
				continue
			}
			if !dryRun {
				ev.Key = uniqueKey(ev.Key)
				sub, err := surf.Submit(ctx, def, core.Delivery{Event: ev})
				if err != nil {
					return nil, err
				}
				if sub.Queued {
					fmt.Fprintf(a.Stderr, "queued %s: %s\n", ev.Key, queuedNote)
					break
				}
				res = sub.Tick
			}
			results = append(results, res)
			break
		}
	}
	return results, nil
}

// printTickResults writes the tick results as JSON, or as text with a line for an empty run.
func (a *App) printTickResults(results []*core.TickResult, jsonOut bool) error {
	if jsonOut {
		return writeJSON(a.Stdout, results)
	}
	if len(results) == 0 {
		fmt.Fprintln(a.Stdout, "tick: no actions")
		return nil
	}
	for _, r := range results {
		printTickResult(a.Stdout, r)
	}
	return nil
}

// reconcileProbes holds one reconcile tick for every active task of every environment, followed by the
// probes of the triggers the surface bridges (ps) that the environment's nodes listen to.
func reconcileProbes(ctx context.Context, eng *core.Engine, ps []core.Placement) ([][]core.Event, error) {
	envs := eng.Workflow().Definition.Factory.Environments
	names := make([]string, 0, len(envs))
	for n := range envs {
		names = append(names, n)
	}
	sort.Strings(names)
	now := eng.Now()
	var out [][]core.Event
	for _, envName := range names {
		tr, ok := eng.Tracker(envs[envName].Tracker)
		if !ok {
			continue
		}
		tasks, err := tr.ListActive(ctx, envs[envName].Scope)
		if err != nil {
			return nil, fmt.Errorf("list active tasks for env %q: %w", envName, err)
		}
		for _, ref := range tasks {
			tick := core.Event{
				Key:  core.EffectKey("reconcile", envName, ref.Tracker, ref.ID),
				Kind: core.EventScheduleTick, Environment: envName, Task: ref, At: now,
			}
			out = append(out, append([]core.Event{tick}, core.BridgedProbes(eng.Workflow(), ps, envName, ref, "")...))
		}
	}
	return out, nil
}

// nodeProbes holds the probe events of one node's triggers for a task, or for every active task of
// the node's environments.
func nodeProbes(ctx context.Context, def core.Definition, eng *core.Engine, nodeName, envName, taskArg, trackerName string) ([][]core.Event, error) {
	node, ok := def.Workflow.Nodes[nodeName]
	if !ok {
		return nil, &ExitError{Code: 2, Err: fmt.Errorf("unknown node %q", nodeName)}
	}
	kinds := append([]string(nil), node.On...)
	keys, err := triggerkit.OfNode(node)
	if err != nil {
		return nil, err
	}
	if keys.Schedule != "" {
		kinds = append(kinds, core.EventScheduleTick)
	}
	type target struct {
		env string
		ref core.TaskRef
	}
	var targets []target
	if taskArg != "" {
		env, ref, err := bindTask(ctx, eng, envName, parseTaskRef(taskArg, trackerName))
		if err != nil {
			return nil, err
		}
		targets = append(targets, target{env, ref})
	} else {
		envs := def.Workflow.EffectiveEnvironments(node, def.Factory.Environments)
		if envName != "" {
			envs = []string{envName}
		}
		sort.Strings(envs)
		for _, n := range envs {
			spec, ok := def.Factory.Environments[n]
			tr, hasTr := eng.Tracker(spec.Tracker)
			if !ok || !hasTr {
				return nil, &ExitError{Code: 2, Err: fmt.Errorf("node %q: environment %q has no usable tracker", nodeName, n)}
			}
			refs, err := tr.ListActive(ctx, spec.Scope)
			if err != nil {
				return nil, fmt.Errorf("list active tasks for env %q: %w", n, err)
			}
			for _, ref := range refs {
				if ref.Tracker == "" {
					ref.Tracker = spec.Tracker
				}
				targets = append(targets, target{n, ref})
			}
		}
	}
	var out [][]core.Event
	for _, t := range targets {
		facts, err := eng.ReadFacts(ctx, t.env, t.ref, nil)
		if err != nil {
			return nil, err
		}
		out = append(out, core.ProbeEvents(eng.Workflow(), t.env, t.ref, facts.Task.Stage, "node:"+nodeName, kinds...))
	}
	return out, nil
}
