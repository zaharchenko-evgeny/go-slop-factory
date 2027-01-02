package orchestratorkit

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
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// effectSig identifies a set of decided effects by what they do, not by e.Key: an effect without a
// NaturalKey keys off the deciding event, and a probe re-decides the same effects under a fresh
// probe nonce, so a key-based signature never repeats and a drive would spin to maxIterations on an
// idle task. fmt prints maps in sorted key order, so the same decision always yields the same text.
func effectSig(effs []core.Effect) string {
	ids := make([]string, len(effs))
	for i, e := range effs {
		ids[i] = fmt.Sprintf("%s|%v|%v|%v", e.Kind, e.Target, e.Args, e.Expect)
	}
	sort.Strings(ids)
	return strings.Join(ids, "\n")
}

// resolveWaveBranches disambiguates colliding writable run branches within the same parallel wave
// so concurrent worktree runs on one task do not race over the same branch ref.
func (d *driver) resolveWaveBranches(envName string, starts []core.Effect, facts core.Facts) []core.Effect {
	starts = d.knownNodes(starts)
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
	d         *driver
	waves     []*pendingWave
	byRun     map[core.RunID]*pendingWave
	settled   bool
	firstKey  string
	firstDone bool
}

func newWaveTracker(d *driver, first *core.Delivery) *waveTracker {
	wt := &waveTracker{d: d, byRun: map[core.RunID]*pendingWave{}}
	if first != nil {
		wt.firstKey = first.Event.Key
	}
	return wt
}

