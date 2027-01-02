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
	stopSources       context.CancelFunc
	sources           sync.WaitGroup

	mu            sync.Mutex
	inflight      map[string]bool
	queued        map[string][]*core.Delivery // deliveries that arrived while their task was being driven
	since         map[string]time.Time        // per environment: start of the last poll whose events were all accepted
	lastReconcile map[string]time.Time        // per environment: last successful ListActive reconcile
	lastPrune     time.Time
	pruning       bool
	backoff       map[string]taskBackoff     // per task: exponential backoff after repeated synthetic reconcile errors
	active        map[string][]core.TaskRef  // per environment: active tasks whose changes its tracker reports
	polled        map[core.TaskRef]bool      // the tasks of active
	changedAt     map[core.TaskRef]time.Time // when a change of a task was last seen
	logged        map[string]string          // per check: the error logged last
	graphBusy     map[string]bool            // per environment: a background graph check is running
}

func newLoop(d *driver, poll, reconcile time.Duration) *loop {
	return &loop{
		d:                 d,
		pollInterval:      poll,
		reconcileInterval: reconcile,
		inflight:          map[string]bool{},
		queued:            map[string][]*core.Delivery{},
		since:             map[string]time.Time{},
		lastReconcile:     map[string]time.Time{},
		backoff:           map[string]taskBackoff{},
		active:            map[string][]core.TaskRef{},
		polled:            map[core.TaskRef]bool{},
		changedAt:         map[core.TaskRef]time.Time{},
		logged:            map[string]string{},
		graphBusy:         map[string]bool{},
	}
}

// startSources runs every registered EventSource in its own goroutine until ctx ends or stopSources is
// called; the drives of their events go on until ctx ends. A source that fails to build or run is
// logged and does not stop the others.
func (l *loop) startSources(ctx context.Context) {
	srcCtx, stop := context.WithCancel(ctx)
	l.stopSources = stop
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
		l.sources.Add(1)
		go func() {
			defer l.sources.Done()
			if err := src.Run(srcCtx, func(ev core.Event) error { return l.emit(ctx, ev) }); err != nil && srcCtx.Err() == nil {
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
	if d.retired.Load() || d.checkHalt(ctx, "") != nil {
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
			l.changed(ctx, ref)
			return
		}
	}
	var (
		mu       sync.Mutex
		errs     []error
		deferred bool
		running  sync.WaitGroup
	)
	for _, envName := range envs {
		l.wg.Add(1)
		running.Add(1)
		go func() {
			defer l.wg.Done()
			defer running.Done()
			wait, err := d.driveTaskless(ctx, envName, dl)
			if err != nil && ctx.Err() == nil {
				d.s.logf("event %s in %s: %v", ev.Key, envName, err)
			}
			mu.Lock()
			errs = append(errs, err)
			deferred = deferred || wait
			mu.Unlock()
		}()
	}
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		running.Wait()
		if deferred {
			d.dl.Release(ev.Key)
			return
		}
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
	if d.retired.Load() || d.checkHalt(ctx, "") != nil {
		return
	}
	now := time.Now()
	d.recoverStale(ctx, nil)
	l.recover(ctx)
	l.pruneIdle(ctx, now)
	for _, envName := range d.envNames() {
		env := d.def.Factory.Environments[envName]
		tr, ok := d.eng.Tracker(env.Tracker)
		if !ok || ctx.Err() != nil {
			continue
		}
		began := time.Now().UTC()
		rest := !forceReconcile
		l.mu.Lock()
		since := l.since[envName]
		lastRec := l.lastReconcile[envName]
		l.mu.Unlock()
		events, err := tr.Poll(ctx, env.Scope, since)
		if err != nil {
			l.logNew(envName+"|poll", fmt.Sprintf("poll %s/%s: %v", envName, env.Tracker, err))
			rest = false
		} else {
			l.logNew(envName+"|poll", "")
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
					l.changed(ctx, ev.Task)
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
			l.logNew(envName+"|list", fmt.Sprintf("list active %s/%s: %v", envName, env.Tracker, err))
			continue
		}
		l.logNew(envName+"|list", "")
		l.mu.Lock()
		l.lastReconcile[envName] = now
		l.mu.Unlock()
		l.pruneBackoff(envName, refs)
		l.setPolled(envName, tr, refs, now)
		l.warnGraph(ctx, envName, env.Tracker, restReader{tr, l, envName}, l.checkable(envName, refs))
		for _, ref := range refs {
			if l.backedOff(envName, ref) || rest && l.resting(envName, ref, now) {
				continue
			}
			l.spawn(ctx, envName, ref, nil)
		}
	}
}

// logNew logs an error that a check did not report last time; an empty one says that the check passed.
func (l *loop) logNew(check, text string) {
	l.mu.Lock()
	last := l.logged[check]
	l.logged[check] = text
	l.mu.Unlock()
	if text != "" && text != last {
		l.d.s.logf("%s", text)
	}
}

// noteDrive clears the task's reconcile backoff after a drive that succeeded and logs one that
// failed; a failed reconcile drive (no delivery) also backs the task off.
func (l *loop) noteDrive(ctx context.Context, key string, ref core.TaskRef, hasDelivery bool, started time.Time, err error) {
	switch {
	case err == nil:
		l.mu.Lock()
		delete(l.backoff, key)
		l.mu.Unlock()
	case ctx.Err() != nil:
	case !hasDelivery:
		delay := l.recordReconcileFailure(key, started)
		l.d.s.logf("drive %s: %v (next reconcile in %s)", ref, err, delay)
	default:
		l.d.s.logf("drive %s: %v", ref, err)
	}
}

// spawn drives one task in the background unless it is leased, locked by another process or
// already being driven; a delivery for a task being driven is queued and drives it again once the
// current drive ends. Each delivery is settled when its drive ends; one for a leased or locked task
// stays pending for a later pass.
// Concurrency across agent executions is bounded per-run by driver.sem.
func (l *loop) spawn(ctx context.Context, envName string, ref core.TaskRef, first *core.Delivery) {
	if l.d.retired.Load() || l.d.sd.IsTaskLeased(ref.Tracker, ref.ID) {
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
			started, before := time.Now(), l.d.rests.stageOf(key)
			l.d.rests.wake(key)
			_, err := l.d.drive(ctx, envName, ref, false, dl)
			l.noteDrive(ctx, key, ref, dl != nil, started, err)
			if err != nil {
				l.d.rests.wake(key)
			}
			if l.d.rests.stageOf(key) != before {
				l.changed(ctx, ref)
			}
			l.mu.Lock()
			q := l.queued[key]
			if len(q) == 0 || ctx.Err() != nil || l.d.retired.Load() {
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
