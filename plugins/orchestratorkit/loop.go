package orchestratorkit

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

const (
	idlePruneInterval   = 15 * time.Minute
	maxReconcileBackoff = 15 * time.Minute
)

type taskBackoff struct {
	failures int
	until    time.Time
}

// loop is the daemon's poll + reconcile state.
type loop struct {
	d                 *driver
	pollInterval      time.Duration
	reconcileInterval time.Duration
	wg                sync.WaitGroup

	mu            sync.Mutex
	inflight      map[string]bool
	queued        map[string][]*core.Delivery // deliveries that arrived while their task was being driven
	since         map[string]time.Time        // per environment: start of the last poll whose events were all accepted
	lastReconcile map[string]time.Time        // per environment: last successful ListActive reconcile
	lastPrune     time.Time
	pruning       bool
	backoff       map[string]taskBackoff // per task: exponential backoff after repeated synthetic reconcile errors
	graphBusy     map[string]bool        // per environment: a background graph check is running
}

// startSources runs every registered EventSource in its own goroutine until ctx ends. A source that
// fails to build or run is logged and does not stop the others.
func (l *loop) startSources(ctx context.Context) {
	s := l.d.s
	for _, name := range core.ListEventSources(s.reg) {
		fn, ok := core.LookupEventSource(s.reg, name)
		if !ok {
			continue
		}
		cfg := map[string]any{} // each source gets its own copy
		maps.Copy(cfg, s.cfg.Extra)
		src, err := fn(l.d.def, cfg)
		if err != nil {
			s.logf("event source %s: %v", name, err)
			continue
		}
		if src == nil {
			continue
		}
		l.wg.Add(1)
		go func() {
			defer l.wg.Done()
			if err := src.Run(ctx, func(ev core.Event) error { return l.emit(ctx, ev) }); err != nil && ctx.Err() == nil {
				s.logf("event source %s: %v", name, err)
			}
		}()
	}
}

// emit accepts one event from an EventSource as a durable delivery and dispatches it. It returns the
// Accept error when the event was not stored; a duplicate is not an error.
func (l *loop) emit(ctx context.Context, ev core.Event) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if ev.At.IsZero() {
		ev.At = time.Now().UTC()
	}
	dl := core.Delivery{Event: ev}
	fresh, err := l.d.dl.Accept(ctx, dl)
	if err != nil {
		return fmt.Errorf("accept event %s: %w", ev.Key, err)
	}
	if fresh {
		l.dispatch(ctx, dl)
	}
	return nil
}

// recover dispatches the pending deliveries nobody in this process holds: those left by a crash,
// by a failed attempt, or by a drive that ended before it processed them.
func (l *loop) recover(ctx context.Context) {
	pending, err := l.d.dl.Recover(ctx)
	if err != nil {
		l.d.s.logf("recover pending events: %v", err)
		return
	}
	for _, dl := range pending {
		ready, err := l.d.completionReady(ctx, dl)
		if err != nil {
			l.d.s.logf("check delivery %s: %v", dl.Event.Key, err)
		}
		if err != nil || !ready {
			l.d.dl.Release(dl.Event.Key)
			continue
		}
		l.dispatch(ctx, dl)
	}
}

// dispatch processes one claimed delivery and settles it once its drives end: a task event drives
// its task, as does a taskless event whose branch is an active task's PR branch; any other
// taskless event runs the rules that match without a task, and a generic (node-less) schedule tick
// also reconciles every task.
func (l *loop) dispatch(ctx context.Context, dl core.Delivery) {
	d := l.d
	ev := dl.Event
	if err := d.checkHalt(ctx, ""); err != nil {
		d.dl.Release(ev.Key)
		return
	}
	if ev.Task.ID != "" {
		envName, _, tracker, err := d.eng.ResolveEnvironment(ctx, ev.Environment, ev.Task.Tracker, ev.Task.ID)
		if err != nil {
			d.s.logf("event %s: %v", ev.Key, err)
			d.settle(ctx, ev.Key, err)
			return
		}
		dl.Event.Environment, dl.Event.Task.Tracker = envName, tracker
		l.spawn(ctx, envName, dl.Event.Task, &dl)
		return
	}
	envs := []string{ev.Environment}
	if ev.Environment == "" {
		envs = d.envNames()
	}
	if branch, _ := ev.Data["branch"].(string); branch != "" {
		if envName, ref, ok := d.taskForBranch(ctx, envs, branch); ok {
			dl.Event.Task, dl.Event.Environment = ref, envName
			l.spawn(ctx, envName, ref, &dl)
			return
		}
	}
	var (
		mu      sync.Mutex
		errs    []error
		running sync.WaitGroup
	)
	for _, envName := range envs {
		l.wg.Add(1)
		running.Add(1)
		go func() {
			defer l.wg.Done()
			defer running.Done()
			err := d.driveTaskless(ctx, envName, dl)
			if err != nil && ctx.Err() == nil {
				d.s.logf("event %s in %s: %v", ev.Key, envName, err)
			}
			mu.Lock()
			errs = append(errs, err)
			mu.Unlock()
		}()
	}
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		running.Wait()
		d.settle(ctx, ev.Key, errors.Join(errs...))
	}()
	if node, _ := ev.Data["node"].(string); ev.Kind == core.EventScheduleTick && node == "" {
		l.wg.Add(1)
		go func() {
			defer l.wg.Done()
			l.pass(ctx, true)
		}()
	}
}

