package core

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync"
	"syscall"
)

// MaxDeliveryAttempts is how many failed attempts retire a delivery.
const MaxDeliveryAttempts = 5

// Deliveries runs durable events through an Engine on top of a DeliveryJournal.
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
	j DeliveryJournal

	mu        sync.Mutex
	claimed   map[string]bool
	accepting map[string]chan struct{}
	recovers  int
	settled   map[string]uint64
	nextSeq   uint64
}

// NewDeliveries returns the delivery module over j.
func NewDeliveries(j DeliveryJournal) *Deliveries {
	return &Deliveries{
		j:         j,
		claimed:   map[string]bool{},
		accepting: map[string]chan struct{}{},
		settled:   map[string]uint64{},
		nextSeq:   1,
	}
}

func (q *Deliveries) initLocked() {
	if q.claimed == nil {
		q.claimed = map[string]bool{}
	}
	if q.accepting == nil {
		q.accepting = map[string]chan struct{}{}
	}
	if q.settled == nil {
		q.settled = map[string]uint64{}
	}
	if q.nextSeq == 0 {
		q.nextSeq = 1
	}
}

// Accept stores d and claims it. fresh is false, and nothing is claimed, for a key accepted before.
func (q *Deliveries) Accept(ctx context.Context, d Delivery) (fresh bool, err error) {
	if q == nil || q.j == nil {
		return false, errors.New("deliveries journal is nil")
	}
	key := d.Event.Key
	if key == "" {
		return false, errors.New("delivery event key must not be empty")
	}
	for {
		q.mu.Lock()
		q.initLocked()
		if q.claimed[key] {
			q.mu.Unlock()
			return false, nil
		}
		if wait, busy := q.accepting[key]; busy {
			q.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return false, ctx.Err()
			}
		}
		done := make(chan struct{})
		q.accepting[key] = done
		q.mu.Unlock()

		fresh, err = q.j.AcceptEvent(ctx, d)

		q.mu.Lock()
		delete(q.accepting, key)
		close(done)
		if err != nil {
			q.mu.Unlock()
			return false, fmt.Errorf("accept delivery %s: %w", key, err)
		}
		if fresh {
			q.claimed[key] = true
		}
		q.mu.Unlock()
		return fresh, nil
	}
}

// Process decides, or resumes the stored decisions of, d through eng with the effect ledger of d's key.
func (q *Deliveries) Process(ctx context.Context, eng *Engine, d Delivery, opts ProcessOpts) (*ProcessResult, error) {
	if q == nil || q.j == nil {
		return nil, errors.New("deliveries journal is nil")
	}
	if eng == nil {
		return nil, errors.New("deliveries engine is nil")
	}
	opts.Ledger = q.j
	return eng.ProcessEvent(ctx, d.Event, d.Run, opts)
}

// Settle ends one attempt of a claimed delivery and releases it. A nil err completes the delivery;
// an error records a failed attempt. Cancellation, a halt, and transient network errors (such as
// DNS or connection failures during host sleep) leave the delivery pending without consuming a retry.
func (q *Deliveries) Settle(ctx context.Context, key string, err error) (retired bool, serr error) {
	if q == nil || q.j == nil {
		return false, errors.New("deliveries journal is nil")
	}
	bg := context.WithoutCancel(ctx)
	var done bool
	defer func() {
		q.mu.Lock()
		if done && q.recovers > 0 {
			q.initLocked()
			q.settled[key] = q.nextSeq
			q.nextSeq++
		}
		delete(q.claimed, key)
		q.mu.Unlock()
	}()
	switch {
	case err == nil:
		if cerr := q.j.CompleteEvent(bg, key); cerr != nil {
			return false, fmt.Errorf("complete delivery %s: %w", key, cerr)
		}
		done = true
		return false, nil
	case ctx.Err() != nil || errors.Is(err, ErrHalted) || isTransientNetworkError(err):
		return false, nil
	}
	retired, serr = q.j.FailEvent(bg, key, err.Error(), MaxDeliveryAttempts)
	if serr != nil {
		return false, fmt.Errorf("record failed delivery %s: %w", key, serr)
	}
	if retired {
		done = true
	}
	return retired, nil
}

func isTransientNetworkError(err error) bool {
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true
	}
	return errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ENETUNREACH) ||
		errors.Is(err, syscall.EHOSTUNREACH) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.ETIMEDOUT)
}

// Release drops the claim on key and leaves the delivery pending for Recover.
func (q *Deliveries) Release(key string) {
	if q == nil {
		return
	}
	q.mu.Lock()
	delete(q.claimed, key)
	q.mu.Unlock()
}

// Recover claims and returns the pending deliveries nobody in this process holds: interrupted probes,
// then the others, oldest first.
func (q *Deliveries) Recover(ctx context.Context) ([]Delivery, error) {
	if q == nil || q.j == nil {
		return nil, errors.New("deliveries journal is nil")
	}
	q.mu.Lock()
	q.initLocked()
	q.recovers++
	seq := q.nextSeq
	q.nextSeq++
	q.mu.Unlock()
	defer func() {
		q.mu.Lock()
		q.recovers--
		if q.recovers == 0 {
			clear(q.settled)
		}
		q.mu.Unlock()
	}()

	pending, err := q.j.PendingEvents(ctx)
	if err != nil {
		return nil, fmt.Errorf("list pending deliveries: %w", err)
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	out := pending[:0]
	for _, d := range pending {
		key := d.Event.Key
		if q.claimed[key] || q.accepting[key] != nil || q.settled[key] > seq {
			continue
		}
		q.claimed[key] = true
		out = append(out, d)
	}
	slices.SortStableFunc(out, resumesFirst)
	return out, nil
}
