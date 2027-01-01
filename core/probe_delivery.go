package core

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// resumeKey begins the key of a probe that became a delivery.
const resumeKey = "resume"

// resumesFirst orders deliveries: an interrupted probe comes before all others, because a drive of its
// task for any other reason would decide the same again.
func resumesFirst(a, b Delivery) int {
	rank := func(d Delivery) int {
		if strings.HasPrefix(d.Event.Key, resumeKey+":") {
			return 0
		}
		return 1
	}
	return rank(a) - rank(b)
}

// ProcessProbe is Process for an event that no journal holds, such as a probe of a reconcile pass. It
// becomes a delivery when it decides on effects, before the first one is applied. So a crash between two
// effects cannot lose the second one, also when the first made the condition of its rule false.
func (q *Deliveries) ProcessProbe(ctx context.Context, eng *Engine, ev Event, opts ProcessOpts) (*ProcessResult, error) {
	if q == nil || q.j == nil || eng == nil {
		return nil, errors.New("probe needs a journal and an engine")
	}
	if !q.j.Durable() || opts.DryRun {
		return eng.ProcessEvent(ctx, ev, nil, opts)
	}
	l := &probeLedger{q: q, tick: tickKey(ev), d: Delivery{Event: ev}}
	// The key of a probe repeats, and the one of a delivery must not.
	l.d.Event.Key = EffectKey(resumeKey, ev.Key, strconv.FormatInt(time.Now().UnixNano(), 36))
	opts.Ledger = l
	pr, err := eng.ProcessEvent(ctx, ev, nil, opts)
	return pr, errors.Join(err, l.settle(ctx, err))
}

// probeLedger is the ledger of a probe. It stores nothing before the first decision with effects.
type probeLedger struct {
	q       *Deliveries
	d       Delivery
	tick    string // the tick key of the probe, which a replay knows by the key of d
	stored  bool
	applied bool
}

func (l *probeLedger) key(tick string) string {
	if tick == l.tick {
		return tickKey(l.d.Event)
	}
	return tick
}

func (l *probeLedger) Decision(ctx context.Context, _, tick string) ([]Effect, bool, error) {
	if !l.stored {
		return nil, false, nil
	}
	return l.q.j.Decision(ctx, l.d.Event.Key, l.key(tick))
}

func (l *probeLedger) StoreDecision(ctx context.Context, _, tick string, effects []Effect) error {
	if !l.stored {
		lasting := false
		for _, eff := range effects {
			lasting = lasting || eff.Kind != EffectRunStart // the next probe decides a start again
		}
		if !lasting {
			return nil
		}
		if _, err := l.q.Accept(ctx, l.d); err != nil {
			return err
		}
		l.stored = true
	}
	return l.q.j.StoreDecision(ctx, l.d.Event.Key, l.key(tick), effects)
}

func (l *probeLedger) EffectApplied(ctx context.Context, _, effect string) (bool, error) {
	if !l.stored {
		return false, nil
	}
	return l.q.j.EffectApplied(ctx, l.d.Event.Key, effect)
}

func (l *probeLedger) MarkEffectApplied(ctx context.Context, _, effect string) error {
	if !l.stored {
		return nil
	}
	l.applied = true
	return l.q.j.MarkEffectApplied(ctx, l.d.Event.Key, effect)
}

// settle keeps a probe that failed half-way for a retry. Any other one leaves no trace: when its first
// effect failed, the next probe decides again.
func (l *probeLedger) settle(ctx context.Context, err error) error {
	if !l.stored {
		return nil
	}
	if err != nil && l.applied {
		_, serr := l.q.Settle(ctx, l.d.Event.Key, err)
		return serr
	}
	defer l.q.Release(l.d.Event.Key)
	if ferr := l.q.j.ForgetEvent(context.WithoutCancel(ctx), l.d.Event.Key); ferr != nil {
		return fmt.Errorf("forget probe %s: %w", l.d.Event.Key, ferr)
	}
	return nil
}
