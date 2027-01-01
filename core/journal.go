package core

import (
	"context"
	"errors"
)

// ErrNotFound is returned by a journal when an event or run does not exist.
var ErrNotFound = errors.New("not found")

// JournalConfig configures a journal plugin instance.
type JournalConfig struct {
	Path  string         // storage location; ignored by stateless journals
	Extra map[string]any // plugin-specific options
}

// Delivery is one durable event as the journal stores it: the event and the run facts it is decided with.
type Delivery struct {
	Event Event     `json:"event"`
	Run   *RunFacts `json:"run,omitempty"`
}

// EffectLedger records, for one durable delivery, the effects each tick of its chain decided and
// the effects applied. The delivery is named by its root event key, a tick by its environment and
// event key.
type EffectLedger interface {
	EffectApplied(ctx context.Context, eventKey, effectKey string) (bool, error)
	MarkEffectApplied(ctx context.Context, eventKey, effectKey string) error
	// Decision returns the effects stored for tick of delivery root; ok is false when none are.
	Decision(ctx context.Context, root, tick string) (effects []Effect, ok bool, err error)
	// StoreDecision replaces the effects stored for tick of root. No effects deletes them.
	StoreDecision(ctx context.Context, root, tick string, effects []Effect) error
}

// StageEntryJournal records how often the engine moved a task into a stage. A tracker without
// history reports no attempt count, so the engine takes the count from here for the run.start key:
// the key changes when the task genuinely enters the stage again and stays the same on a replay of
// one delivery. The engine both reads and writes it, so a durable tick and a probe derive one token.
// Every durable journal passes the plugins/journals/kittest stage-entry cases.
type StageEntryJournal interface {
	// StageEntries returns the number of the stage entry the task is in, the first one being 1, so a
	// task no journal recorded yet still gets a count that no earlier run.start key holds.
	StageEntries(ctx context.Context, envName string, ref TaskRef) (int, error)
	// EnterStage records one more stage entry for the task. The engine calls it for every stage.set
	// that moves the task, from a synthetic tick too, so an entry a probe dropped cannot reuse the key
	// of the entry before it. Repeating it is safe: it only makes the next run.start key more distinct.
	EnterStage(ctx context.Context, envName string, ref TaskRef) error
}

// DeliveryJournal is the durable record of accepted events and the effects decided and applied
// for them. Runs are not part of it: a surface that runs agents also needs a runtimekit.RunStore.
type DeliveryJournal interface {
	EffectLedger
	// AcceptEvent stores d as pending; fresh is false when its key was accepted before.
	AcceptEvent(ctx context.Context, d Delivery) (fresh bool, err error)
	// CompleteEvent marks the event done and deletes its stored decisions.
	CompleteEvent(ctx context.Context, key string) error
	// ForgetEvent deletes the event, its stored decisions and the record of its applied effects.
	ForgetEvent(ctx context.Context, key string) error
	// FailEvent records one failed attempt; the attempt that reaches maxAttempts retires the event
	// and deletes its stored decisions.
	FailEvent(ctx context.Context, key, reason string, maxAttempts int) (retired bool, err error)
	// PendingEvents returns accepted events that are neither complete nor retired, oldest first.
	PendingEvents(ctx context.Context) ([]Delivery, error)
	// Durable reports whether what the journal stores outlives the process.
	Durable() bool
	Close() error
}