func (w *waveTracker) recordFirst(ctx context.Context, launched []core.RunID, startsLeft bool, err error) {
	if w.firstKey == "" || w.firstDone {
		return
	}
	w.firstDone = true
	w.recordTick(ctx, w.firstKey, launched, startsLeft, err)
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
	if errors.Is(runErr, errTaskLeased) || errors.Is(runErr, errRetired) {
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
	if w.firstKey != "" && !w.firstDone {
		w.d.dl.Release(w.firstKey)
	}
	for _, pw := range w.waves {
		w.settle(ctx, pw)
	}
	w.waves = nil
	clear(w.byRun)
}

// drive moves a task along using Engine.ProcessEvent and runSet: decide, apply, launch all matching
// run.start effects concurrently, feed each completion back as run.finished (draining derived domain
// events immediately), and repeat until quiescent. With step it stops after the first productive wave.
// When non-nil, first is a claimed delivery that drive itself settles once its own wave finishes (so
// a downstream run.finished error never blames first); when ctx ends or a due start is deferred,
// unsettled deliveries stay pending. A run.finished that fails to process does not stop the other
// runs: the drive returns its error once no run is left.
func (d *driver) launchStarts(rs *runSet, envName string, ref core.TaskRef, pr *core.ProcessResult) ([]core.RunID, bool) {
	starts := d.resolveWaveBranches(envName, pr.Starts, pr.Tick.Facts)
	if d.retired.Load() {
		return nil, len(starts) > 0
	}
	var launched []core.RunID
	for _, eff := range starts {
		if d.doneBefore(rs.parent, ref, eff, pr.Tick) {
			starts = slices.DeleteFunc(slices.Clone(starts), func(s core.Effect) bool { return s.Key == eff.Key })
			continue
		}
		if id, ok := rs.launchRun(envName, ref, eff, pr.Tick.Facts); ok {
			launched = append(launched, id)
		}
	}
	return launched, len(launched) < len(starts)
}

func (d *driver) drive(ctx context.Context, envName string, ref core.TaskRef, step bool, first *core.Delivery) (last *core.TickResult, err error) {
	wt := newWaveTracker(d, first)
	rs := d.newRunSet(ctx, func(done runCompletion) {
		wt.completeRun(ctx, done.runID, done.err)
	})
	var released, waveLaunched bool
	defer d.stopTaskWorkspaceIfIdle(context.WithoutCancel(ctx), envName, ref.ID, &waveLaunched, &released)
	defer wt.settleAll(ctx)
	defer rs.Close()

	var (
		pending                   []runCompletion
		failed                    error
		prevProbeSig              string
		probeCount, noAgentProbes int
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
		launched, startsLeft := d.launchStarts(rs, envName, ref, pr)
		if len(launched) > 0 {
			waveLaunched = true
		}
		return launched, startsLeft
	}

	for {
		if err := ctx.Err(); err != nil {
			return last, err
		}

		// 1. Drain completed runs (from Next or preserved across Supersede).
		for len(pending) > 0 {
			done := pending[0]
			pending = pending[1:]
			wt.completeRun(ctx, done.runID, done.err)
			switch {
			case errors.Is(done.err, errStarted), errors.Is(done.err, errRetired):
				continue
			case errors.Is(done.err, errTaskLeased):
				wt.deferAll()
				return last, nil
			case done.err != nil:
				failed = cmp.Or(failed, done.err)
				continue
			case done.fin == nil:
				// The agent applied its outcome itself: a stage it left cancels the runs of that stage.
				if fresh, err := d.eng.ReadFacts(ctx, envName, ref, nil); err == nil && fresh.Task.Stage != "" && fresh.Task.Stage != done.stage {
					pending = append(pending, rs.Supersede(fresh.Task.Stage)...)
					prevProbeSig, noAgentProbes = "", 0
				}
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
			handleProcess(d.followUps(ctx, envName, ref, done.fin.Event, rs, step))
		}

		// 2. If agents are running, wait for the next completion.
		if rs.Active() > 0 {
			done, pr, err := d.awaitRun(ctx, envName, ref, rs)
			if err != nil {
				return last, err
			}
			pending = append(pending, done...)
			handleProcess(pr)
			continue
		}

		// 3. Quiescent: stop on --step after wave 1, else probe for schedule/poll rules.
		if failed != nil || (step && waveLaunched) || d.retired.Load() {
			return last, failed
		}
		noAgentProbes++
		if noAgentProbes > maxIterations {
			return last, fmt.Errorf("task %s still produced effects after %d iterations (last effects: %s)", ref, maxIterations, effectKindsSummary(last))
		}
		pr, taskRef, terminal, err := d.probeQuiescent(ctx, envName, ref, first, probeCount, rs)
		ref = taskRef
		if err != nil {
			wt.recordFirst(ctx, nil, false, err)
			return last, err
		}
		probeCount++
		if terminal || nullResult(pr) {
			wt.recordFirst(ctx, nil, false, nil)
			if terminal {
				d.releaseTaskWorkspace(ctx, envName, ref.ID)
				released = true
			} else if last == nil && pr != nil {
				last = pr.Tick
			}
			return last, nil
		}
		// The signature covers the starts too: a replayed tick hands over its starts with an empty
		// effect list, and those must still launch.
		sig := effectSig(append(append([]core.Effect(nil), pr.Tick.Effects...), pr.Starts...))
		if sig == prevProbeSig {
			wt.recordFirst(ctx, nil, false, nil)
			last = pr.Tick
			return last, nil // the same effects again: nothing is progressing
		}
		prevProbeSig = sig
		launched, startsLeft := handleProcess(pr)
		wt.recordFirst(ctx, launched, startsLeft, nil)
		if step && rs.Active() == 0 {
			return last, nil
		}
	}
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
// that could not launch: the caller must leave root pending. A root whose run a task lease
// refuses stays pending and is retried on later passes, as in drive. Every run of the chain gets the
// event that began it (runtimekit.StartedBy), also when root is a run.finished left by a restart.
func (d *driver) driveTaskless(ctx context.Context, envName string, root core.Delivery) (deferred bool, err error) {
	wt := newWaveTracker(d, nil)
	rs := d.newRunSet(ctx, func(done runCompletion) {
		wt.completeRun(ctx, done.runID, done.err)
	})
	startedBy := runtimekit.StartedBy(root.Event)
	rs.run = func(ctx context.Context, id core.RunID, envName string, ref core.TaskRef, eff core.Effect, facts core.Facts) (*core.Delivery, error) {
		return d.startRun(ctx, id, envName, ref, eff, facts, startedBy)
	}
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
				if d.retired.Load() {
					break
				}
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
		case errors.Is(done.err, errRetired):
			deferred = true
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