func (l *loop) backedOff(envName string, ref core.TaskRef) bool {
	key := envName + "|" + ref.String()
	l.mu.Lock()
	b, ok := l.backoff[key]
	l.mu.Unlock()
	return ok && time.Now().Before(b.until)
}

func (l *loop) recordReconcileFailure(key string, started time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.backoff[key]
	b.failures++
	base := max(l.reconcileInterval, l.pollInterval)
	if base <= 0 {
		base = defaultPollInterval
	}
	capDelay := max(maxReconcileBackoff, base)
	delay := base
	for range b.failures {
		if delay >= capDelay/2 {
			delay = capDelay
			break
		}
		delay *= 2
	}
	b.until = started.Add(delay)
	l.backoff[key] = b
	return delay
}

func (l *loop) pruneBackoff(envName string, refs []core.TaskRef) {
	prefix := envName + "|"
	active := make(map[string]bool, len(refs))
	for _, ref := range refs {
		active[prefix+ref.String()] = true
	}
	l.mu.Lock()
	for k := range l.backoff {
		if strings.HasPrefix(k, prefix) && !active[k] {
			delete(l.backoff, k)
		}
	}
	l.mu.Unlock()
}

// pass re-dispatches pending deliveries, polls every environment's tracker for wake events, and
// reconciles active tasks per environment when forceReconcile is set or reconcileInterval elapsed.
func (l *loop) pass(ctx context.Context, forceReconcile bool) {
	d := l.d
	if err := d.checkHalt(ctx, ""); err != nil {
		return
	}
	now := time.Now()
	if err := d.recoverCompletions(ctx, nil); err != nil {
		d.s.logf("recover completions: %v", err)
	}
	d.recoverStale(ctx)
	l.recover(ctx)
	l.pruneIdle(ctx, now)
	runs, err := d.j.ListActiveRuns(ctx)
	if err != nil {
		d.s.logf("list active runs for recovery: %v", err)
	}
	for _, r := range runs {
		if r.Recovery != nil && r.TaskID != "" {
			if _, ok := d.def.Factory.Environments[r.Environment]; ok {
				l.spawn(ctx, r.Environment, core.TaskRef{Tracker: r.Tracker, ID: r.TaskID}, nil)
			}
		}
	}
	for _, envName := range d.envNames() {
		env := d.def.Factory.Environments[envName]
		tr, ok := d.eng.Tracker(env.Tracker)
		if !ok || ctx.Err() != nil {
			continue
		}
		began := time.Now().UTC()
		l.mu.Lock()
		since := l.since[envName]
		lastRec := l.lastReconcile[envName]
		l.mu.Unlock()
		events, err := tr.Poll(ctx, env.Scope, since)
		if err != nil {
			d.s.logf("poll %s/%s: %v", envName, env.Tracker, err)
		} else {
			accepted := true
			for _, ev := range events {
				ev.Environment = envName
				dl := core.Delivery{Event: ev}
				if fresh, err := d.dl.Accept(ctx, dl); err != nil {
					d.s.logf("accept event %s: %v", ev.Key, err)
					accepted = false
				} else if fresh {
					d.s.logf("event %s env=%s task=%s", ev.Kind, envName, ev.Task.ID)
					l.spawn(ctx, envName, ev.Task, &dl)
				}
			}
			if accepted { // else the next poll returns the events again; Accept drops the duplicates
				l.mu.Lock()
				l.since[envName] = began
				l.mu.Unlock()
			}
		}
		doReconcile := forceReconcile || lastRec.IsZero() || now.Sub(lastRec) >= l.reconcileInterval
		if !doReconcile {
			continue
		}
		refs, err := tr.ListActive(ctx, env.Scope)
		if err != nil {
			d.s.logf("list active %s/%s: %v", envName, env.Tracker, err)
			continue
		}
		l.mu.Lock()
		l.lastReconcile[envName] = now
		l.mu.Unlock()
		l.pruneBackoff(envName, refs)
		l.warnGraph(ctx, envName, env.Tracker, tr, l.checkable(envName, refs))
		for _, ref := range refs {
			if l.backedOff(envName, ref) {
				continue
			}
			l.spawn(ctx, envName, ref, nil)
		}
	}
}

