package local

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

func effectSig(effs []core.Effect) string {
	keys := make([]string, len(effs))
	for i, e := range effs {
		keys[i] = e.Key
	}
	sort.Strings(keys)
	return strings.Join(keys, "\n")
}

// resolveWaveBranches disambiguates colliding writable run branches within the same parallel wave
// so concurrent worktree runs on one task do not race over the same branch ref.
func (d *driver) resolveWaveBranches(envName string, starts []core.Effect, facts core.Facts) []core.Effect {
	if len(starts) <= 1 {
		return starts
	}
	envSpec := d.def.Factory.Environments[envName]
	if _, hasWrite := envSpec.WriteRepo(); !hasWrite {
		return starts
	}
	bases := make([]string, len(starts))
	counts := map[string]int{}
	for i, eff := range starts {
		nodeName, _ := eff.Args["node"].(string)
		node, ok := d.def.Workflow.Nodes[nodeName]
		if !ok || vcs.NodeOutput(node) == vcs.OutputReadOnly {
			continue
		}
		base := firstNonEmpty(str(eff.Args["branch"]), vcs.RunBranchForRun(d.def, envName, nodeName, facts.Task, ""))
		if base != "" {
			bases[i] = base
			counts[base]++
		}
	}
	out := make([]core.Effect, len(starts))
	copy(out, starts)
	for i, eff := range starts {
		if bases[i] == "" || counts[bases[i]] <= 1 {
			continue
		}
		nodeName, _ := eff.Args["node"].(string)
		args := maps.Clone(eff.Args)
		if args == nil {
			args = map[string]any{}
		}
		args["branch"] = vcs.DisambiguateNodeBranch(bases[i], nodeName)
		eff.Args = args
		out[i] = eff
	}
	return out
}

type pendingWave struct {
	key       string
	remaining int
	err       error
	// deferred marks a wave with a run that never ran to its end (refused by a lease, or cancelled by
	// an early return). The delivery stays pending: its run.start has to be decided again.
	deferred bool
}

// waveTracker settles each consumed run.finished delivery as soon as all runs launched by its tick
// have finished or been superseded, rather than holding all settlements until the entire drive ends.
type waveTracker struct {
	d       *driver
	waves   []*pendingWave
	byRun   map[core.RunID]*pendingWave
	settled bool
}

func newWaveTracker(d *driver) *waveTracker {
	return &waveTracker{d: d, byRun: map[core.RunID]*pendingWave{}}
}

// recordTick settles the delivery of one tick. startsLeft reports a due run.start that did not
// launch: that delivery needs another pass, so it is released rather than retired.
func (w *waveTracker) recordTick(ctx context.Context, key string, launched []core.RunID, startsLeft bool, err error) {
	if startsLeft {
		w.waves = append(w.waves, &pendingWave{key: key, err: err, deferred: true})
		return
	}
	if err != nil || len(launched) == 0 {
		if ctx.Err() == nil {
			w.d.settle(ctx, key, err)
			return
		}
		w.waves = append(w.waves, &pendingWave{key: key, err: err})
		return
	}
	pw := &pendingWave{key: key, remaining: len(launched)}
	w.waves = append(w.waves, pw)
	for _, id := range launched {
		w.byRun[id] = pw
	}
}

func (w *waveTracker) completeRun(ctx context.Context, id core.RunID, runErr error) {
	pw, ok := w.byRun[id]
	if !ok {
		return
	}
	delete(w.byRun, id)
	if errors.Is(runErr, errTaskLeased) {
		pw.deferred = true
	} else if runErr != nil && !errors.Is(runErr, errStarted) {
		pw.err = cmp.Or(pw.err, runErr)
	}
	pw.remaining--
	if pw.remaining == 0 && ctx.Err() == nil {
		w.settleOne(ctx, pw)
	}
}

// deferAll keeps every unsettled wave pending; the drive calls it before it returns with runs
// still in flight, because closing the run set cancels them.
func (w *waveTracker) deferAll() {
	for _, pw := range w.waves {
		pw.deferred = true
	}
}

func (w *waveTracker) settle(ctx context.Context, pw *pendingWave) {
	if pw.deferred {
		w.d.dl.Release(pw.key)
		return
	}
	w.d.settle(ctx, pw.key, cmp.Or(pw.err, ctx.Err()))
}

func (w *waveTracker) settleOne(ctx context.Context, pw *pendingWave) {
	w.settle(ctx, pw)
	for i, cur := range w.waves {
		if cur == pw {
			w.waves = append(w.waves[:i], w.waves[i+1:]...)
			break
		}
	}
}

func (w *waveTracker) settleAll(ctx context.Context) {
	if w.settled {
		return
	}
	w.settled = true
	for _, pw := range w.waves {
		w.settle(ctx, pw)
	}
	w.waves = nil
	clear(w.byRun)
}

