package core

import (
	"context"
	"fmt"
	"time"
)

const maxSubEffectDepth = 4

// EffectDispatcher allows composite effect handlers to invoke registered sub-effects inside the
// active Engine tick context with halt, precondition, observer, and ledger enforcement.
type EffectDispatcher interface {
	DispatchEffect(ctx context.Context, eff Effect) error
	HasHandler(kind string) bool
	Tracker(name string) (Tracker, bool)
	FactoryOwner() string
	Now() time.Time
}

type trackersContextKey struct{}

// TrackerFrom returns a tracker of the engine that reads facts under ctx, so a FactProvider can read
// another task.
func TrackerFrom(ctx context.Context, name string) (Tracker, bool) {
	trackers, _ := ctx.Value(trackersContextKey{}).(map[string]Tracker)
	tr, ok := trackers[name]
	return tr, ok
}

type dispatcherContextKey struct{}

// WithEffectDispatcher returns a child context carrying d.
func WithEffectDispatcher(ctx context.Context, d EffectDispatcher) context.Context {
	return context.WithValue(ctx, dispatcherContextKey{}, d)
}

// EffectDispatcherFrom returns the EffectDispatcher attached to ctx, or nil.
func EffectDispatcherFrom(ctx context.Context) EffectDispatcher {
	d, _ := ctx.Value(dispatcherContextKey{}).(EffectDispatcher)
	return d
}

type engineDispatcher struct {
	eng     *Engine
	envName string
	facts   Facts
	opts    ProcessOpts
	root    string
	depth   int
}

// withDispatcher attaches a dispatcher for the effects applied under ctx. A dispatcher already on
// ctx belongs to the effect being applied, so the new one is one level deeper.
func (e *Engine) withDispatcher(ctx context.Context, p *applyPass) context.Context {
	depth := 0
	if d, ok := EffectDispatcherFrom(ctx).(*engineDispatcher); ok {
		depth = d.depth + 1
	}
	return WithEffectDispatcher(ctx, &engineDispatcher{eng: e, envName: p.envName, facts: p.facts, opts: p.opts, root: p.root, depth: depth})
}

// DispatchEffect applies eff through the engine. run.start and run.cancel are refused: the tick
// applies them after its stage-move gate, and a composite handler must not bypass it.
func (d *engineDispatcher) DispatchEffect(ctx context.Context, eff Effect) error {
	if eff.Kind == EffectRunStart || eff.Kind == EffectRunCancel {
		return fmt.Errorf("cannot dispatch %s from an effect handler: run effects belong to the tick", eff.Kind)
	}
	if d.depth >= maxSubEffectDepth {
		return fmt.Errorf("sub-effect recursion depth %d exceeded dispatching %s", maxSubEffectDepth, eff.Kind)
	}
	_, _, err := d.eng.applyEffects(ctx, d.envName, d.facts, []Effect{eff}, d.opts, d.root, false)
	return err
}

func (d *engineDispatcher) HasHandler(kind string) bool {
	return len(d.eng.Handlers(kind)) > 0
}

func (d *engineDispatcher) Tracker(name string) (Tracker, bool) { return d.eng.Tracker(name) }

func (d *engineDispatcher) FactoryOwner() string {
	return d.eng.factoryOwner()
}

func (d *engineDispatcher) Now() time.Time {
	return d.eng.Now()
}