// checkable drops refs whose drive is backed off, so the graph check never hammers a failing tracker.
func (l *loop) checkable(envName string, refs []core.TaskRef) []core.TaskRef {
	out := make([]core.TaskRef, 0, len(refs))
	for _, ref := range refs {
		if !l.backedOff(envName, ref) {
			out = append(out, ref)
		}
	}
	return out
}

// warnGraph logs a cycle, a dangling blocker ref, or a stalled waiting task once per reconcile. It
// runs in the background so a slow tracker read never delays the pass, with one check per
// environment at a time.
// shortcut: one extra read per active task per reconcile; fold it into the drive if tracker reads
// become the bottleneck.
func (l *loop) warnGraph(ctx context.Context, envName, trackerName string, tr core.Tracker, refs []core.TaskRef) {
	l.mu.Lock()
	busy := l.graphBusy[envName]
	if !busy {
		l.graphBusy[envName] = true
	}
	l.mu.Unlock()
	if busy {
		return
	}
	waiting := map[string]bool{}
	for stage := range l.d.def.Workflow.Stages.Waiting {
		waiting[stage] = true
	}
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		defer func() {
			l.mu.Lock()
			delete(l.graphBusy, envName)
			l.mu.Unlock()
		}()
		problems, err := trackerkit.CheckGraph(ctx, tr, refs, waiting)
		if err != nil {
			l.d.s.logf("graph %s/%s: %v", envName, trackerName, err)
			return
		}
		for _, p := range problems {
			l.d.s.logf("graph %s/%s: %s task %s: %s", envName, trackerName, p.Kind, p.Task, p.Detail)
		}
	}()
}

// spawn drives one task in the background unless it is leased, locked by another process or
// already being driven; a delivery for a task being driven is queued and drives it again once the
// current drive ends. Each delivery is settled when its drive ends; one for a leased or locked task
// stays pending for a later pass.
// Concurrency across agent executions is bounded per-run by driver.sem.
func (l *loop) spawn(ctx context.Context, envName string, ref core.TaskRef, first *core.Delivery) {
	if l.d.sd.IsTaskLeased(ref.Tracker, ref.ID) {
		if first != nil {
			l.d.dl.Release(first.Event.Key)
		}
		return
	}
	key := envName + "|" + ref.String()
	l.mu.Lock()
	if first != nil {
		delete(l.backoff, key)
	}
	if l.inflight[key] {
		if first != nil {
			l.queued[key] = append(l.queued[key], first)
		}
		l.mu.Unlock()
		return
	}
	l.inflight[key] = true
	l.mu.Unlock()
	lock, err := l.d.sd.AcquireTaskLock(ref.Tracker, ref.ID)
	if err != nil {
		if !errors.Is(err, statekit.ErrTaskLocked) {
			l.d.s.logf("drive %s: %v", ref, err)
		}
		l.mu.Lock()
		for _, left := range append(l.queued[key], first) {
			if left != nil {
				l.d.dl.Release(left.Event.Key)
			}
		}
		delete(l.inflight, key)
		delete(l.queued, key)
		l.mu.Unlock()
		return
	}
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		for dl := first; ; {
			if dl != nil && !l.d.stillPending(ctx, dl.Event.Key) {
				l.d.dl.Release(dl.Event.Key)
				dl = nil
			}
			started := time.Now()
			_, err := l.d.drive(ctx, envName, ref, false, dl)
			if err == nil {
				l.mu.Lock()
				delete(l.backoff, key)
				l.mu.Unlock()
			} else if ctx.Err() == nil && dl == nil {
				delay := l.recordReconcileFailure(key, started)
				l.d.s.logf("drive %s: %v (next reconcile in %s)", ref, err, delay)
			} else if ctx.Err() == nil {
				l.d.s.logf("drive %s: %v", ref, err)
			}
			if dl != nil {
				l.d.settle(ctx, dl.Event.Key, err)
			}
			l.mu.Lock()
			q := l.queued[key]
			if len(q) == 0 || ctx.Err() != nil {
				lock.Release() // before inflight clears, so the next spawn of this task can take it
				for _, left := range q {
					l.d.dl.Release(left.Event.Key)
				}
				delete(l.inflight, key)
				delete(l.queued, key)
				l.mu.Unlock()
				return
			}
			dl, l.queued[key] = q[0], q[1:]
			l.mu.Unlock()
		}
	}()
}
