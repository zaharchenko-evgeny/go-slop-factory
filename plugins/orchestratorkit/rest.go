package orchestratorkit

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/groupkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// fullCheckInterval is the longest a resting task goes without a drive. It bounds the delay of a
// change that no event reports, such as a resolved review thread.
const fullCheckInterval = 10 * time.Minute

// settleTime is how long after a change a task has to be read again before it rests. A tracker may
// give two changes in one second the same time, so the second one looks like a repeat, and a read right
// after a change may still get the old state or a cached one. A loop that polls faster than every two
// seconds waits for ten passes instead.
const settleTime = 20 * time.Second

// rest is what the last drive of a task found once nothing was left to do. The task then rests: a
// reconcile pass skips it, without a request, until an event, a task it depends on, or the clock
// changes what the rules decide.
type rest struct {
	env     string
	ref     core.TaskRef
	facts   core.Facts
	at      time.Time // before facts were read
	due     string    // what the rules decided on facts then
	on      []core.TaskRef
	watched bool
}

type rests struct {
	mu sync.Mutex
	m  map[string]rest
}

func restKey(envName string, ref core.TaskRef) string { return envName + "|" + ref.String() }

func (r *rests) get(key string) (rest, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.m[key]
	return v, ok
}

func (r *rests) set(v rest) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.m == nil {
		r.m = map[string]rest{}
	}
	r.m[restKey(v.env, v.ref)] = v
}

// wake ends the rest of a task. Its facts stay, because they still name its branch.
func (r *rests) wake(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if v, ok := r.m[key]; ok {
		v.watched = false
		r.m[key] = v
	}
}

// keep forgets the tasks of envName that are not in refs.
func (r *rests) keep(envName string, refs []core.TaskRef) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for key, v := range r.m {
		if v.env == envName && !slices.Contains(refs, v.ref) {
			delete(r.m, key)
		}
	}
}

// find returns the tasks that match.
func (r *rests) find(match func(rest) bool) []rest {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []rest
	for _, v := range r.m {
		if match(v) {
			out = append(out, v)
		}
	}
	return out
}

// restOf describes the rest that the facts allow. A task in a working stage rests only while people are
// asked and no agent is due: otherwise its next step depends on the journal too.
func (d *driver) restOf(envName string, ref core.TaskRef, facts core.Facts, at time.Time) rest {
	r := rest{env: envName, ref: ref, facts: facts, at: at, due: d.due(envName, ref, facts, at)}
	if d.cw.Stages[facts.Task.Stage].Kind != core.StageWorking || d.asksPeople(facts.Task) && !strings.Contains(r.due, core.EffectRunStart+"|") {
		r.on, r.watched = d.eng.Watched(envName, facts)
	}
	return r
}

func (d *driver) asksPeople(task core.TaskFacts) bool {
	open, err := groupkit.Questions(d.cw, task)
	return err == nil && len(open) > 0
}

// due identifies everything the rules decide on facts at a moment. It changes when a timer runs out.
func (d *driver) due(envName string, ref core.TaskRef, facts core.Facts, at time.Time) string {
	effs, _ := core.ReconcileDecide(d.cw, facts, envName, at)
	for _, ev := range core.ProbeEvents(d.cw, envName, ref, facts.Task.Stage, "") {
		ev.At = at
		more, _ := core.Decide(d.cw, facts, ev)
		effs = append(effs, more...)
	}
	return effectSig(effs)
}

// resting reports whether a reconcile pass may skip the task.
func (l *loop) resting(envName string, ref core.TaskRef, now time.Time) bool {
	r, ok := l.d.rests.get(restKey(envName, ref))
	if !ok || !r.watched || now.Sub(r.at) >= fullCheckInterval {
		return false
	}
	l.mu.Lock()
	known := l.settled(ref, r.at)
	for _, on := range r.on {
		known = known && l.polled[on] && l.settled(on, r.at) // no event reports a change of a task that is not active
	}
	l.mu.Unlock()
	return known && l.d.due(envName, ref, r.facts, now) == r.due
}

// settled reports whether a read at that time got the last change of ref. l.mu must be held.
func (l *loop) settled(ref core.TaskRef, at time.Time) bool {
	changed, ok := l.changedAt[ref]
	return !ok || at.Sub(changed) >= min(settleTime, 10*l.pollInterval)
}

// setPolled replaces the tasks of envName whose changes its tracker reports, and forgets the rest of
// the tasks that are no longer active.
func (l *loop) setPolled(envName string, tr core.Tracker, refs []core.TaskRef, now time.Time) {
	l.d.rests.keep(envName, refs)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.active[envName] = nil
	if _, ok := tr.(core.Watcher); ok {
		l.active[envName] = refs
	}
	clear(l.polled)
	for _, active := range l.active {
		for _, ref := range active {
			l.polled[ref] = true
		}
	}
	for ref, at := range l.changedAt {
		if now.Sub(at) > fullCheckInterval {
			delete(l.changedAt, ref)
		}
	}
}

// changed drives the resting tasks that depend on ref, which just changed.
func (l *loop) changed(ctx context.Context, ref core.TaskRef) {
	l.mu.Lock()
	l.changedAt[ref] = time.Now()
	l.mu.Unlock()
	for _, r := range l.d.rests.find(func(r rest) bool { return r.watched && slices.Contains(r.on, ref) }) {
		l.spawn(ctx, r.env, r.ref, nil)
	}
}

// taskForBranch finds the active task in envs whose PR branch is branch. It reads only the tasks that
// no drive has read yet.
func (d *driver) taskForBranch(ctx context.Context, envs []string, branch string) (string, core.TaskRef, bool) {
	branchOf := func(envName string, tf core.TaskFacts) string {
		return vcs.CanonicalBranch(d.eng.Workflow().Definition, envName, tf)
	}
	for _, envName := range envs {
		known := d.rests.find(func(r rest) bool { return r.env == envName && branchOf(envName, r.facts.Task) == branch })
		if len(known) > 0 {
			return envName, known[0].ref, true
		}
	}
	for _, envName := range envs {
		env := d.def.Factory.Environments[envName]
		tr, ok := d.eng.Tracker(env.Tracker)
		if !ok {
			continue
		}
		refs, err := tr.ListActive(ctx, env.Scope)
		if err != nil {
			d.s.logf("list active %s/%s: %v", envName, env.Tracker, err)
			continue
		}
		for _, ref := range refs {
			if _, known := d.rests.get(restKey(envName, ref)); known {
				continue
			}
			if tf, err := tr.ReadTask(ctx, ref); err == nil && branchOf(envName, tf) == branch {
				return envName, ref, true
			}
		}
	}
	return "", core.TaskRef{}, false
}

// restReader answers reads of resting tasks from their last facts.
type restReader struct {
	core.Tracker
	l   *loop
	env string
}

func (t restReader) ReadTask(ctx context.Context, ref core.TaskRef) (core.TaskFacts, error) {
	if t.l.resting(t.env, ref, time.Now()) {
		r, _ := t.l.d.rests.get(restKey(t.env, ref))
		return r.facts.Task, nil
	}
	return t.Tracker.ReadTask(ctx, ref)
}

// stageOf identifies where the last drive left a task.
func (r *rests) stageOf(key string) string {
	v, _ := r.get(key)
	return fmt.Sprint(v.facts.Task.Stage, "|", v.facts.Task.Closed)
}