// drive moves a task along using Engine.ProcessEvent and runSet: decide, apply, launch all matching
// run.start effects concurrently, feed each completion back as run.finished (draining derived domain
// events immediately), and repeat until quiescent. With step it stops after the first productive wave.
// first is a claimed delivery the caller settles. Each consumed run.finished delivery is settled once
// all runs launched by its tick complete; when ctx ended, unsettled deliveries stay pending. A
// run.finished that fails to process does not stop the other runs: the drive returns its error once
// no run is left. deferred reports a due run.start that this drive could not launch: the caller must
// leave first pending so the next pass retries it.
func (d *driver) drive(ctx context.Context, envName string, ref core.TaskRef, step bool, first *core.Delivery) (last *core.TickResult, deferred bool, err error) {
	wt := newWaveTracker(d)
	rs := d.newRunSet(ctx, func(done runCompletion) {
		wt.completeRun(ctx, done.runID, done.err)
	})
	var released, waveLaunched bool
	defer d.stopTaskWorkspaceIfIdle(context.WithoutCancel(ctx), envName, ref.ID, &waveLaunched, &released)
	defer wt.settleAll(ctx)
	defer rs.Close()

	var (
		pending       []runCompletion
		failed        error
		prevProbeSig  string
		probeCount    int
		noAgentProbes int
	)

	handleProcess := func(pr *core.ProcessResult) ([]core.RunID, bool) {
		if pr == nil || pr.Tick == nil {
			return nil, false
		}
		if len(pr.Tick.Effects) > 0 {
			last = pr.Tick
		}
		if pr.StageChanged {
			pending = append(pending, rs.Supersede(pr.NewStage)...)
			prevProbeSig = ""
		}
		if len(pr.Starts) == 0 || (step && waveLaunched) {
			return nil, false
		}
		starts := d.resolveWaveBranches(envName, pr.Starts, pr.Tick.Facts)
		var launched []core.RunID
		for _, eff := range starts {
			if id, ok := rs.launchRun(envName, ref, eff, pr.Tick.Facts); ok {
				waveLaunched = true
				launched = append(launched, id)
			}
		}
		if len(launched) < len(starts) {
			deferred = true
			return launched, true
		}
		return launched, false
	}

	for {
		if err := ctx.Err(); err != nil {
			return last, deferred, err
		}

		// 1. Drain completed runs (from Next or preserved across Supersede).
		for len(pending) > 0 {
			done := pending[0]
			pending = pending[1:]
			wt.completeRun(ctx, done.runID, done.err)
			switch {
			case errors.Is(done.err, errStarted):
				continue
			case errors.Is(done.err, errTaskLeased):
				wt.deferAll()
				deferred = true
				return last, deferred, nil
			case done.err != nil:
				failed = cmp.Or(failed, done.err)
				continue
			case done.fin == nil:
				continue
			}
			noAgentProbes = 0
			pr, err := d.processDelivery(ctx, *done.fin, core.ProcessOpts{StopOnStageChange: step && waveLaunched}, rs)
			if err != nil {
				failed = cmp.Or(failed, err)
				if pr != nil && pr.StageChanged {
					pending = append(pending, rs.Supersede(pr.NewStage)...)
				}
				wt.recordTick(ctx, done.fin.Event.Key, nil, false, err)
				continue
			}
			if pr.Tick != nil && pr.Tick.Applied > 0 {
				prevProbeSig = ""
			}
			launched, startsLeft := handleProcess(pr)
			wt.recordTick(ctx, done.fin.Event.Key, launched, startsLeft, nil)
		}

		// 2. If agents are running, wait for the next completion.
		if rs.Active() > 0 {
			done, ok := rs.Next(ctx)
			if !ok {
				if err := ctx.Err(); err != nil {
					return last, deferred, err
				}
				continue
			}
			pending = append(pending, done)
			continue
		}

		// 3. Quiescent: stop on --step after wave 1, else probe for schedule/poll rules.
		if failed != nil {
			return last, deferred, failed
		}
		if step && waveLaunched {
			return last, deferred, nil
		}
		noAgentProbes++
		if noAgentProbes > maxIterations {
			return last, deferred, fmt.Errorf("task %s still produced effects after %d iterations (last effects: %s)", ref, maxIterations, effectKindsSummary(last))
		}
		facts, err := d.eng.ReadFacts(ctx, envName, ref, nil)
		if err != nil {
			return last, deferred, err
		}
		terminal := facts.Task.Closed || d.cw.Stages[facts.Task.Stage].Kind == core.StageFinal
		ref = core.TaskRef{Tracker: facts.Task.Tracker, ID: facts.Task.ID}
		var pr *core.ProcessResult
		if first != nil && probeCount == 0 && !terminal {
			dl := *first
			dl.Event.Environment, dl.Event.Task = envName, ref
			if pr, err = d.processDelivery(ctx, dl, core.ProcessOpts{}, rs); err != nil {
				return last, deferred, err
			}
		}
		if probeCount == 0 {
			if restored, restoreErr := d.restoreRuns(ctx, rs, envName, ref); restoreErr != nil {
				return last, deferred, restoreErr
			} else if restored {
				probeCount++
				handleProcess(pr)
				waveLaunched = true
				continue
			}
		}
		if terminal {
			d.releaseTaskWorkspace(ctx, envName, ref.ID)
			released = true
			return last, deferred, nil
		}
		// Keep a tick that collected run.start effects: its starts are still owed even when it
		// applied no other effect.
		if nullResult(pr) {
			if pr, err = d.probeTask(ctx, envName, ref, facts.Task.Stage, probeCount, rs); err != nil {
				return last, deferred, err
			}
		}
		if nullResult(pr) {
			// Self-heal: a due start stays undecided when no event reproduces its filter data.
			if pr, err = d.probeStageStart(ctx, envName, ref, facts, probeCount, rs, first); err != nil {
				return last, deferred, err
			}
		}
		probeCount++
		if nullResult(pr) {
			if last == nil && pr != nil {
				last = pr.Tick
			}
			return last, deferred, nil
		}
		// The signature covers the starts too: a replayed tick hands over its starts with an empty
		// effect list, and those must still launch.
		sig := effectSig(append(append([]core.Effect(nil), pr.Tick.Effects...), pr.Starts...))
		if sig == prevProbeSig {
			last = pr.Tick
			return last, deferred, nil // the same effects again: nothing is progressing
		}
		prevProbeSig = sig
		handleProcess(pr)
		if step && rs.Active() == 0 {
			return last, deferred, nil
		}
	}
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

// newRunSet builds the runSet of one drive. A run.finished delivery dropped with a stage the task
// left is complete; one dropped because the drive ends stays pending for the next pass.
func (d *driver) newRunSet(ctx context.Context, onDrop func(runCompletion)) *runSet {
	rs := newRunSet(ctx, d.execRun)
	rs.discard = func(done runCompletion, superseded bool) {
		if superseded {
			d.settle(ctx, done.fin.Event.Key, nil)
		} else {
			d.dl.Release(done.fin.Event.Key)
		}
	}
	rs.onDrop = onDrop
	return rs
}

// driveTaskless runs root without a task (a schedule tick or webhook): decide, launch the run.start
// effects, and feed each completion back as a taskless run.finished until no run is left. root is
// a claimed delivery the caller settles. Each run.finished is settled once its wave ends, and one
// that fails to process does not stop the other runs, as in drive. deferred reports a due start
// that could not launch: the caller must leave root pending.
func (d *driver) driveTaskless(ctx context.Context, envName string, root core.Delivery) (deferred bool, err error) {
	wt := newWaveTracker(d)
	rs := d.newRunSet(ctx, func(done runCompletion) {
		wt.completeRun(ctx, done.runID, done.err)
	})
	defer wt.settleAll(ctx)
	defer rs.Close()
	root.Event.Environment = envName
	pr, err := d.processDelivery(ctx, root, core.ProcessOpts{}, rs)
	if err != nil {
		return false, err
	}
	var failed error
	var waveKey string
	for {
		var launched []core.RunID
		startsLeft := false
		if pr != nil && pr.Tick != nil {
			starts := d.resolveWaveBranches(envName, pr.Starts, pr.Tick.Facts)
			for _, eff := range starts {
				if id, ok := rs.launchRun(envName, core.TaskRef{}, eff, pr.Tick.Facts); ok {
					launched = append(launched, id)
				}
			}
			startsLeft = len(launched) < len(starts)
			if startsLeft {
				deferred = true
			}
		}
		if waveKey != "" {
			wt.recordTick(ctx, waveKey, launched, startsLeft, nil)
			waveKey = ""
		}
		done, ok := rs.Next(ctx)
		if !ok {
			return deferred, cmp.Or(ctx.Err(), failed)
		}
		wt.completeRun(ctx, done.runID, done.err)
		pr = nil
		switch {
		case errors.Is(done.err, errStarted):
			continue
		case done.err != nil:
			failed = cmp.Or(failed, done.err)
			continue
		case done.fin == nil:
			continue
		}
		pr, err = d.processDelivery(ctx, *done.fin, core.ProcessOpts{}, rs)
		if err != nil {
			failed = cmp.Or(failed, err)
			wt.recordTick(ctx, done.fin.Event.Key, nil, false, err)
			pr = nil
			continue
		}
		waveKey = done.fin.Event.Key
	}
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

func (d *driver) probeTask(ctx context.Context, envName string, ref core.TaskRef, stage string, probeCount int, rs *runSet) (*core.ProcessResult, error) {
	var pr *core.ProcessResult
	for _, ev := range core.ProbeEvents(d.cw, envName, ref, stage, fmt.Sprint(probeCount)) {
		var err error
		if pr, err = d.processEvent(ctx, ev, core.ProcessOpts{}, rs); err != nil {
			return nil, err
		}
		if pr.Tick != nil && len(pr.Tick.Effects) > 0 {
			break
		}
	}
	return pr, nil
}
