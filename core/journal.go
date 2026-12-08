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
	Stage       string
	Node        string
	Agent       string
	Model       string
	Harness     string
	Executor    string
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

// JournalConfig configures a journal plugin instance.
type JournalConfig struct {
	Path  string         // storage location; ignored by stateless journals
	Extra map[string]any // plugin-specific options
}

// Journal is the durable record of runs, accepted events and pending effects.
type Journal interface {
	OutboxStore
	// ClaimRun inserts rec unless its task already has an active run; reports whether it claimed.
	ClaimRun(ctx context.Context, rec RunRecord) (bool, error)
	UpdateRunState(ctx context.Context, id RunID, st RunState, externalID string) error
	FinishRun(ctx context.Context, id RunID, st RunState, outcome, note string) error
	// GetRun returns the run or ErrNotFound.
	GetRun(ctx context.Context, id RunID) (RunRecord, error)
	// ListRuns returns the most recent runs first; limit <= 0 means 100.
	ListRuns(ctx context.Context, limit int) ([]RunRecord, error)
	// ListActiveRuns returns pending and running runs, oldest first.
	ListActiveRuns(ctx context.Context) ([]RunRecord, error)
	// AcceptEvent records the event; false means the key was seen before.
	AcceptEvent(ctx context.Context, ev Event) (bool, error)
	PendingEffects(ctx context.Context) ([]Effect, error)
	Close() error
}
