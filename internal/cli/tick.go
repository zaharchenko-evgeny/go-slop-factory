package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"sort"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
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
	def, err := plugins.LoadDefinition(a.Reg, dir)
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
	var listErr error
	if *all {
		probes, listErr = reconcileProbes(ctx, eng, core.TriggerPlacements(cw, surf))
	} else {
		probes, err = nodeProbes(ctx, def, eng, *nodeName, *envName, *taskArg, *trackerName)
		if err != nil {
			return err
		}
	}
	results, tickErr := a.tickResults(ctx, def, eng, surf, probes, *dryRun)
	if err := a.printTickResults(results, jsonOut); err != nil {
		return errors.Join(err, listErr, tickErr)
	}
	return errors.Join(listErr, tickErr)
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

// tickResults decides each group of events in a dry run. A group is one trigger site: unless dryRun,
// the first event of a group that has effects is submitted. A failed event does not stop the pass;
// the errors come back, joined, after every group was tried.
func (a *App) tickResults(ctx context.Context, def core.Definition, eng *core.Engine, surf core.Surface, probes [][]core.Event, dryRun bool) ([]*core.TickResult, error) {
	var results []*core.TickResult
	var errs []error
	for _, events := range probes {
		for _, ev := range events {
			res, err := eng.Tick(ctx, ev, nil, core.ProcessOpts{DryRun: true})
			if err != nil {
				errs = append(errs, fmt.Errorf("tick %s: %w", ev.Key, err))
				break
			}
			if len(res.Effects) == 0 {
				continue
			}
			if !dryRun {
				ev.Key = uniqueKey(ev.Key)
				sub, err := surf.Submit(ctx, def, core.Delivery{Event: ev})
				if err != nil {
					errs = append(errs, fmt.Errorf("submit %s: %w", ev.Key, err))
					break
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
	return results, errors.Join(errs...)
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

// reconcileProbes holds, for every active task of every environment, one group for the reconcile
// tick and one group for each probe of the triggers the surface bridges (ps), so that a tick whose
// rule always has effects does not starve the other trigger sites of the task.
func reconcileProbes(ctx context.Context, eng *core.Engine, ps []core.Placement) ([][]core.Event, error) {
	envs := eng.Workflow().Definition.Factory.Environments
	now := eng.Now()
	var out [][]core.Event
	var errs []error
	for _, envName := range core.OrderedEnvironments(envs) {
		tr, ok := eng.Tracker(envs[envName].Tracker)
		if !ok {
			continue
		}
		tasks, err := tr.ListActive(ctx, envs[envName].Scope)
		if err != nil {
			errs = append(errs, fmt.Errorf("list active tasks for env %q: %w", envName, err))
			continue
		}
		for _, ref := range tasks {
			tick := core.Event{
				Key:  core.EffectKey("reconcile", envName, ref.Tracker, ref.ID),
				Kind: core.EventScheduleTick, Environment: envName, Task: ref, At: now,
			}
			out = append(out, []core.Event{tick})
			for _, ev := range core.BridgedProbes(eng.Workflow(), ps, envName, ref, "") {
				out = append(out, []core.Event{ev})
			}
		}
	}
	return out, errors.Join(errs...)
}

// nodeProbes holds the probe events of one node's triggers for a task, or for every active task of
// the node's environments.
func nodeProbes(ctx context.Context, def core.Definition, eng *core.Engine, nodeName, envName, taskArg, trackerName string) ([][]core.Event, error) {
	node, ok := def.Workflow.Nodes[nodeName]
	if !ok {
		return nil, &ExitError{Code: 2, Err: fmt.Errorf("unknown node %q", nodeName)}
	}
	kinds := eng.Workflow().NodeProbeKinds(nodeName)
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
