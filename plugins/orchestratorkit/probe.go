package orchestratorkit

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// probeQuiescent runs the checks of a quiescent drive on ref's fresh facts: the first delivery and
// the probes for rules that no event reproduces. It returns the task ref the facts name and the
// probe's result; terminal reports a closed or final task, which has nothing left to probe. The first delivery replays even on a terminal task: it resumes a decision the
// journal already stored, so a tail effect that failed is retried, while no probe or node starts.
func (d *driver) probeQuiescent(ctx context.Context, envName string, ref core.TaskRef, first *core.Delivery, probeCount int, rs *runSet) (pr *core.ProcessResult, taskRef core.TaskRef, terminal bool, err error) {
	began := time.Now()
	facts, err := d.eng.ReadFacts(ctx, envName, ref, nil)
	if err != nil {
		return nil, ref, false, err
	}
	found := d.restOf(envName, ref, facts, began)
	defer func() {
		// A start may wait for a free slot, so a task that is owed one does not rest.
		found.watched = found.watched && err == nil && (pr == nil || len(pr.Starts) == 0)
		d.rests.set(found)
	}()
	terminal = facts.Task.Closed || d.cw.Stages[facts.Task.Stage].Kind == core.StageFinal
	ref = core.TaskRef{Tracker: facts.Task.Tracker, ID: facts.Task.ID}
	if first != nil && probeCount == 0 {
		dl := *first
		dl.Event.Environment, dl.Event.Task = envName, ref
		if pr, err = d.processDelivery(ctx, dl, core.ProcessOpts{}, rs); err != nil {
			return nil, ref, false, err
		}
	}
	if terminal {
		return pr, ref, true, nil
	}
	// Keep a tick that collected run.start effects: its starts are still owed even when it
	// applied no other effect.
	if nullResult(pr) {
		if pr, err = d.probeTask(ctx, envName, ref, facts.Task.Stage, probeCount, rs); err != nil {
			return nil, ref, false, err
		}
		if pr == nil || (!pr.StageChanged && len(pr.Starts) == 0) {
			// Self-heal: a due start stays undecided when no event reproduces its filter data,
			// even when a probe produced a repeating non-moving effect such as pr.mirror_stage.
			stagePr, err := d.probeStageStart(ctx, envName, ref, facts, probeCount, rs, first)
			if err != nil {
				return nil, ref, false, err
			}
			if !nullResult(stagePr) {
				pr = stagePr
			}
		}
	}
	return pr, ref, false, nil
}

// followUps decides what follows from the outcome that the agent of fin applied itself, while other
// agents of the task still run: without them the drive probes the task anyway. An error only skips
// the round, as in watchRuns.
func (d *driver) followUps(ctx context.Context, envName string, ref core.TaskRef, fin core.Event, rs *runSet, step bool) *core.ProcessResult {
	if applied, _ := fin.Data[core.DataApplied].(bool); !applied || step || rs.Active() == 0 || ref.ID == "" {
		return nil
	}
	facts, err := d.eng.ReadFacts(ctx, envName, ref, nil)
	if err != nil {
		d.s.logf("follow up %s: %v", ref, err)
		return nil
	}
	// A schedule.tick would judge the stage by its timeout and evidence, which waits for the last agent.
	kinds := slices.DeleteFunc(slices.Clone(d.cw.ProbeKinds), func(k string) bool { return k == core.EventScheduleTick })
	pr, err := d.probeTask(ctx, envName, ref, facts.Task.Stage, 0, rs, kinds...)
	if err != nil {
		d.s.logf("follow up %s: %v", ref, err)
	}
	return pr
}

// runWatch wakes a drive that waits for its agents, when a rule listens to run.active; else it is nil.
func (d *driver) runWatch() <-chan time.Time {
	if !slices.ContainsFunc(d.cw.Rules, func(r core.CompiledRule) bool { return r.On[core.EventRunActive] }) {
		return nil
	}
	return time.After(d.pollInterval)
}

// awaitRun waits for the next run that ends. Until then it may return the result of a run.active.
func (d *driver) awaitRun(ctx context.Context, envName string, ref core.TaskRef, rs *runSet) ([]runCompletion, *core.ProcessResult, error) {
	done, ok := rs.NextOr(ctx, d.runWatch())
	if ok {
		return []runCompletion{done}, nil, nil
	}
	if err := ctx.Err(); err != nil || rs.Active() == 0 {
		return nil, nil, err
	}
	return nil, d.watchRuns(ctx, envName, ref, rs), nil
}

// watchRuns sends run.active. An error only skips this round: it must not end the drive, which would
// cancel the agents.
func (d *driver) watchRuns(ctx context.Context, envName string, ref core.TaskRef, rs *runSet) *core.ProcessResult {
	pr, err := d.processEvent(ctx, core.Event{
		Key: core.EffectKey(core.EventRunActive, envName, ref.String(), fmt.Sprint(time.Now().UnixNano())), Kind: core.EventRunActive, Environment: envName, Task: ref,
	}, core.ProcessOpts{}, rs)
	if err != nil && ctx.Err() == nil {
		d.s.logf("watch %s: %v", ref, err)
	}
	return pr
}

// nullResult reports whether pr decided nothing: no effects and no starts.
func nullResult(pr *core.ProcessResult) bool {
	return pr == nil || (len(pr.Starts) == 0 && (pr.Tick == nil || len(pr.Tick.Effects) == 0))
}

