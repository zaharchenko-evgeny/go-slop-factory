package core

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// MaxDeliveryAttempts is how many failed attempts retire a delivery.
const MaxDeliveryAttempts = 5

// Deliveries runs durable events through an Engine on top of a Journal.
//
// Invariants:
//   - At least once: an accepted delivery stays pending until Settle completes it or retires it,
//     and Recover hands every pending delivery out again, also after a crash.
//   - Stable decisions: each tick of the delivery's chain stores the effects it first decided, and a
//     replay resumes them. A stored effect whose precondition fails is a stale decision: that tick
//     is decided again from fresh facts, once.
//   - Each effect is applied at most once per delivery: Process skips effects the ledger holds for
//     the delivery's key. The ledger write follows the apply, so only a crash between the two
//     repeats an effect. run.start is the exception, see Engine.applyEffects.
//   - Bounded retries: the MaxDeliveryAttempts-th failed attempt retires the delivery.
//
// A delivery is claimed by this process from Accept or Recover until Settle or Release, and
// Recover skips claimed deliveries, so one delivery is processed by one caller at a time.
type Deliveries struct {
	j Journal

	mu      sync.Mutex
	claimed map[string]bool
}

// NewDeliveries returns the delivery module over j.
func NewDeliveries(j Journal) *Deliveries {
	return &Deliveries{j: j, claimed: map[string]bool{}}
}

// Accept stores d and claims it. fresh is false, and nothing is claimed, for a key accepted before.
func (q *Deliveries) Accept(ctx context.Context, d Delivery) (fresh bool, err error) {
	if d.Event.Key == "" {
		return false, errors.New("delivery event key must not be empty")
	}
	if fresh, err = q.j.AcceptEvent(ctx, d); err != nil || !fresh {
		return false, err
	}
	q.mu.Lock()
	q.claimed[d.Event.Key] = true
	q.mu.Unlock()
	return true, nil
}

// Process decides, or resumes the stored decisions of, d through eng with the effect ledger of d's key.
func (q *Deliveries) Process(ctx context.Context, eng *Engine, d Delivery, opts ProcessOpts) (*ProcessResult, error) {
	opts.Ledger = q.j
	return eng.ProcessEvent(ctx, d.Event, d.Run, opts)
}

// Settle ends one attempt of a claimed delivery and releases it. A nil err completes the delivery;
// any other err records a failed attempt, and retired reports that it was the last one. When ctx
// has ended the attempt is not counted: the delivery stays pending as it was.
func (q *Deliveries) Settle(ctx context.Context, key string, err error) (retired bool, serr error) {
	defer q.Release(key)
	bg := context.WithoutCancel(ctx)
	switch {
	case err == nil:
		return false, q.j.CompleteEvent(bg, key)
	case ctx.Err() != nil:
		return false, nil
	}
	retired, serr = q.j.FailEvent(bg, key, err.Error(), MaxDeliveryAttempts)
	if serr != nil {
		return false, fmt.Errorf("record failed delivery %s: %w", key, serr)
	}
	return retired, nil
}

// Release drops the claim on key and leaves the delivery pending for Recover.
func (q *Deliveries) Release(key string) {
	q.mu.Lock()
	delete(q.claimed, key)
	q.mu.Unlock()
}

// Recover claims and returns the pending deliveries nobody in this process holds, oldest first.
func (q *Deliveries) Recover(ctx context.Context) ([]Delivery, error) {
	pending, err := q.j.PendingEvents(ctx)
	if err != nil {
		return nil, err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	out := pending[:0]
	for _, d := range pending {
		if q.claimed[d.Event.Key] {
			continue
		}
		q.claimed[d.Event.Key] = true
		out = append(out, d)
	}
	return out, nil
}
