package core

import (
	"context"
	"errors"
	"time"
)

// ErrNotFound is returned by a Journal when a run does not exist.
var ErrNotFound = errors.New("not found")

// RunRecord is one journaled run.
type RunRecord struct {
	RunID       RunID
	Factory     string
	Environment string
	Tracker     string
	TaskID      string
	Node        string
	Executor    string
	StartKey    string // key of the run.start effect that launched the run
	State       RunState
	ExternalID  string
	StartedAt   time.Time
	FinishedAt  time.Time // zero while active
	Outcome     string
	Note        string
}

// Active reports whether the run still occupies its task.
func (r RunRecord) Active() bool {
	return r.State == RunStatePending || r.State == RunStateRunning
}

// RunCounts counts the runs of one task that were not cancelled.
type RunCounts struct {
	Total  int
	ByNode map[string]int
}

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

// Journal is the durable record of runs, accepted events and the effects decided and applied for them.
type Journal interface {
	EffectLedger
	// ClaimRun inserts rec unless its (task, node) already has an active run or a run that was
	// neither cancelled nor lost holds rec.StartKey; reports whether it claimed.
	ClaimRun(ctx context.Context, rec RunRecord) (bool, error)
	UpdateRunState(ctx context.Context, id RunID, st RunState, externalID string) error
	FinishRun(ctx context.Context, id RunID, st RunState, outcome, note string) error
	// GetRun returns the run or ErrNotFound.
	GetRun(ctx context.Context, id RunID) (RunRecord, error)
	// ListRuns returns the most recent runs first; limit <= 0 means 100.
	ListRuns(ctx context.Context, limit int) ([]RunRecord, error)
	// ListActiveRuns returns pending and running runs, oldest first.
	ListActiveRuns(ctx context.Context) ([]RunRecord, error)
	CountRuns(ctx context.Context, task TaskRef) (RunCounts, error)
	// AcceptEvent stores d as pending; fresh is false when its key was accepted before.
	AcceptEvent(ctx context.Context, d Delivery) (fresh bool, err error)
	// CompleteEvent marks the event done and deletes its stored decisions.
	CompleteEvent(ctx context.Context, key string) error
	// FailEvent records one failed attempt; the attempt that reaches maxAttempts retires the event
	// and deletes its stored decisions.
	FailEvent(ctx context.Context, key, reason string, maxAttempts int) (retired bool, err error)
	// PendingEvents returns accepted events that are neither complete nor retired, oldest first.
	PendingEvents(ctx context.Context) ([]Delivery, error)
	// Durable reports whether what the journal stores outlives the process.
	Durable() bool
	Close() error
}