// probeStageStart re-derives the start of the node that owns the task's working stage, from the
// node's own triggers and with the node's filter values as event data. A generic probe cannot
// reproduce an event whose filter data the task's facts no longer carry, so a start lost with its
// delivery (a retired delivery, or a daemon restart between accept and execute) would stay owed
// forever. It decides nothing while the node has a pending or running run, or while another
// delivery of the task waits to be driven: an agent waiting on an answer holds its run, and a
// queued run.finished must reach the rules before the node starts again. root is the delivery of
// this drive, which is always pending while it runs.
//
// Injecting the filter values means a filter such as from: no longer gates the start, and ClaimRun
// accepts a start key held by a cancelled or lost run. So it also decides nothing when any run of
// this node already exists for the task in its current stage, whatever the run's state: that keeps
// the self-heal from starting a node that already ran (or was cancelled by a run.cancel rule) in
// this stage. A stage the task left and re-entered keeps the runs of its earlier visit, so a start
// lost on a later visit is not re-derived here. Each reconcile pass reads ListActiveRuns,
// PendingEvents and ListRuns (the most recent 100) once per task that reaches this point.
func (d *driver) probeStageStart(ctx context.Context, envName string, ref core.TaskRef, facts core.Facts, probeCount int, rs *runSet, root *core.Delivery) (*core.ProcessResult, error) {
	if rs.Active() > 0 || facts.Task.Closed {
		return nil, nil
	}
	stage, ok := d.cw.Stages[facts.Task.Stage]
	if !ok || stage.Kind != core.StageWorking || stage.OwnerNode == "" {
		return nil, nil
	}
	node := stage.OwnerNode
	runs, err := d.j.ListActiveRuns(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range runs {
		if r.Tracker == ref.Tracker && r.TaskID == ref.ID && r.Node == node {
			return nil, nil
		}
	}
	history, err := d.j.ListRuns(ctx, 0)
	if err != nil {
		return nil, err
	}
	for _, r := range history {
		if r.Tracker == ref.Tracker && r.TaskID == ref.ID && r.Node == node && r.Stage == facts.Task.Stage {
			return nil, nil
		}
	}
	pending, err := d.j.PendingEvents(ctx)
	if err != nil {
		return nil, err
	}
	rootKey := ""
	if root != nil {
		rootKey = root.Event.Key
	}
	for _, dl := range pending {
		if dl.Event.Key == rootKey {
			continue
		}
		if dl.Event.Task.Tracker == ref.Tracker && dl.Event.Task.ID == ref.ID {
			return nil, nil
		}
	}
	var pr *core.ProcessResult
	for _, ev := range core.NodeProbeEvents(d.cw, envName, ref, facts.Task.Stage, node) {
		if !slices.Contains(d.cw.ProbeKinds, ev.Kind) {
			continue // a kind no probe serves (a webhook, a run report): its own event starts the node
		}
		ev.Key = core.EffectKey("probe", "stage-start", envName, ref.String(), facts.Task.Stage, fmt.Sprint(probeCount), ev.Kind)
		if pr, err = d.processEvent(ctx, ev, core.ProcessOpts{}, rs); err != nil {
			return nil, err
		}
		if !nullResult(pr) {
			break
		}
	}
	return pr, nil
}

func (d *driver) probeTask(ctx context.Context, envName string, ref core.TaskRef, stage string, probeCount int, rs *runSet, kinds ...string) (*core.ProcessResult, error) {
	// Every probed kind decides on its own, so a rule that listens to one kind only still runs. The
	// first kind is stage.changed, and for any task with a PR the mirror-stage rule already yields an
	// effect there, so stopping at the first kind that produced something would leave every rule that
	// listens to schedule.tick (or ci.updated, pr.pushed) unreachable from a reconcile pass.
	events := core.ProbeEvents(d.cw, envName, ref, stage, fmt.Sprint(probeCount), kinds...)
	kinds = make([]string, 0, len(events))
	byKind := make(map[string]core.Event, len(events))
	for _, ev := range events {
		kinds = append(kinds, ev.Kind)
		byKind[ev.Kind] = ev
	}
	return mergeProbes(kinds, func(kind string) (*core.ProcessResult, error) {
		return d.processEvent(ctx, byKind[kind], core.ProcessOpts{}, rs)
	})
}

// mergeProbes runs every probe kind through decide and combines what they decided. The last kind that
// decided anything supplies the effects: they carry the progress signature the drive compares across
// probes. Every kind's run starts are kept, because a start is not launched inside the probe — the
// drive launches whatever the returned result carries — so a start one kind decided would be lost by
// a later kind that decided an unrelated effect without moving the stage. A kind that moved the stage
// ends the pass: the remaining kinds would decide on a stage the task already left.
func mergeProbes(kinds []string, decide func(kind string) (*core.ProcessResult, error)) (*core.ProcessResult, error) {
	var out *core.ProcessResult
	var starts []core.Effect
	seen := make(map[string]bool)
	for _, kind := range kinds {
		pr, err := decide(kind)
		if err != nil {
			return nil, err
		}
		if pr == nil {
			continue
		}
		if pr.StageChanged {
			// The engine keeps a rule's starts only for the stage the task ends in (core/process.go
			// clears them when a tick moves the stage). A start an earlier kind decided belongs to the
			// stage the task just left, so only this kind's own starts may be launched, and the
			// remaining kinds would decide on a stage the task already left.
			kept := *pr
			out = &kept
			starts = append([]core.Effect(nil), pr.Starts...)
			break
		}
		for _, eff := range pr.Starts {
			if seen[eff.Key] {
				continue
			}
			seen[eff.Key] = true
			starts = append(starts, eff)
		}
		if !nullResult(pr) {
			kept := *pr
			out = &kept
		}
	}
	if out == nil && len(starts) == 0 {
		return nil, nil
	}
	if out == nil {
		out = &core.ProcessResult{}
	}
	out.Starts = starts
	return out, nil
}
